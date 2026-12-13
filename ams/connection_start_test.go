package ams

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// TestConnectionStart drives the full client-side startup: dial the router,
// complete the PortConnect handshake, then run packets through the loop and
// worker goroutines and shut down cleanly via Close.
func TestConnectionStart(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	routerNetId := NetId{10, 0, 0, 1, 1, 1}
	assignedPort := uint16(32768)

	connCh := make(chan net.Conn, 1)
	respLenCh := make(chan int, 1)
	respCh := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}

		// PortConnect handshake.
		var req [8]byte
		if _, err := io.ReadFull(conn, req[:]); err != nil {
			conn.Close()
			return
		}
		var res [14]byte
		binary.LittleEndian.PutUint16(res[0:2], 0x1000)
		binary.LittleEndian.PutUint32(res[2:6], 8)
		copy(res[6:12], routerNetId[:])
		binary.LittleEndian.PutUint16(res[12:14], assignedPort)
		if _, err := conn.Write(res[:]); err != nil {
			conn.Close()
			return
		}
		connCh <- conn

		// The test writes the request frame from this side (like a router
		// forwarding a packet); the worker's response comes back here. The
		// request itself travels in the other direction, so it is never read
		// on this side.
		respLen := <-respLenCh
		resp := make([]byte, respLen)
		if _, err := io.ReadFull(conn, resp); err != nil {
			conn.Close()
			return
		}
		respCh <- resp
		conn.Close()
	}()

	c := NewConnection(1234, handlerFunc(func(p []byte) ([]byte, error) {
		return append([]byte{0xEE, 0xED}, p...), nil
	}), discardLogger())
	c.SetRouterAddress(ln.Addr().String())

	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if c.NetId() != routerNetId {
		t.Errorf("NetId = %v, want %v", c.NetId(), routerNetId)
	}
	if c.Port() != assignedPort {
		t.Errorf("Port = %d, want %d", c.Port(), assignedPort)
	}

	var routerConn net.Conn
	select {
	case routerConn = <-connCh:
	case <-time.After(2 * time.Second):
		t.Fatal("router side did not complete the handshake")
	}

	// A packet written from the router side must reach the handler, and the
	// handler response must come back over the same connection.
	body := []byte("hello")
	hdr := &Header{CommandID: 0x0002, DataLength: uint32(len(body))}
	frame := binary.LittleEndian.AppendUint16(nil, AmsTcpCmdPacket)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(HeaderSize+len(body)))
	frame = append(frame, hdr.Encode()...)
	frame = append(frame, body...)

	// The handler echoes the packet with a 2-byte prefix; the worker strips
	// nothing, so the response is 2 + (frame minus its TCP header).
	respLenCh <- 2 + len(frame) - TcpHeaderSize
	routerConn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := routerConn.Write(frame); err != nil {
		t.Fatalf("write frame: %v", err)
	}

	want := append([]byte{0xEE, 0xED}, frame[TcpHeaderSize:]...)
	select {
	case resp := <-respCh:
		if !bytes.Equal(resp, want) {
			t.Errorf("response = % X, want % X", resp, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler response did not arrive")
	}

	c.Close()
}

func TestConnectionStartDialFailure(t *testing.T) {
	// Reserve a port and release it again, so the dial is guaranteed to fail.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	c := NewConnection(1234, handlerFunc(func(p []byte) ([]byte, error) { return nil, nil }), discardLogger())
	c.SetRouterAddress(addr)

	if err := c.Start(); err == nil {
		t.Error("Start with an unreachable router should fail")
	}
	if c.conn != nil {
		t.Error("conn must stay nil when the dial fails")
	}
}

func TestConnectionStartRegisterFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		// Read the registration request, then hang up without answering.
		var req [8]byte
		_, _ = io.ReadFull(conn, req[:])
		_ = conn.Close()
	}()

	c := NewConnection(1234, handlerFunc(func(p []byte) ([]byte, error) { return nil, nil }), discardLogger())
	c.SetRouterAddress(ln.Addr().String())

	if err := c.Start(); err == nil {
		t.Error("Start with a router that drops the handshake should fail")
	}
	if c.conn != nil {
		t.Error("conn must be reset when registration fails")
	}
}

