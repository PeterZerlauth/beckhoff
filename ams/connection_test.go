package ams

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/allocator"
)

// handlerFunc adapts a function to the Handler interface.
type handlerFunc func([]byte) ([]byte, error)

func (f handlerFunc) HandlePacket(p []byte) ([]byte, error) { return f(p) }

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func waitDone(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not stop in time", what)
	}
}

func TestReadPacket(t *testing.T) {
	t.Run("RoundTrip", func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c := &Connection{conn: conn}

		body := []byte{1, 2, 3, 4}
		frame := binary.LittleEndian.AppendUint16(nil, 0)
		frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
		frame = append(frame, body...)
		go peer.Write(frame)

		cmd, got, err := c.readPacket()
		if err != nil {
			t.Fatalf("readPacket: %v", err)
		}
		if cmd != AmsTcpCmdPacket {
			t.Errorf("command = 0x%04X, want AmsTcpCmdPacket", cmd)
		}
		if !bytes.Equal(got, body) {
			t.Errorf("readPacket = % X, want % X", got, body)
		}
	})

	t.Run("TooLarge", func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c := &Connection{conn: conn}

		var hdr [TcpHeaderSize]byte
		binary.LittleEndian.PutUint16(hdr[0:2], 0)
		binary.LittleEndian.PutUint32(hdr[2:6], MaxPacketSize+1)
		go peer.Write(hdr[:])

		_, _, err := c.readPacket()
		if err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
			t.Errorf("err = %v, want exceeds maximum", err)
		}
	})

	t.Run("Truncated", func(t *testing.T) {
		conn, peer := net.Pipe()
		c := &Connection{conn: conn}

		var hdr [TcpHeaderSize]byte
		binary.LittleEndian.PutUint16(hdr[0:2], 0)
		binary.LittleEndian.PutUint32(hdr[2:6], 10)
		go func() {
			peer.Write(hdr[:])
			peer.Write(make([]byte, 4))
			peer.Close()
		}()

		if _, _, err := c.readPacket(); err == nil {
			t.Error("truncated packet should fail")
		}
	})
}

// sliceConn serves reads from a fixed buffer; used by the readPacket fuzzer.
type sliceConn struct {
	net.Conn
	r *bytes.Reader
}

func (s *sliceConn) Read(p []byte) (int, error) { return s.r.Read(p) }

// FuzzReadPacket feeds arbitrary bytes as an AMS/TCP stream. A successful
// read must return the declared body exactly, and the returned buffer must
// always be recyclable.
func FuzzReadPacket(f *testing.F) {
	frame := binary.LittleEndian.AppendUint16(nil, AmsTcpCmdPacket)
	frame = binary.LittleEndian.AppendUint32(frame, 4)
	frame = append(frame, 1, 2, 3, 4)
	f.Add(frame)
	f.Add([]byte{})
	f.Add([]byte{0})
	f.Add([]byte{0, 0, 0, 0, 0, 0})
	f.Add(binary.LittleEndian.AppendUint16(nil, AmsTcpCmdPortConnect))

	f.Fuzz(func(t *testing.T, data []byte) {
		c := &Connection{conn: &sliceConn{r: bytes.NewReader(data)}}

		command, buf, err := c.readPacket()
		if err != nil {
			return
		}

		wantLen := int(binary.LittleEndian.Uint32(data[2:6]))
		if len(buf) != wantLen {
			t.Fatalf("readPacket returned %d bytes, frame declares %d", len(buf), wantLen)
		}
		if want := binary.LittleEndian.Uint16(data[0:2]); command != want {
			t.Fatalf("command = 0x%04X, want 0x%04X", command, want)
		}
		// The buffer must be recyclable without panicking.
		allocator.PutBuffer(buf)
	})
}

// TestRouterNotePeerClosedCodec covers the peer-closed note payload: round
// trip, wrong note type and short payload rejected.
func TestRouterNotePeerClosedCodec(t *testing.T) {
	netId := NetId{192, 168, 1, 20, 1, 1}
	payload := BuildRouterNotePeerClosed(netId, 32768)
	if len(payload) != RouterNotePeerClosedSize {
		t.Fatalf("payload = %d bytes, want %d", len(payload), RouterNotePeerClosedSize)
	}

	gotNetId, gotPort, ok := ParseRouterNotePeerClosed(payload)
	if !ok {
		t.Fatal("ParseRouterNotePeerClosed rejected its own payload")
	}
	if gotNetId != netId || gotPort != 32768 {
		t.Errorf("parsed %v:%d, want %v:32768", gotNetId, gotPort, netId)
	}

	// A different note type is not a peer-closed note.
	bad := append([]byte(nil), payload...)
	binary.LittleEndian.PutUint16(bad[0:2], 99)
	if _, _, ok := ParseRouterNotePeerClosed(bad); ok {
		t.Error("ParseRouterNotePeerClosed accepted a foreign note type")
	}

	// A short payload is rejected.
	if _, _, ok := ParseRouterNotePeerClosed(payload[:RouterNotePeerClosedSize-1]); ok {
		t.Error("ParseRouterNotePeerClosed accepted a short payload")
	}
}

