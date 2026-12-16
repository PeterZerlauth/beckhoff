package router

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"sync"

	"github.com/PeterZerlauth/beckhoff/allocator"
	"github.com/PeterZerlauth/beckhoff/ams"
)

type Client struct {
	conn   net.Conn
	router *Router
	netId  ams.NetId
	port   uint16
	mu     sync.Mutex

	// registered is true once the client finished the PortConnect handshake:
	// a local device. Only registered clients track peers and announce
	// their disconnect; remote router connections manage their own clients
	// and must not emit notes into the local network.
	registered bool

	// peers lists the local routes this client forwarded packets to; each
	// gets a peer-closed note on disconnect. Only this client's goroutine
	// touches the map, so it needs no lock.
	peers map[routeKey]struct{}
}

func NewClient(conn net.Conn, r *Router) *Client {
	return &Client{
		conn:   conn,
		router: r,
		peers:  make(map[routeKey]struct{}),
	}
}

func (c *Client) Run() {
	defer c.shutdown()

	frame, err := c.handleRegister()
	if err != nil {
		log.Println("Register failed:", err)
		return
	}
	if frame != nil && !c.processFrame(frame) {
		return
	}

	c.readLoop()
}

// used for outgoing connections
func (c *Client) RunWithoutRegister() {
	defer c.shutdown()
	c.readLoop()
}

// readPacket reads one AMS/TCP frame into a single pooled buffer: the
// 6-byte header (command word + LE32 length) plus the body. It returns the
// command word and the whole frame; the caller recycles it with
// allocator.PutBuffer.
func (c *Client) readPacket() (command uint16, frame []byte, err error) {
	var tcp [ams.TcpHeaderSize]byte
	if _, err = io.ReadFull(c.conn, tcp[:]); err != nil {
		return
	}

	command = binary.LittleEndian.Uint16(tcp[0:2])
	length := binary.LittleEndian.Uint32(tcp[2:6])
	if length > ams.MaxPacketSize {
		return 0, nil, fmt.Errorf("packet too large: %d", length)
	}

	// One pooled buffer for the whole frame, read directly into place.
	frame = allocator.GetBuffer(ams.TcpHeaderSize + int(length))
	copy(frame[0:ams.TcpHeaderSize], tcp[:])
	if _, err = io.ReadFull(c.conn, frame[ams.TcpHeaderSize:]); err != nil {
		allocator.PutBuffer(frame)
		return command, nil, err
	}

	return command, frame, nil
}

func (c *Client) readLoop() {
	for {
		_, frame, err := c.readPacket()
		if err != nil {
			return
		}
		if !c.processFrame(frame) {
			return
		}
	}
}

// processFrame dispatches one frame read from the connection and returns
// false when the connection should end. It takes ownership of frame and
// recycles it.
func (c *Client) processFrame(frame []byte) bool {
	command := binary.LittleEndian.Uint16(frame[0:2])

	switch command {
	case ams.AmsTcpCmdPacket:
		if len(frame)-ams.TcpHeaderSize < ams.HeaderSize {
			log.Println("AMS packet too short:", len(frame)-ams.TcpHeaderSize)
			allocator.PutBuffer(frame)
			return false
		}
		c.routeAMS(frame) // takes ownership: recycles the frame
		return true

	case ams.AmsTcpCmdPortClose:
		// The peer releases its AMS port; the deferred shutdown
		// unregisters the route and closes the connection.
		allocator.PutBuffer(frame)
		log.Printf("Port close: %v:%d\n", c.netId, c.port)
		return false

	default:
		log.Println("Unsupported AMS/TCP command:", command)
		allocator.PutBuffer(frame)
		return true
	}
}

// routeAMS forwards one AMS packet to the device named by the AMS target.
// It takes ownership of frame and recycles it once the forward completes.
func (c *Client) routeAMS(frame []byte) {
	body := frame[ams.TcpHeaderSize:]
	dest := ams.NetId(body[0:6])
	destPort := binary.LittleEndian.Uint16(body[6:8])

	err := c.router.Forward(dest, destPort, frame)
	if err == nil && c.registered {
		// Record the destination for the disconnect announcement
		// (notifyPeersClosed); written once per destination.
		key := routeKey{netId: dest, port: destPort}
		if _, ok := c.peers[key]; !ok {
			c.peers[key] = struct{}{}
		}
	}
	if err != nil {
		log.Println("Forward error:", err)
	}
	allocator.PutBuffer(frame)
}

// handleRegister performs the router side of the PortConnect handshake (see
// specs/README.md §2): it registers a route and answers with the assigned
// port. A requested port of 0 (UNFIXEDPORT) asks for a free dynamic port;
// official clients may query GetLocalId (0x1002) first. A router hello
// (0x1005) instead identifies a router-to-router link (Go extension). An
// AMS data frame as the first frame identifies an official-style remote
// link: it is adopted by source IP (see adoptRemoteByIP) and the frame is
// returned to the caller for processing.
func (c *Client) handleRegister() ([]byte, error) {
	for {
		command, pkt, err := c.readPacket()
		if err != nil {
			return nil, err
		}

		switch command {
		case ams.AmsTcpCmdGetLocalId:
			err = c.writeLocalId()
			allocator.PutBuffer(pkt)
			if err != nil {
				return nil, err
			}

		case ams.AmsTcpCmdPortConnect:
			err = c.handlePortConnect(pkt[ams.TcpHeaderSize:])
			allocator.PutBuffer(pkt)
			return nil, err

		case ams.AmsTcpCmdRouterHello:
			err = c.handleRouterHello(pkt[ams.TcpHeaderSize:])
			allocator.PutBuffer(pkt)
			return nil, err

		default:
			if command == ams.AmsTcpCmdPacket && c.adoptRemoteByIP() {
				return pkt, nil
			}
			err = fmt.Errorf("expected PortConnect (0x1000) or GetLocalId (0x1002), got 0x%04X", command)
			allocator.PutBuffer(pkt)
			return nil, err
		}
	}
}

