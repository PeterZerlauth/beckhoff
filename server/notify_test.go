package server_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/server"
)

// fakeNetId / fakePort are the AMS address the fake router answers with
// during the PortConnect handshake; they become the server's source address
// in every frame it pushes.
var (
	fakeNetId = ams.NetId{192, 168, 1, 20, 1, 1}
	fakePort  = uint16(25000)
)

// clientNetId / clientPort are the AMS source address of the request that
// registers a notification (see buildReq): samples for that notification are
// pushed back to this address.
var (
	clientNetId = ams.NetId{192, 168, 1, 30, 1, 1}
	clientPort  = uint16(40000)
)

// fakeRouter is a minimal stand-in for the AMS router in server unit tests:
// it accepts the server's connection, completes the official PortConnect
// handshake and then collects every AMS/TCP frame the server writes to it.
type fakeRouter struct {
	ln net.Listener

	mu     sync.Mutex
	conn   net.Conn
	frames chan []byte
}

func newFakeRouter(t *testing.T) *fakeRouter {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake router listen: %v", err)
	}
	fr := &fakeRouter{ln: ln, frames: make(chan []byte, 64)}

	go fr.serve()

	t.Cleanup(func() {
		_ = ln.Close()
		fr.closeConn()
	})

	return fr
}

func (fr *fakeRouter) addr() string { return fr.ln.Addr().String() }

// serve accepts the server's connection, handshakes and then records every
// pushed frame.
func (fr *fakeRouter) serve() {
	conn, err := fr.ln.Accept()
	if err != nil {
		return // listener closed: the test is over
	}

	if err := fr.handshake(conn); err != nil {
		_ = conn.Close()
		return
	}

	fr.mu.Lock()
	fr.conn = conn
	fr.mu.Unlock()

	defer conn.Close()

	for {
		var tcp [ams.TcpHeaderSize]byte
		if _, err := io.ReadFull(conn, tcp[:]); err != nil {
			return
		}
		length := binary.LittleEndian.Uint32(tcp[2:6])
		if length == 0 || length > ams.MaxPacketSize {
			return
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		full := make([]byte, ams.TcpHeaderSize+length)
		copy(full, tcp[:])
		copy(full[ams.TcpHeaderSize:], body)
		fr.frames <- full
	}
}

// handshake performs the router side of the official PortConnect exchange:
// [cmd=0x1000][len=2][port (LE16)] in, [cmd=0x1000][len=8][netid][port] out.
func (fr *fakeRouter) handshake(conn net.Conn) error {
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetDeadline(time.Time{})

	var req [8]byte
	if _, err := io.ReadFull(conn, req[:]); err != nil {
		return err
	}
	if got := binary.LittleEndian.Uint16(req[0:2]); got != ams.AmsTcpCmdPortConnect {
		return fmt.Errorf("expected PortConnect (0x1000), got 0x%04X", got)
	}

	var res [14]byte
	binary.LittleEndian.PutUint16(res[0:2], ams.AmsTcpCmdPortConnect)
	binary.LittleEndian.PutUint32(res[2:6], 8) // netid (6) + port (2)
	copy(res[6:12], fakeNetId[:])
	binary.LittleEndian.PutUint16(res[12:14], fakePort)
	_, err := conn.Write(res[:])
	return err
}

// closeConn kills the server's connection with a reset, so the next push by
// the server fails. Callers should give the reset a moment to arrive before
// triggering a push.
func (fr *fakeRouter) closeConn() {
	fr.mu.Lock()
	conn := fr.conn
	fr.mu.Unlock()
	if conn == nil {
		return
	}
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetLinger(0) // close with RST, not FIN
	}
	_ = conn.Close()
}

// nextFrame returns the next frame pushed by the server, failing the test on
// timeout.
func (fr *fakeRouter) nextFrame(t *testing.T) []byte {
	t.Helper()
	select {
	case f := <-fr.frames:
		return f
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a pushed frame")
		return nil
	}
}

// expectNoFrame verifies that the server pushes nothing within d.
func (fr *fakeRouter) expectNoFrame(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case f := <-fr.frames:
		t.Fatalf("unexpected frame: % X", f)
	case <-time.After(d):
	}
}

// parsePushedFrame decodes a frame the fake router received and validates
// the AMS/TCP framing.
func parsePushedFrame(t *testing.T, frame []byte) (*ams.Header, []byte) {
	t.Helper()
	if len(frame) < ams.TcpHeaderSize+ams.HeaderSize {
		t.Fatalf("pushed frame too short: %d bytes", len(frame))
	}

	tcp := frame[:ams.TcpHeaderSize]
	if got, want := binary.LittleEndian.Uint32(tcp[2:6]), uint32(len(frame)-ams.TcpHeaderSize); got != want {
		t.Errorf("AMS/TCP length = %d, want %d", got, want)
	}

	h, err := ams.Decode(frame[ams.TcpHeaderSize:])
	if err != nil {
		t.Fatalf("decode AMS header: %v", err)
	}
	return h, frame[ams.TcpHeaderSize+ams.HeaderSize:]
}