// TestRouterHelloCodec covers the router-hello payload: round trip and short
// payload rejected.
func TestRouterHelloCodec(t *testing.T) {
	netId := NetId{10, 0, 0, 2, 1, 1}
	payload := BuildRouterHello(netId)
	if len(payload) != RouterHelloSize {
		t.Fatalf("payload = %d bytes, want %d", len(payload), RouterHelloSize)
	}

	gotNetId, ok := ParseRouterHello(payload)
	if !ok {
		t.Fatal("ParseRouterHello rejected its own payload")
	}
	if gotNetId != netId {
		t.Errorf("parsed %v, want %v", gotNetId, netId)
	}

	if _, ok := ParseRouterHello(payload[:RouterHelloSize-1]); ok {
		t.Error("ParseRouterHello accepted a short payload")
	}
}

// TestLoopRouterNote checks that a router note frame goes to the note
// handler and not to the packet handler, and is dropped without a note
// handler.
func TestLoopRouterNote(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()

	notes := make(chan []byte, 1)
	packets := make(chan struct{}, 1)
	c := &Connection{
		conn: conn,
		jobs: make(chan []byte, 4),
		stop: make(chan struct{}),
		log:  discardLogger(),
		handler: handlerFunc(func(p []byte) ([]byte, error) {
			packets <- struct{}{}
			return nil, nil
		}),
		noteHandler: func(payload []byte) { notes <- append([]byte(nil), payload...) },
	}

	done := make(chan struct{})
	go func() { c.loop(); close(done) }()

	frame := binary.LittleEndian.AppendUint16(nil, AmsTcpCmdPeerClosedNote)
	frame = binary.LittleEndian.AppendUint32(frame, RouterNotePeerClosedSize)
	frame = append(frame, BuildRouterNotePeerClosed(NetId{1, 2, 3, 4, 5, 6}, 4711)...)
	peer.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := peer.Write(frame); err != nil {
		t.Fatalf("write note: %v", err)
	}

	select {
	case payload := <-notes:
		netId, port, ok := ParseRouterNotePeerClosed(payload)
		if !ok || port != 4711 || netId != (NetId{1, 2, 3, 4, 5, 6}) {
			t.Errorf("note payload = % X, want a peer-closed note for 1.2.3.4.5.6:4711", payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("note handler did not receive the note")
	}

	// The packet handler stays untouched.
	select {
	case <-packets:
		t.Error("packet handler received the router note")
	case <-time.After(100 * time.Millisecond):
	}

	c.Close()
	waitDone(t, done, "loop")
}

func TestSend(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()

	logBuf := &bytes.Buffer{}
	c := &Connection{conn: conn, log: slog.New(slog.NewTextHandler(logBuf, nil))}

	peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	readDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 3)
		_, err := io.ReadFull(peer, buf)
		if err == nil && string(buf) != "abc" {
			err = errors.New("wrong data")
		}
		readDone <- err
	}()

	c.send([]byte("abc"))
	if err := <-readDone; err != nil {
		t.Fatalf("peer did not receive data: %v", err)
	}

	// After the connection is closed, send must fail gracefully and log.
	conn.Close()
	c.send([]byte("x"))
	if !strings.Contains(logBuf.String(), "send failed") {
		t.Errorf("log = %q, want send failure", logBuf.String())
	}
}

func TestRegisterHandshake(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()

	c := &Connection{conn: conn, log: discardLogger()}
	c.port = 1234

	peerNetId := NetId{1, 2, 3, 4, 5, 6}
	checkCh := make(chan error, 1)
	go func() {
		var req [8]byte
		peer.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(peer, req[:]); err != nil {
			checkCh <- err
			return
		}
		// Official PortConnect: cmd 0x1000, length 2, requested port.
		if got := binary.LittleEndian.Uint16(req[0:2]); got != 0x1000 {
			checkCh <- fmt.Errorf("command = 0x%04X, want 0x1000", got)
			return
		}
		if got := binary.LittleEndian.Uint32(req[2:6]); got != 2 {
			checkCh <- fmt.Errorf("length = %d, want 2", got)
			return
		}
		if got := binary.LittleEndian.Uint16(req[6:8]); got != 1234 {
			checkCh <- fmt.Errorf("requested port = %d, want 1234", got)
			return
		}

		var res [14]byte
		binary.LittleEndian.PutUint16(res[0:2], 0x1000)
		binary.LittleEndian.PutUint32(res[2:6], 8)
		copy(res[6:12], peerNetId[:])
		binary.LittleEndian.PutUint16(res[12:14], 1234)
		_, err := peer.Write(res[:])
		checkCh <- err
	}()

	if err := c.register(); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := <-checkCh; err != nil {
		t.Fatalf("request check: %v", err)
	}
	if c.netid != peerNetId {
		t.Errorf("netid = %v, want %v", c.netid, peerNetId)
	}
	if c.port != 1234 {
		t.Errorf("port = %d, want 1234", c.port)
	}
}

