package router

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"sync"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// client
type Client struct {
	conn   net.Conn
	router *Router
	netId  ams.NetId
	port   uint16
	mu     sync.Mutex

	// registered marks a client that completed the PortConnect handshake
	// (a local device, server or client alike). Only registered clients
	// get peer tracking and announce their disconnect: remote router
	// connections manage their own clients and must not emit notes into
	// the local network.
	registered bool

	// peers records the local routes this client forwarded packets to, so
	// its disconnect can be announced to them (ams.RouterNotePeerClosed
	// — the server uses it to reap the client's orphaned device
	// notifications and fire lifecycle hooks). Only touched from this
	// client's own goroutine (routeAMS and the deferred shutdown run
	// sequentially), so it needs no lock.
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

	if err := c.handleRegister(); err != nil {
		log.Println("Register failed:", err)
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
// 6-byte header (command word + LE32 length) followed by length bytes of
// body. It returns the command word and the whole frame, header included.
// The caller owns frame and recycles it with ams.PutBuffer.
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

	// One pooled buffer for the whole frame, read directly into place: no
	// per-packet body allocation and no reassembly copy when forwarding.
	frame = ams.GetBuffer(ams.TcpHeaderSize + int(length))
	copy(frame[0:ams.TcpHeaderSize], tcp[:])
	if _, err = io.ReadFull(c.conn, frame[ams.TcpHeaderSize:]); err != nil {
		return command, nil, err
	}

	return command, frame, nil
}

func (c *Client) readLoop() {
	for {
		command, frame, err := c.readPacket()
		if err != nil {
			return
		}

		switch command {
		case ams.AmsTcpCmdPacket:
			if len(frame)-ams.TcpHeaderSize < ams.HeaderSize {
				log.Println("AMS packet too short:", len(frame)-ams.TcpHeaderSize)
				ams.PutBuffer(frame)
				return
			}
			c.routeAMS(frame) // takes ownership: recycles the frame
			continue

		case ams.AmsTcpCmdPortClose:
			// The peer releases its AMS port. Returning from readLoop
			// triggers the deferred shutdown, which unregisters the route
			// and closes the connection.
			ams.PutBuffer(frame)
			log.Printf("Port close: %v:%d\n", c.netId, c.port)
			return

		default:
			log.Println("Unsupported AMS/TCP command:", command)
			ams.PutBuffer(frame)
		}
	}
}

// routeAMS forwards one AMS packet (frame = TCP header + 32-byte AMS header
// + ADS data) to the device named by the AMS target NetId and target port.
// It takes ownership of frame and recycles it once the forward completes —
// Forward writes the frame synchronously, so the buffer is free afterwards.
func (c *Client) routeAMS(frame []byte) {
	body := frame[ams.TcpHeaderSize:]
	dest := ams.NetId(body[0:6])
	destPort := binary.LittleEndian.Uint16(body[6:8])

	err := c.router.Forward(dest, destPort, frame)
	if err == nil && c.registered {
		// Record the destination so this endpoint can be told when the
		// client disconnects (see notifyPeersClosed). The map write only
		// happens on the first packet to each destination.
		key := routeKey{netId: dest, port: destPort}
		if _, ok := c.peers[key]; !ok {
			c.peers[key] = struct{}{}
		}
	}
	if err != nil {
		log.Println("Forward error:", err)
	}
	ams.PutBuffer(frame)
}

// handleRegister performs the router side of the official PortConnect
// handshake: the peer sends [cmd=0x1000][len=2][port (LE16)] and the router
// answers with [cmd=0x1000][len=8][netid (6)][port (LE16)], registering a
// route. Local devices (servers and clients alike) share the router's NetId
// and are told apart by their AMS port. A requested port of 0 (UNFIXEDPORT)
// asks the router to assign a free dynamic port, as official TwinCAT clients
// do.
//
// Official clients may query the router with GetLocalId (AMS/TCP 0x1002)
// before registering — the request is answered and the handshake continues on
// the same connection.
func (c *Client) handleRegister() error {
	for {
		command, frame, err := c.readPacket()
		if err != nil {
			return err
		}

		switch command {
		case ams.AmsTcpCmdGetLocalId:
			err = c.writeLocalId()
			ams.PutBuffer(frame)
			if err != nil {
				return err
			}

		case ams.AmsTcpCmdPortConnect:
			err = c.handlePortConnect(frame[ams.TcpHeaderSize:])
			ams.PutBuffer(frame)
			return err

		default:
			err = fmt.Errorf("expected PortConnect (0x1000) or GetLocalId (0x1002), got 0x%04X", command)
			ams.PutBuffer(frame)
			return err
		}
	}
}

// handlePortConnect completes the PortConnect half of handleRegister.
func (c *Client) handlePortConnect(body []byte) error {
	if len(body) < 2 {
		return fmt.Errorf("PortConnect request too short: %d bytes", len(body))
	}

	requested := binary.LittleEndian.Uint16(body[0:2])
	c.netId = c.router.localNetId

	// Register before answering, so the reply carries the (possibly
	// auto-assigned) port and a failed registration never leaves the peer
	// with a route it cannot use.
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

// writeLocalId answers the router-level GetLocalId request (AMS/TCP 0x1002)
// with the router's local AMS NetId: [cmd=0x1002][len=6][netid (6)]. The
// official client uses the request to discover the router's NetId and accepts
// the reply only when the declared length is 6, so the layout is exact.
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

	// Announce the disconnect to the local endpoints this client talked
	// to, so they can clean up per-client state (orphaned device
	// notifications, lifecycle hooks). Best effort: a peer that is gone
	// or unreachable is simply skipped.
	c.notifyPeersClosed()

	c.conn.Close()
}

// notifyPeersClosed sends every recorded peer a peer-closed note
// (ams.BuildRouterNotePeerClosed) carrying this client's AMS identity.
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
		binary.LittleEndian.PutUint16(frame[0:2], ams.AmsTcpCmdRouterNote)
		binary.LittleEndian.PutUint32(frame[2:6], ams.RouterNotePeerClosedSize)
		copy(frame[ams.TcpHeaderSize:],
			ams.BuildRouterNotePeerClosed(c.netId, c.port))
		if err := peer.Send(frame); err != nil {
			log.Printf("Peer note failed: %v\n", err)
		}
	}
}
