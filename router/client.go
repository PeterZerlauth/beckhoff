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
	// outbound marks a client this router dialed (see dialRemote). An
	// inbound remote link that carries data supersedes such a dial so two
	// routers that dial each other converge on one link; see
	// replaceRemoteDial.
	outbound bool
	// tls marks a Secure ADS router-to-router link (router_specs.md §3.8).
	// Such a connection carries AMS frames without the 6-byte AMS/TCP
	// header: reads synthesize the header so downstream processing is
	// unchanged, writes strip it. See readTLSPacket and Send.
	tls bool
	mu  sync.Mutex

	// notifMu guards notifs.
	notifMu sync.Mutex
	// notifs holds the device notifications this client registered with
	// servers, keyed by (handle, server). The router deletes them when the
	// client disconnects (router_specs.md §4.4). Handles are recorded from
	// the server's connection goroutine, so notifMu serializes them against
	// this client's own disconnect cleanup.
	notifs map[clientNotif]struct{}
}

func NewClient(conn net.Conn, r *Router) *Client {
	return &Client{
		conn:   conn,
		router: r,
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

// readPacket reads one AMS frame into a single pooled buffer and returns the
// command word and the whole frame; the caller recycles it with
// allocator.Default.Free. Plain AMS/TCP connections carry a 6-byte header
// (command word + LE32 length) before the body; Secure ADS (TLS) links carry
// the AMS header directly and are handled by readTLSPacket.
func (c *Client) readPacket() (command uint16, frame []byte, err error) {
	if c.tls {
		return c.readTLSPacket()
	}
	return c.readPlainPacket()
}

// readPlainPacket reads one AMS/TCP frame: the 6-byte header (command word +
// LE32 length) plus the body.
func (c *Client) readPlainPacket() (command uint16, frame []byte, err error) {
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
	frame = allocator.Default.Allocate(ams.TcpHeaderSize + int(length))
	copy(frame[0:ams.TcpHeaderSize], tcp[:])
	if _, err = io.ReadFull(c.conn, frame[ams.TcpHeaderSize:]); err != nil {
		allocator.Default.Free(frame)
		return command, nil, err
	}

	return command, frame, nil
}

// readTLSPacket reads one AMS frame from a Secure ADS (TLS) link. Frames
// inside TLS carry no 6-byte AMS/TCP header: they start with the 32-byte AMS
// header, whose DataLength (bytes 20:24) delimits the data that follows. The
// 6-byte header is synthesized here so processFrame and routeAMS see the same
// layout as on a plain connection.
func (c *Client) readTLSPacket() (command uint16, frame []byte, err error) {
	var hdr [ams.HeaderSize]byte
	if _, err = io.ReadFull(c.conn, hdr[:]); err != nil {
		return
	}

	dataLen := binary.LittleEndian.Uint32(hdr[20:24])
	// Bound the payload before adding the header size: a DataLength near
	// 2^32 would otherwise wrap the sum below ams.MaxPacketSize.
	if dataLen > ams.MaxPacketSize-ams.HeaderSize {
		return 0, nil, fmt.Errorf("packet too large: %d", dataLen)
	}
	total := uint32(ams.HeaderSize) + dataLen

	frame = allocator.Default.Allocate(ams.TcpHeaderSize + int(total))
	binary.LittleEndian.PutUint16(frame[0:2], ams.AmsTcpCmdPacket)
	binary.LittleEndian.PutUint32(frame[2:6], total)
	copy(frame[ams.TcpHeaderSize:], hdr[:])
	if _, err = io.ReadFull(c.conn, frame[ams.TcpHeaderSize+ams.HeaderSize:]); err != nil {
		allocator.Default.Free(frame)
		return ams.AmsTcpCmdPacket, nil, err
	}

	return ams.AmsTcpCmdPacket, frame, nil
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
			allocator.Default.Free(frame)
			return false
		}
		c.routeAMS(frame) // takes ownership: recycles the frame
		return true

	case ams.AmsTcpCmdPortClose:
		// The peer releases its AMS port; the deferred shutdown
		// unregisters the route and closes the connection.
		allocator.Default.Free(frame)
		log.Printf("Port close: %v:%d\n", c.netId, c.port)
		return false

	default:
		log.Println("Unsupported AMS/TCP command:", command)
		allocator.Default.Free(frame)
		return true
	}
}