// adoptRemoteByIP adopts an inbound connection as a remote router link when
// its source IP matches a configured remote — the official router's
// no-handshake model, in which the first AMS data frame identifies the link
// and the source IP supplies the peer's NetId. Returns false when the
// connection carries no TCP address, no configured remote matches the source
// IP, or the route is already taken (first-wins).
func (c *Client) adoptRemoteByIP() bool {
	tcpAddr, ok := c.conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return false
	}
	for _, id := range c.router.remoteOrder {
		rc, _ := c.router.configuredRemote(id)
		ip := net.ParseIP(rc.Address)
		if ip == nil {
			// Addresses may carry a port; only the host is matched.
			host, _, err := net.SplitHostPort(rc.Address)
			if err != nil {
				continue
			}
			ip = net.ParseIP(host)
		}
		if ip == nil || !ip.Equal(tcpAddr.IP) {
			continue
		}
		c.netId = id
		if !c.router.adoptRemote(id, c) {
			return false
		}
		c.router.log.Info("Remote router connected", "netid", id, "via", "ip-match")
		return true
	}
	return false
}

// handleRouterHello adopts an inbound router-to-router link: the hello
// carries the peer's AMS NetId, which must be a configured remote; the
// first connection for a NetId wins. On success the connection carries AMS
// traffic like any remote route (RunWithoutRegister's read loop).
func (c *Client) handleRouterHello(body []byte) error {
	netId, ok := ams.ParseRouterHello(body)
	if !ok {
		return fmt.Errorf("router hello payload too short: %d bytes", len(body))
	}
	rc, configured := c.router.configuredRemote(netId)
	if !configured {
		return fmt.Errorf("router hello from unconfigured NetId %v", netId)
	}
	if err := c.verifyRemoteTls(rc, netId); err != nil {
		return err
	}

	c.netId = netId
	if !c.router.adoptRemote(netId, c) {
		return fmt.Errorf("remote route for %v already established", netId)
	}

	c.router.log.Info("Remote router connected", "netid", netId)
	return nil
}

// handlePortConnect completes the PortConnect half of handleRegister.
func (c *Client) handlePortConnect(body []byte) error {
	if len(body) < 2 {
		return fmt.Errorf("PortConnect request too short: %d bytes", len(body))
	}

	requested := binary.LittleEndian.Uint16(body[0:2])
	c.netId = c.router.localNetId

	// Register before answering, so the reply carries the (possibly
	// auto-assigned) port.
	port, err := c.router.Register(c.netId, requested, c)
	if err != nil {
		return err
	}
	c.port = port
	c.registered = true

	var res [14]byte
	binary.LittleEndian.PutUint16(res[0:2], ams.AmsTcpCmdPortConnect)
	binary.LittleEndian.PutUint32(res[2:6], 8) // netid (6) + port (2)
	copy(res[6:12], c.netId[:])
	binary.LittleEndian.PutUint16(res[12:14], c.port)

	if _, err := c.conn.Write(res[:]); err != nil {
		return err
	}

	log.Printf("Registered client: %v port=%d (requested %d)\n", c.netId, c.port, requested)

	return nil
}

// writeLocalId answers a GetLocalId request with
// [cmd=0x1002][len=6][netid (6)]. The official client accepts the reply only
// when the declared length is 6.
func (c *Client) writeLocalId() error {
	var res [12]byte
	binary.LittleEndian.PutUint16(res[0:2], ams.AmsTcpCmdGetLocalId)
	binary.LittleEndian.PutUint32(res[2:6], 6) // netid (6 bytes)
	copy(res[6:12], c.router.localNetId[:])

	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.conn.Write(res[:])
	return err
}

func (c *Client) Send(data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	_, err := c.conn.Write(data)
	return err
}

func (c *Client) shutdown() {
	if c.netId != (ams.NetId{}) {
		c.router.Unregister(c.netId, c.port, c)
	}
	c.router.RemoveClient(c)

	// Announce the disconnect to the local endpoints this client talked to,
	// so they can clean up per-client state. Best effort.
	c.notifyPeersClosed()

	c.conn.Close()
}

// notifyPeersClosed sends every recorded peer a peer-closed note carrying
// this client's AMS identity.
func (c *Client) notifyPeersClosed() {
	if !c.registered || len(c.peers) == 0 {
		return
	}
	for key := range c.peers {
		peer := c.router.localPeer(key)
		if peer == nil || peer == c {
			continue
		}
		frame := make([]byte, ams.TcpHeaderSize+ams.RouterNotePeerClosedSize)
		binary.LittleEndian.PutUint16(frame[0:2], ams.AmsTcpCmdPeerClosedNote)
		binary.LittleEndian.PutUint32(frame[2:6], ams.RouterNotePeerClosedSize)
		copy(frame[ams.TcpHeaderSize:],
			ams.BuildRouterNotePeerClosed(c.netId, c.port))
		if err := peer.Send(frame); err != nil {
			log.Printf("Peer note failed: %v\n", err)
		}
	}
}