func TestConnectionRegisterErrorPaths(t *testing.T) {
	t.Run("WriteFails", func(t *testing.T) {
		conn, peer := net.Pipe()
		peer.Close() // the registration write now fails

		c := &Connection{conn: conn, log: discardLogger()}
		if err := c.register(); err == nil {
			t.Error("register with a dead peer should fail")
		}
	})

	t.Run("ReadFails", func(t *testing.T) {
		conn, peer := net.Pipe()
		go func() {
			var req [8]byte
			_, _ = io.ReadFull(peer, req[:])
			peer.Close() // hang up before the response arrives
		}()

		c := &Connection{conn: conn, port: 1234, log: discardLogger()}
		if err := c.register(); err == nil {
			t.Error("register with a peer that vanishes should fail")
		}
	})
}

func TestConnectionPush(t *testing.T) {
	t.Run("NotOpen", func(t *testing.T) {
		c := NewConnection(1234, handlerFunc(func(p []byte) ([]byte, error) { return nil, nil }), discardLogger())
		err := c.Push([]byte("x"))
		if err == nil {
			t.Fatal("Push on a closed connection should fail")
		}
		if err.Error() != "ams: connection is not open" {
			t.Errorf("err = %v, want 'ams: connection is not open'", err)
		}
	})

	t.Run("SendsFrame", func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c := &Connection{conn: conn, log: discardLogger()}

		frame := []byte{1, 2, 3, 4, 5}
		got := make([]byte, len(frame))
		peer.SetReadDeadline(time.Now().Add(2 * time.Second))
		readDone := make(chan error, 1)
		go func() {
			_, err := io.ReadFull(peer, got)
			readDone <- err
		}()

		if err := c.Push(frame); err != nil {
			t.Fatalf("Push: %v", err)
		}
		if err := <-readDone; err != nil {
			t.Fatalf("peer did not receive the frame: %v", err)
		}
		if string(got) != string(frame) {
			t.Errorf("got % X, want % X", got, frame)
		}
	})

	t.Run("WriteFails", func(t *testing.T) {
		conn, peer := net.Pipe()
		peer.Close()
		c := &Connection{conn: conn, log: discardLogger()}

		if err := c.Push([]byte("x")); err == nil {
			t.Error("Push with a dead peer should fail")
		}
	})
}

func TestConnectionLoopStopBranches(t *testing.T) {
	t.Run("StopAfterError", func(t *testing.T) {
		conn, peer := net.Pipe()
		c := &Connection{
			conn:    conn,
			jobs:    make(chan []byte, 1),
			stop:    make(chan struct{}),
			log:     discardLogger(),
			handler: handlerFunc(func(p []byte) ([]byte, error) { return nil, nil }),
		}

		done := make(chan struct{})
		go func() { c.loop(); close(done) }()

		// Stop first, then let the read fail: the loop must exit through the
		// isClosing branch instead of treating the failure as a peer gone.
		close(c.stop)
		peer.Close()
		waitDone(t, done, "loop on stop+EOF")
	})

	t.Run("StopWhileSendingJob", func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c := &Connection{
			conn:    conn,
			jobs:    make(chan []byte), // unbuffered, no worker: send blocks
			stop:    make(chan struct{}),
			log:     discardLogger(),
			handler: handlerFunc(func(p []byte) ([]byte, error) { return nil, nil }),
		}

		done := make(chan struct{})
		go func() { c.loop(); close(done) }()

		frame := binary.LittleEndian.AppendUint16(nil, 0)
		frame = binary.LittleEndian.AppendUint32(frame, 1)
		frame = append(frame, 0x01)
		peer.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := peer.Write(frame); err != nil {
			t.Fatalf("write packet: %v", err)
		}

		// The loop blocks handing the packet to a worker; closing stop must
		// unblock it.
		close(c.stop)
		waitDone(t, done, "loop blocked on jobs")
	})
}

func TestConnectionWorkerJobsClosed(t *testing.T) {
	c := &Connection{
		jobs:    make(chan []byte),
		stop:    make(chan struct{}),
		log:     discardLogger(),
		handler: handlerFunc(func(p []byte) ([]byte, error) { return nil, nil }),
	}

	done := make(chan struct{})
	go func() { c.worker(); close(done) }()

	close(c.jobs) // draining a closed jobs channel ends the worker
	waitDone(t, done, "worker on closed jobs")
}

func TestConnectionCloseUnblocksLoop(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()

	c := &Connection{
		conn:    conn,
		jobs:    make(chan []byte, 1),
		stop:    make(chan struct{}),
		log:     discardLogger(),
		handler: handlerFunc(func(p []byte) ([]byte, error) { return nil, nil }),
	}

	done := make(chan struct{})
	go func() { c.loop(); close(done) }()

	// Close while the loop is blocked in readPacket must end it.
	c.Close()
	waitDone(t, done, "loop on Close")
}