// routeAMS forwards one AMS packet to the device named by the AMS target.
// It takes ownership of frame and recycles it once the forward completes.
func (c *Client) routeAMS(frame []byte) {
	body := frame[ams.TcpHeaderSize:]
	dest := ams.NetId(body[0:6])
	destPort := binary.LittleEndian.Uint16(body[6:8])

	// Watch Add/DeleteDeviceNotification traffic so disconnects can clean up
	// (router_specs.md §4.4); a no-op for every other command.
	c.router.trackNotifFrame(c, body)

	if err := c.router.Forward(dest, destPort, frame); err != nil {
		log.Println("Forward error:", err)
	}
	allocator.Default.Free(frame)
}

// handleRegister performs the router side of the PortConnect handshake (see
// specifications/router_specs.md §3.6): it registers a route and answers with the assigned
// port. A requested port of 0 (UNFIXEDPORT) asks for a free dynamic port;
// official clients may query GetLocalId (0x1002) first. An AMS data frame
// as the first frame identifies a remote router link: it is adopted by
// source IP (see adoptRemoteByIP) and the frame is returned to the caller
// for processing.
func (c *Client) handleRegister() ([]byte, error) {
	for {
		command, pkt, err := c.readPacket()
		if err != nil {
			return nil, err
		}

		switch command {
		case ams.AmsTcpCmdGetLocalId:
			err = c.writeLocalId()
			allocator.Default.Free(pkt)
			if err != nil {
				return nil, err
			}

		case ams.AmsTcpCmdPortConnect:
			err = c.handlePortConnect(pkt[ams.TcpHeaderSize:])
			allocator.Default.Free(pkt)
			return nil, err

		default:
			if command == ams.AmsTcpCmdPacket && c.adoptRemoteByIP() {
				return pkt, nil
			}
			err = fmt.Errorf("expected PortConnect (0x1000) or GetLocalId (0x1002), got 0x%04X", command)
			allocator.Default.Free(pkt)
			return nil, err
		}
	}
}

// adoptRemoteByIP adopts an inbound connection as a remote router link when
// its source IP matches a configured remote — the official router's
// no-handshake model, in which the first AMS data frame identifies the link
// and the source IP supplies the peer's NetId. If the route is already taken
// by this router's own outbound dial, the inbound link supersedes it; an
// established inbound route is kept instead (first-wins). Returns false when
// the connection carries no TCP address, no configured remote matches the
// source IP, or a first-wins rejection applies.
func (c *Client) adoptRemoteByIP() bool {
	tcpAddr, ok := c.conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return false
	}
	for _, id := range c.router.remoteMatchesIP(tcpAddr.IP) {
		c.netId = id
		if c.router.adoptRemote(id, c) {
			c.router.log.Info("Remote router connected", "netid", id, "via", "ip-match")
			return true
		}
		// A route for this NetId already exists. When it is this router's
		// own outbound dial, the peer dialed in as well: the inbound link
		// carries the peer's traffic, so it takes over and the redundant
		// dial is closed. This is how two routers that dial each other
		// converge on a single link.
		if c.router.replaceRemoteDial(id, c) {
			c.router.log.Info("Remote router connected", "netid", id, "via", "ip-match", "superseded", "outbound dial")
			return true
		}
		return false
	}
	return false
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

	if c.tls && len(data) >= ams.TcpHeaderSize {
		// Secure ADS frames carry no 6-byte AMS/TCP header: strip it so the
		// AMS header is what goes on the wire.
		data = data[ams.TcpHeaderSize:]
	}
	_, err := c.conn.Write(data)
	return err
}

func (c *Client) shutdown() {
	// Delete the device notifications this client registered before the
	// route disappears, so the servers stop pushing to a dead connection
	// (router_specs.md §4.4).
	c.router.cleanupClientNotifications(c)

	if c.netId != (ams.NetId{}) {
		c.router.Unregister(c.netId, c.port, c)
	}
	c.router.RemoveClient(c)

	c.conn.Close()
}