// writePayload builds the ADS Write request payload: index group (4) + index
// offset (4) + length (4) + data.
func writePayload(group, offset uint32, data []byte) []byte {
	req := le32(group)
	req = append(req, le32(offset)...)
	req = append(req, le32(uint32(len(data)))...)
	return append(req, data...)
}

// startNotifServer starts a server against the fake router. It exposes a
// uint16 at (1,1) (cycle source), plus readable/writable uint16s at (1,5)
// and (1,7) (on-change source). The server is stopped when the test ends.
func startNotifServer(t *testing.T, fr *fakeRouter) *server.Server {
	t.Helper()
	logger.GetLogger(t.TempDir(), 7)

	var v uint16 // only touched from callbacks, which the server serialises
	srv := server.NewServer(25000, "NotifTest")
	srv.SetRouterAddress(fr.addr())
	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && (indexOffset == 1 || indexOffset == 5 || indexOffset == 7) && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, v)
			return ads.NoError
		}
		return ads.SymbolNotFound
	}
	srv.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1 && (indexOffset == 1 || indexOffset == 5 || indexOffset == 7) && len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.SymbolNotFound
	}

	if err := srv.Start(); err != nil {
		t.Fatalf("server start: %v", err)
	}
	t.Cleanup(srv.Stop)
	return srv
}

func TestNotificationOnChaPush(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	_, body := handle(t, srv, notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])
	if h == 0 {
		t.Fatal("notification handle = 0, want non-zero")
	}

	// The write response is returned only after the (synchronous) push, so
	// the frame is already queued when handle returns.
	handle(t, srv, buildReq(ads.CmdWrite, 2, writePayload(1, 7, []byte{0x39, 0x00})))
	hdr, payload := parsePushedFrame(t, fr.nextFrame(t))

	if hdr.CommandID != ads.CmdNotification {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdNotification)
	}
	if hdr.TargetNetId != clientNetId || hdr.TargetPort != clientPort {
		t.Errorf("target = %v:%d, want %v:%d", hdr.TargetNetId, hdr.TargetPort, clientNetId, clientPort)
	}
	if hdr.SourceNetId != fakeNetId || hdr.SourcePort != fakePort {
		t.Errorf("source = %v:%d, want %v:%d", hdr.SourceNetId, hdr.SourcePort, fakeNetId, fakePort)
	}
	if hdr.InvokeID != 0 {
		t.Errorf("InvokeID = %d, want 0 (unsolicited)", hdr.InvokeID)
	}

	// AdsNotificationHeader: handle (4) + FILETIME (8) + sample size (4) + data.
	if got := binary.LittleEndian.Uint32(payload[0:4]); got != h {
		t.Errorf("notification handle = %d, want %d", got, h)
	}
	if got := binary.LittleEndian.Uint32(payload[12:16]); got != 2 {
		t.Errorf("sample size = %d, want 2", got)
	}
	if !bytes.Equal(payload[16:18], []byte{0x39, 0x00}) {
		t.Errorf("sample = % X, want 39 00", payload[16:18])
	}
	// The timestamp must be a plausible FILETIME (within a minute of now).
	const windowsToUnix = 116444736000000000
	ft := binary.LittleEndian.Uint64(payload[4:12])
	lo := uint64(time.Now().Add(-time.Minute).Unix())*10_000_000 + windowsToUnix
	hi := uint64(time.Now().Add(time.Minute).Unix())*10_000_000 + windowsToUnix
	if ft < lo || ft > hi {
		t.Errorf("FILETIME %d outside plausible range [%d, %d]", ft, lo, hi)
	}

	// Writing the same value again must not push (on-change semantics).
	handle(t, srv, buildReq(ads.CmdWrite, 3, writePayload(1, 7, []byte{0x39, 0x00})))
	fr.expectNoFrame(t, 200*time.Millisecond)

	// A different value pushes again.
	handle(t, srv, buildReq(ads.CmdWrite, 4, writePayload(1, 7, []byte{0x3A, 0x00})))
	_, payload = parsePushedFrame(t, fr.nextFrame(t))
	if !bytes.Equal(payload[16:18], []byte{0x3A, 0x00}) {
		t.Errorf("sample = % X, want 3A 00", payload[16:18])
	}

	// A successful write to an address without a notification must not push.
	handle(t, srv, buildReq(ads.CmdWrite, 5, writePayload(1, 5, []byte{1, 0})))
	fr.expectNoFrame(t, 200*time.Millisecond)
}

func TestNotificationCyclePush(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	// 100ms cycle: samples are pushed without any writes.
	_, body := handle(t, srv, notifReq(1, 1, 2, ads.AdsTransServerCycle, 0, 100))
	h := binary.LittleEndian.Uint32(body[4:8])
	if h == 0 {
		t.Fatal("notification handle = 0, want non-zero")
	}

	for i := 0; i < 2; i++ {
		hdr, payload := parsePushedFrame(t, fr.nextFrame(t))
		if hdr.CommandID != ads.CmdNotification {
			t.Errorf("CommandID = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdNotification)
		}
		if got := binary.LittleEndian.Uint32(payload[0:4]); got != h {
			t.Errorf("notification handle = %d, want %d", got, h)
		}
		if !bytes.Equal(payload[16:18], []byte{0, 0}) {
			t.Errorf("sample = % X, want 00 00 (unchanged)", payload[16:18])
		}
	}

	// Deleting the notification stops the cycle: within the next 350ms
	// (more than three cycles) nothing may be pushed anymore.
	var del [4]byte
	binary.LittleEndian.PutUint32(del[:], h)
	_, delBody := handle(t, srv, buildReq(ads.CmdDeleteNotification, 9, del[:]))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(delBody[0:4])); code != ads.NoError {
		t.Fatalf("delete result = 0x%04X, want NoError", uint32(code))
	}
	fr.expectNoFrame(t, 350*time.Millisecond)
}