func TestLoopWorkerClose(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()

	got := make(chan []byte, 1)
	c := &Connection{
		conn: conn,
		jobs: make(chan []byte, 4),
		stop: make(chan struct{}),
		log:  discardLogger(),
		handler: handlerFunc(func(p []byte) ([]byte, error) {
			got <- append([]byte(nil), p...)
			return []byte{0xAA, 0xBB}, nil
		}),
	}

	loopDone := make(chan struct{})
	go func() { c.loop(); close(loopDone) }()
	workerDone := make(chan struct{})
	go func() { c.worker(); close(workerDone) }()

	body := []byte{1, 2, 3, 4}
	frame := binary.LittleEndian.AppendUint16(nil, 0)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
	frame = append(frame, body...)
	peer.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := peer.Write(frame); err != nil {
		t.Fatalf("write packet: %v", err)
	}

	select {
	case b := <-got:
		if !bytes.Equal(b, body) {
			t.Errorf("handler got % X, want % X", b, body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not receive packet")
	}

	// The handler response is sent back over the connection unchanged.
	peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	resp := make([]byte, 2)
	if _, err := io.ReadFull(peer, resp); err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp[0] != 0xAA || resp[1] != 0xBB {
		t.Errorf("response = % X, want AA BB", resp)
	}

	c.Close()
	waitDone(t, loopDone, "loop")
	waitDone(t, workerDone, "worker")
}

func TestWorkerHandlerErrorSendsNothing(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()

	handled := make(chan struct{})
	c := &Connection{
		conn: conn,
		jobs: make(chan []byte, 4),
		stop: make(chan struct{}),
		log:  discardLogger(),
		handler: handlerFunc(func(p []byte) ([]byte, error) {
			close(handled)
			return nil, errors.New("boom")
		}),
	}

	loopDone := make(chan struct{})
	go func() { c.loop(); close(loopDone) }()
	workerDone := make(chan struct{})
	go func() { c.worker(); close(workerDone) }()

	frame := binary.LittleEndian.AppendUint16(nil, 0)
	frame = binary.LittleEndian.AppendUint32(frame, 1)
	frame = append(frame, 0x01)
	peer.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := peer.Write(frame); err != nil {
		t.Fatalf("write packet: %v", err)
	}

	select {
	case <-handled:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not receive packet")
	}

	// A handler error must not produce a response.
	peer.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("read err = %v, want deadline exceeded (no response)", err)
	}

	c.Close()
	waitDone(t, loopDone, "loop")
	waitDone(t, workerDone, "worker")
}

func TestLoopEOF(t *testing.T) {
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

	// The peer vanishing ends the loop without closing the stop channel.
	peer.Close()
	waitDone(t, done, "loop on EOF")
}

func TestIsClosing(t *testing.T) {
	stop := make(chan struct{})
	c := &Connection{stop: stop}

	if c.isClosing() {
		t.Error("isClosing = true before stop")
	}
	close(stop)
	if !c.isClosing() {
		t.Error("isClosing = false after stop")
	}
}

func TestConnectionGettersAndClose(t *testing.T) {
	conn, peer := net.Pipe()

	c := NewConnection(851, handlerFunc(func(p []byte) ([]byte, error) { return nil, nil }), discardLogger())
	if c.Port() != 851 {
		t.Errorf("Port = %d, want 851", c.Port())
	}
	if c.NetId() != (NetId{}) {
		t.Errorf("NetId = %v, want zero before registration", c.NetId())
	}

	c.SetRouterAddress("127.0.0.1:50000")
	if c.routerAddr != "127.0.0.1:50000" {
		t.Errorf("routerAddr = %q, want 127.0.0.1:50000", c.routerAddr)
	}

	// Close on a live connection is idempotent and ends the peer side.
	c.conn = conn
	c.stop = make(chan struct{})
	c.Close()
	c.Close()

	if !c.isClosing() {
		t.Error("stop channel not closed by Close")
	}
	peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("peer read err = %v, want EOF", err)
	}
}
