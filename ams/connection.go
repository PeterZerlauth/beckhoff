package ams

import (
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"

	"github.com/PeterZerlauth/beckhoff/allocator"
)

// Handler processes one AMS packet. The connection owns both buffers: it
// recycles req and the returned response with allocator.PutBuffer after the
// call, so implementations must not retain either buffer.
type Handler interface {
	HandlePacket(req []byte) ([]byte, error)
}

type Connection struct {
	conn net.Conn

	port  uint16
	netid NetId

	// routerAddr overrides the default router endpoint dialed by Start.
	routerAddr string

	handler Handler
	log     *slog.Logger

	// noteHandler receives the payloads of router note frames
	// (AmsTcpCmdRouterNote, AmsTcpCmdPeerClosedNote) instead of them going
	// to the packet handler. It runs on the reader goroutine and must not
	// block: the payload buffer is recycled right after it returns.
	noteHandler func(payload []byte)

	jobs chan []byte
	stop chan struct{}

	wmu       sync.Mutex
	closeOnce sync.Once
}

// SetNoteHandler sets the handler for router note frames. Notes without a
// handler are dropped.
func (c *Connection) SetNoteHandler(fn func(payload []byte)) {
	c.noteHandler = fn
}

const defaultRouterAddress = "127.0.0.1:48898"

// SetRouterAddress overrides the AMS router endpoint (host:port) this
// connection dials in Start. Must be called before Start.
func (c *Connection) SetRouterAddress(addr string) {
	c.routerAddr = addr
}

func NewConnection(port uint16, h Handler, log *slog.Logger) *Connection {
	return &Connection{
		port:    port,
		handler: h,
		log:     log,
		jobs:    make(chan []byte, 1024),
		stop:    make(chan struct{}),
	}
}

func (c *Connection) Start() error {
	routerAddr := c.routerAddr
	if routerAddr == "" {
		routerAddr = defaultRouterAddress
	}

	conn, err := net.Dial("tcp", routerAddr)
	if err != nil {
		c.log.Error("connection failed", "error", err)
		return err
	}
	c.conn = conn

	if err := c.register(); err != nil {
		_ = c.conn.Close()
		c.conn = nil
		c.log.Error("register failed", "error", err)
		return err
	}

	for i := 0; i < 4; i++ {
		go c.worker()
	}

	go c.loop()
	return nil
}

func (c *Connection) register() error {
	var req [8]byte
	req[1] = 16
	req[2] = 2
	binary.LittleEndian.PutUint16(req[6:], c.port)

	if _, err := c.conn.Write(req[:]); err != nil {
		c.log.Error("Write failed", "error", err)
		return err
	}

	var res [14]byte
	if _, err := io.ReadFull(c.conn, res[:]); err != nil {
		c.log.Error("Read failed", "error", err)
		return err
	}

	copy(c.netid[:], res[6:12])
	c.port = binary.LittleEndian.Uint16(res[12:14])

	return nil
}

// func (c *Connection) unregister() error {
// 	// @toDo
// 	var req [8]byte

// 	req[0] = 0
// 	req[1] = 0
// 	req[2] = 3
// 	req[3] = 0

// 	binary.LittleEndian.PutUint16(req[6:], c.port)

// 	if _, err := c.conn.Write(req[:]); err != nil {
// 		c.log.Error("Unregister write failed", "error", err)
// 		return err
// 	}

// 	var res [8]byte
// 	if _, err := io.ReadFull(c.conn, res[:]); err != nil {
// 		c.log.Error("Unregister read failed", "error", err)
// 		return err
// 	}

// 	return nil
// }

func (c *Connection) Close() {
	c.closeOnce.Do(func() {
		if c.conn != nil {
			// c.unregister()
			close(c.stop)
			_ = c.conn.Close()
		}
	})
}

func (c *Connection) loop() {
	for {
		select {
		case <-c.stop:
			return
		default:
		}

		command, p, err := c.readPacket()
		if err != nil {
			if c.isClosing() {
				return
			}
			if err == io.EOF {
				return
			}

			c.log.Error("connection closed", "err", err)
			return
		}

		if command == AmsTcpCmdPacket {
			select {
			case c.jobs <- p:
			case <-c.stop:
				allocator.PutBuffer(p)
				return
			}
			continue
		}

		// Router-level frame: a note goes to the note handler, anything
		// else is dropped.
		if (command == AmsTcpCmdRouterNote || command == AmsTcpCmdPeerClosedNote) && c.noteHandler != nil {
			c.noteHandler(p)
		}
		allocator.PutBuffer(p)
	}
}

func (c *Connection) isClosing() bool {
	select {
	case <-c.stop:
		return true
	default:
		return false
	}
}

func (c *Connection) worker() {
	for {
		select {
		case <-c.stop:
			return

		case p, ok := <-c.jobs:
			if !ok {
				return
			}

			resp, err := c.handler.HandlePacket(p)
			if err == nil && resp != nil {
				c.send(resp)
			}
			// The response came from the pool: recycle it once sent or
			// dropped.
			if resp != nil {
				allocator.PutBuffer(resp)
			}

			allocator.PutBuffer(p)
		}
	}
}

// readPacket reads one AMS/TCP frame into a pooled buffer and returns the
// frame's command word plus the body. The caller owns buf and recycles it
// with allocator.PutBuffer.
func (c *Connection) readPacket() (command uint16, buf []byte, err error) {
	var tcp [TcpHeaderSize]byte

	_, err = io.ReadFull(c.conn, tcp[:])
	if err != nil {
		return 0, nil, err
	}
	command = binary.LittleEndian.Uint16(tcp[0:2])

	length := binary.LittleEndian.Uint32(tcp[2:])
	if length > MaxPacketSize {
		return command, nil, fmt.Errorf("packet length %d exceeds maximum %d", length, MaxPacketSize)
	}
	if length == 0 {
		// A frame always declares its body length; zero is malformed.
		return command, nil, fmt.Errorf("zero-length packet")
	}

	// Pooled buffer; the worker recycles it with allocator.PutBuffer.
	buf = allocator.GetBuffer(int(length))

	_, err = io.ReadFull(c.conn, buf)
	if err != nil {
		allocator.PutBuffer(buf)
		return command, nil, err
	}

	return command, buf, nil
}

func (c *Connection) send(buf []byte) {
	c.wmu.Lock()
	if _, err := c.conn.Write(buf); err != nil {
		c.log.Error("send failed", "error", err)
	}
	c.wmu.Unlock()
}

// Push sends a complete AMS/TCP frame and reports write errors to the
// caller — for unsolicited, server-initiated packets such as device
// notifications. The internal send only logs errors.
func (c *Connection) Push(frame []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.conn == nil {
		return fmt.Errorf("ams: connection is not open")
	}
	_, err := c.conn.Write(frame)
	return err
}

func (c *Connection) NetId() NetId {
	return c.netid
}

func (c *Connection) Port() uint16 {
	return c.port
}