func TestNotificationPushFailureDeletesNotification(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	_, body := handle(t, srv, notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])

	// Kill the router connection with a reset and let it land, so the next
	// push fails for good.
	fr.closeConn()
	time.Sleep(100 * time.Millisecond)

	// The write itself still succeeds; the failed push removes the
	// notification so it cannot leak.
	handle(t, srv, buildReq(ads.CmdWrite, 2, writePayload(1, 7, []byte{1, 0})))

	// The handle is gone: deleting it reports InvalidParameter.
	var del [4]byte
	binary.LittleEndian.PutUint32(del[:], h)
	_, delBody := handle(t, srv, buildReq(ads.CmdDeleteNotification, 3, del[:]))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(delBody[0:4])); code != ads.InvalidParameter {
		t.Errorf("delete result = 0x%04X, want InvalidParameter", uint32(code))
	}
}

func TestServerStopTeardownNotifications(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	// One cycle and one on-change notification, both with live state to
	// tear down. The 100ms cycle keeps the tick far away from the Stop
	// below, so no push can be in flight when the teardown runs.
	handle(t, srv, notifReq(1, 1, 2, ads.AdsTransServerCycle, 0, 100))
	handle(t, srv, notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0))

	// Wait for one cycle sample so the ticker is definitely running, then
	// drop anything else already queued.
	parsePushedFrame(t, fr.nextFrame(t))
drain:
	for {
		select {
		case <-fr.frames:
		default:
			break drain
		}
	}

	// Stop tears everything down: no further pushes, even after several
	// cycle times have passed. (The test cleanup calls Stop again; it is
	// idempotent.)
	srv.Stop()
	fr.expectNoFrame(t, 350*time.Millisecond)
}

// startInternalChangeServer starts a server that keeps its own uint16 at
// (1,7). The test mutates it through the returned setter (OnRead reads it
// under the same lock), simulating a server-internal data change — the
// scenario NotifyChange exists for.
func startInternalChangeServer(t *testing.T, fr *fakeRouter) (*server.Server, func(uint16)) {
	t.Helper()
	logger.GetLogger(t.TempDir(), 7)

	var (
		mu sync.Mutex
		v  uint16
	)
	srv := server.NewServer(25000, "InternalChangeTest")
	srv.SetRouterAddress(fr.addr())
	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(buf) >= 2 {
			mu.Lock()
			binary.LittleEndian.PutUint16(buf, v)
			mu.Unlock()
			return ads.NoError
		}
		return ads.SymbolNotFound
	}

	if err := srv.Start(); err != nil {
		t.Fatalf("server start: %v", err)
	}
	t.Cleanup(srv.Stop)

	setV := func(n uint16) {
		mu.Lock()
		v = n
		mu.Unlock()
	}
	return srv, setV
}

func TestNotifyChange(t *testing.T) {
	fr := newFakeRouter(t)
	srv, setV := startInternalChangeServer(t, fr)

	_, body := handle(t, srv, notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])
	if h == 0 {
		t.Fatal("notification handle = 0, want non-zero")
	}

	// Registering snapshots the baseline; nothing is pushed yet.
	fr.expectNoFrame(t, 100*time.Millisecond)

	// An internal change plus NotifyChange pushes the new sample.
	setV(0x0102)
	srv.NotifyChange(1, 7)
	hdr, payload := parsePushedFrame(t, fr.nextFrame(t))
	if hdr.CommandID != ads.CmdNotification {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdNotification)
	}
	if got := binary.LittleEndian.Uint32(payload[0:4]); got != h {
		t.Errorf("notification handle = %d, want %d", got, h)
	}
	if !bytes.Equal(payload[16:18], []byte{0x02, 0x01}) {
		t.Errorf("sample = % X, want 02 01", payload[16:18])
	}

	// NotifyChange without an actual change must not push (on-change
	// semantics, like the write path).
	srv.NotifyChange(1, 7)
	fr.expectNoFrame(t, 200*time.Millisecond)

	// An address without a notification must not push.
	setV(0x0304)
	srv.NotifyChange(1, 8)
	fr.expectNoFrame(t, 200*time.Millisecond)

	// The changed value is pushed once the monitored address is notified.
	srv.NotifyChange(1, 7)
	_, payload = parsePushedFrame(t, fr.nextFrame(t))
	if !bytes.Equal(payload[16:18], []byte{0x04, 0x03}) {
		t.Errorf("sample = % X, want 04 03", payload[16:18])
	}
}
