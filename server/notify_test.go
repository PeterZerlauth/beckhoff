package server_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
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

// sendNote writes a router note frame (AmsTcpCmdRouterNote) to the server's
// router connection, the way the Go router announces a peer disconnect
// (ams.RouterNotePeerClosed). The server's note handler picks it up on its
// reader goroutine.
func (fr *fakeRouter) sendNote(t *testing.T, payload []byte) {
	t.Helper()
	fr.mu.Lock()
	conn := fr.conn
	fr.mu.Unlock()
	if conn == nil {
		t.Fatal("fake router has no server connection")
	}
	frame := make([]byte, ams.TcpHeaderSize+len(payload))
	binary.LittleEndian.PutUint16(frame[0:2], ams.AmsTcpCmdRouterNote)
	binary.LittleEndian.PutUint32(frame[2:6], uint32(len(payload)))
	copy(frame[ams.TcpHeaderSize:], payload)
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("write router note: %v", err)
	}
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
		return ads.DeviceSymbolNotFound
	}
	srv.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1 && (indexOffset == 1 || indexOffset == 5 || indexOffset == 7) && len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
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

	// The push must be an official AdsNotificationStream (stamp format).
	samples, err := ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v (payload % X)", err, payload)
	}
	if len(samples) != 1 {
		t.Fatalf("stream carries %d samples, want 1", len(samples))
	}
	if samples[0].Handle != h {
		t.Errorf("notification handle = %d, want %d", samples[0].Handle, h)
	}
	if !bytes.Equal(samples[0].Data, []byte{0x39, 0x00}) {
		t.Errorf("sample = % X, want 39 00", samples[0].Data)
	}
	// The timestamp must be a plausible FILETIME (within a minute of now).
	const windowsToUnix = 116444736000000000
	lo := uint64(time.Now().Add(-time.Minute).Unix())*10_000_000 + windowsToUnix
	hi := uint64(time.Now().Add(time.Minute).Unix())*10_000_000 + windowsToUnix
	if samples[0].Timestamp < lo || samples[0].Timestamp > hi {
		t.Errorf("FILETIME %d outside plausible range [%d, %d]", samples[0].Timestamp, lo, hi)
	}

	// Writing the same value again must not push (on-change semantics).
	handle(t, srv, buildReq(ads.CmdWrite, 3, writePayload(1, 7, []byte{0x39, 0x00})))
	fr.expectNoFrame(t, 200*time.Millisecond)

	// A different value pushes again.
	handle(t, srv, buildReq(ads.CmdWrite, 4, writePayload(1, 7, []byte{0x3A, 0x00})))
	_, payload = parsePushedFrame(t, fr.nextFrame(t))
	samples, err = ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v", err)
	}
	if len(samples) != 1 || !bytes.Equal(samples[0].Data, []byte{0x3A, 0x00}) {
		t.Errorf("sample = %+v, want 3A 00", samples)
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
		samples, err := ads.ParseNotificationStream(payload)
		if err != nil {
			t.Fatalf("push %d is not an official notification stream: %v", i, err)
		}
		if len(samples) != 1 || samples[0].Handle != h || !bytes.Equal(samples[0].Data, []byte{0, 0}) {
			t.Errorf("push %d = %+v, want one unchanged sample for handle %d", i, samples, h)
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

	// The handle is gone: deleting it reports the official
	// DeviceNotifyHandleInvalid.
	var del [4]byte
	binary.LittleEndian.PutUint32(del[:], h)
	_, delBody := handle(t, srv, buildReq(ads.CmdDeleteNotification, 3, del[:]))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(delBody[0:4])); code != ads.DeviceNotifyHandleInvalid {
		t.Errorf("delete result = 0x%04X, want DeviceNotifyHandleInvalid", uint32(code))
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
		return ads.DeviceSymbolNotFound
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
	samples, err := ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v", err)
	}
	if len(samples) != 1 || samples[0].Handle != h {
		t.Fatalf("stream = %+v, want one sample for handle %d", samples, h)
	}
	if !bytes.Equal(samples[0].Data, []byte{0x02, 0x01}) {
		t.Errorf("sample = % X, want 02 01", samples[0].Data)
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
	samples, err = ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v", err)
	}
	if len(samples) != 1 || !bytes.Equal(samples[0].Data, []byte{0x04, 0x03}) {
		t.Errorf("sample = %+v, want 04 03", samples)
	}
}

// startNotifSymbolicServer starts a SymbolicServer against the fake router
// and exposes a writable uint16 symbol MAIN.nValue at (1,7).
func startNotifSymbolicServer(t *testing.T, fr *fakeRouter) *server.SymbolicServer {
	t.Helper()
	logger.GetLogger(t.TempDir(), 7)

	var v uint16 // only touched from callbacks, which the server serialises
	ss := server.NewSymbolicServer(25000, "NotifSymTest")
	ss.SetRouterAddress(fr.addr())
	ss.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, v)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nValue", IndexGroup: 1, IndexOffset: 7,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	if err := ss.Start(); err != nil {
		t.Fatalf("server start: %v", err)
	}
	t.Cleanup(ss.Stop)
	return ss
}

// symbolHandle resolves a symbol name to a variable handle (HNDBYNAME).
func symbolHandle(t *testing.T, ss *server.SymbolicServer, name string) uint32 {
	t.Helper()
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(ads.IgrpSymHandleByName, 0, 4, symReq(name))))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("HNDBYNAME(%s) result = 0x%04X, want NoError", name, uint32(code))
	}
	h := binary.LittleEndian.Uint32(body[8:12])
	if h == 0 {
		t.Fatalf("HNDBYNAME(%s) handle = 0", name)
	}
	return h
}

// TestNotificationBySymbolHandle verifies the official symbol-path
// subscription flow: the client resolves the symbol to a variable handle and
// registers the notification on ADSIGRP_SYM_VALBYHND (IG 0xF005) with the
// handle as indexOffset — the server translates it to the symbol's raw
// address, pushes samples when the variable changes, and tears the
// notification down when the handle is released.
func TestNotificationBySymbolHandle(t *testing.T) {
	fr := newFakeRouter(t)
	ss := startNotifSymbolicServer(t, fr)

	symHandle := symbolHandle(t, ss, "MAIN.nValue")

	// Register an on-change notification on the symbol handle.
	_, body := handleSym(t, ss, notifReq(ads.IgrpSymValueByHandle, symHandle, 2,
		ads.AdsTransServerOnCha, 0, 0))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("notification result = 0x%04X, want NoError", uint32(code))
	}
	notifHandle := binary.LittleEndian.Uint32(body[4:8])
	if notifHandle == 0 {
		t.Fatal("notification handle = 0")
	}

	// Registering snapshots the baseline; nothing is pushed yet.
	fr.expectNoFrame(t, 100*time.Millisecond)

	// A write through the symbol handle pushes the new sample.
	handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(ads.IgrpSymValueByHandle, symHandle, []byte{0x39, 0x00})))
	hdr, payload := parsePushedFrame(t, fr.nextFrame(t))
	if hdr.CommandID != ads.CmdNotification {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdNotification)
	}
	samples, err := ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v", err)
	}
	if len(samples) != 1 || samples[0].Handle != notifHandle {
		t.Fatalf("stream = %+v, want one sample for handle %d", samples, notifHandle)
	}
	if !bytes.Equal(samples[0].Data, []byte{0x39, 0x00}) {
		t.Errorf("sample = % X, want 39 00", samples[0].Data)
	}

	// Writing the same value again must not push (on-change semantics).
	handleSym(t, ss, buildReq(ads.CmdWrite, 3,
		wPayload(ads.IgrpSymValueByHandle, symHandle, []byte{0x39, 0x00})))
	fr.expectNoFrame(t, 200*time.Millisecond)

	// Releasing the symbol handle tears the notification down: the
	// notification handle no longer resolves, and a raw write pushes nothing.
	handleSym(t, ss, buildReq(ads.CmdWrite, 4,
		wPayload(ads.IgrpSymReleaseHandle, 0, le32(symHandle))))
	_, delBody := handle(t, ss.Server, buildReq(ads.CmdDeleteNotification, 5, le32(notifHandle)))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(delBody[0:4])); code != ads.DeviceNotifyHandleInvalid {
		t.Errorf("delete after release = 0x%04X, want DeviceNotifyHandleInvalid", uint32(code))
	}
	handle(t, ss.Server, buildReq(ads.CmdWrite, 6, writePayload(1, 7, []byte{0x3A, 0x00})))
	fr.expectNoFrame(t, 200*time.Millisecond)
}

// TestNotificationBySymbolHandleUnknownHandle verifies that subscribing on an
// unknown symbol handle is rejected with DeviceSymbolNotFound — the official client
// recovers by re-resolving the symbol.
func TestNotificationBySymbolHandleUnknownHandle(t *testing.T) {
	fr := newFakeRouter(t)
	ss := startNotifSymbolicServer(t, fr)

	_, body := handleSym(t, ss, notifReq(ads.IgrpSymValueByHandle, 999999, 2,
		ads.AdsTransServerOnCha, 0, 0))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceSymbolNotFound {
		t.Errorf("result = 0x%04X, want DeviceSymbolNotFound", uint32(code))
	}
}

// TestNotificationBySymbolHandleRemovedSymbol verifies that removing the
// symbol releases its handle and tears down the notification registered on
// it.
func TestNotificationBySymbolHandleRemovedSymbol(t *testing.T) {
	fr := newFakeRouter(t)
	ss := startNotifSymbolicServer(t, fr)

	symHandle := symbolHandle(t, ss, "MAIN.nValue")
	_, body := handleSym(t, ss, notifReq(ads.IgrpSymValueByHandle, symHandle, 2,
		ads.AdsTransServerOnCha, 0, 0))
	notifHandle := binary.LittleEndian.Uint32(body[4:8])

	if !ss.RemoveSymbol("MAIN.nValue") {
		t.Fatal("RemoveSymbol = false, want true")
	}

	_, delBody := handle(t, ss.Server, buildReq(ads.CmdDeleteNotification, 3, le32(notifHandle)))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(delBody[0:4])); code != ads.DeviceNotifyHandleInvalid {
		t.Errorf("delete after remove = 0x%04X, want DeviceNotifyHandleInvalid", uint32(code))
	}
}

// symNotifCallbacks bundles the data callbacks for the symbol-notification
// callback-selection tests; nil fields are left unset on the server. The
// callbacks close over the test's backing variable, which writes drive.
type symNotifCallbacks struct {
	onReadSymbol  func(sym server.Symbol, buf []byte) ads.ErrorCode
	onWriteSymbol func(sym server.Symbol, data []byte) ads.ErrorCode
	onRead        func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode
	onWrite       func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode
}

// startSymbolNotifServerWith starts a SymbolicServer against the fake router
// exposing MAIN.nValue at (1,7), wiring the given callbacks as-is (nil
// fields stay unset).
func startSymbolNotifServerWith(t *testing.T, fr *fakeRouter, cb symNotifCallbacks) *server.SymbolicServer {
	t.Helper()
	logger.GetLogger(t.TempDir(), 7)

	ss := server.NewSymbolicServer(25000, "NotifSymTest")
	ss.SetRouterAddress(fr.addr())
	ss.OnReadSymbol = cb.onReadSymbol
	ss.OnWriteSymbol = cb.onWriteSymbol
	ss.OnRead = cb.onRead
	ss.OnWrite = cb.onWrite
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nValue", IndexGroup: 1, IndexOffset: 7,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	if err := ss.Start(); err != nil {
		t.Fatalf("server start: %v", err)
	}
	t.Cleanup(ss.Stop)
	return ss
}

// TestNotificationBySymbolHandleSymbolCallbacksOnly covers the symbol
// callbacks only configuration: a server that provides OnReadSymbol /
// OnWriteSymbol but no raw OnRead / OnWrite still pushes samples for
// notifications registered on a symbol handle — the flow official clients
// use to subscribe by symbol path. It also proves the registration baseline
// is read through the symbol callback: writing the baseline value back does
// not push (a failed baseline would push on the first write instead).
func TestNotificationBySymbolHandleSymbolCallbacksOnly(t *testing.T) {
	fr := newFakeRouter(t)

	var v uint16 // only touched from callbacks, which the server serialises
	ss := startSymbolNotifServerWith(t, fr, symNotifCallbacks{
		onReadSymbol: func(sym server.Symbol, buf []byte) ads.ErrorCode {
			if sym.IndexGroup == 1 && sym.IndexOffset == 7 && len(buf) >= 2 {
				binary.LittleEndian.PutUint16(buf, v)
				return ads.NoError
			}
			return ads.DeviceSymbolNotFound
		},
		onWriteSymbol: func(sym server.Symbol, data []byte) ads.ErrorCode {
			if sym.IndexGroup == 1 && sym.IndexOffset == 7 && len(data) >= 2 {
				v = binary.LittleEndian.Uint16(data)
				return ads.NoError
			}
			return ads.DeviceSymbolNotFound
		},
		// No raw OnRead/OnWrite: the symbol callbacks are all there is.
	})

	symHandle := symbolHandle(t, ss, "MAIN.nValue")
	_, body := handleSym(t, ss, notifReq(ads.IgrpSymValueByHandle, symHandle, 2,
		ads.AdsTransServerOnCha, 0, 0))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("notification result = 0x%04X, want NoError", uint32(code))
	}
	notifHandle := binary.LittleEndian.Uint32(body[4:8])
	if notifHandle == 0 {
		t.Fatal("notification handle = 0")
	}

	// Registering snapshots the baseline (0, read through OnReadSymbol);
	// nothing is pushed yet.
	fr.expectNoFrame(t, 100*time.Millisecond)

	// Writing the baseline value back must not push: this only holds if
	// the baseline was read through the symbol callback (a failed baseline
	// would push on this first write instead).
	handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(ads.IgrpSymValueByHandle, symHandle, []byte{0x00, 0x00})))
	fr.expectNoFrame(t, 200*time.Millisecond)

	// A changed value pushes, read back through OnReadSymbol.
	handleSym(t, ss, buildReq(ads.CmdWrite, 3,
		wPayload(ads.IgrpSymValueByHandle, symHandle, []byte{0x42, 0x00})))
	_, payload := parsePushedFrame(t, fr.nextFrame(t))
	samples, err := ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v", err)
	}
	if len(samples) != 1 || samples[0].Handle != notifHandle {
		t.Fatalf("stream = %+v, want one sample for handle %d", samples, notifHandle)
	}
	if !bytes.Equal(samples[0].Data, []byte{0x42, 0x00}) {
		t.Errorf("sample = % X, want 42 00", samples[0].Data)
	}

	// On-change semantics hold for the symbol-callback path too.
	handleSym(t, ss, buildReq(ads.CmdWrite, 4,
		wPayload(ads.IgrpSymValueByHandle, symHandle, []byte{0x42, 0x00})))
	fr.expectNoFrame(t, 200*time.Millisecond)
}

// TestNotificationBySymbolHandleCallbackPreference verifies the selection
// between symbol and raw callbacks when both are set: a notification
// registered on a symbol handle reads through OnReadSymbol, a raw
// registration reads through OnRead — each at its own address, so the two
// pushes are told apart by notification handle and value.
func TestNotificationBySymbolHandleCallbackPreference(t *testing.T) {
	fr := newFakeRouter(t)

	var v uint16 // only touched from callbacks, which the server serialises
	readSym := func(sym server.Symbol, buf []byte) ads.ErrorCode {
		if sym.IndexGroup == 1 && sym.IndexOffset == 7 && len(buf) >= 2 {
			// A value distinct from the raw read, so the source is
			// unambiguous: v + 1000.
			binary.LittleEndian.PutUint16(buf, v+1000)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	writeSym := func(sym server.Symbol, data []byte) ads.ErrorCode {
		if sym.IndexGroup == 1 && sym.IndexOffset == 7 && len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	readRaw := func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && (indexOffset == 5 || indexOffset == 7) && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, v)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	writeRaw := func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1 && (indexOffset == 5 || indexOffset == 7) && len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss := startSymbolNotifServerWith(t, fr, symNotifCallbacks{
		onReadSymbol: readSym, onWriteSymbol: writeSym,
		onRead: readRaw, onWrite: writeRaw,
	})

	// Symbol-handle registration on MAIN.nValue at (1,7).
	symHandle := symbolHandle(t, ss, "MAIN.nValue")
	_, body := handleSym(t, ss, notifReq(ads.IgrpSymValueByHandle, symHandle, 2,
		ads.AdsTransServerOnCha, 0, 0))
	symNotifHandle := binary.LittleEndian.Uint32(body[4:8])

	// Raw registration on a different address, (1,5).
	_, body = handle(t, ss.Server, notifReq(1, 5, 2, ads.AdsTransServerOnCha, 0, 0))
	rawNotifHandle := binary.LittleEndian.Uint32(body[4:8])
	if symNotifHandle == 0 || rawNotifHandle == 0 {
		t.Fatalf("notification handles = %d/%d, want both non-zero", symNotifHandle, rawNotifHandle)
	}

	// A write through the symbol handle pushes the symbol-callback value
	// (v+1000), not the raw one.
	handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(ads.IgrpSymValueByHandle, symHandle, []byte{0x05, 0x00})))
	_, payload := parsePushedFrame(t, fr.nextFrame(t))
	samples, err := ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v", err)
	}
	if len(samples) != 1 || samples[0].Handle != symNotifHandle {
		t.Fatalf("stream = %+v, want one sample for handle %d", samples, symNotifHandle)
	}
	want := binary.LittleEndian.AppendUint16(nil, 1005) // v=5 via OnReadSymbol
	if !bytes.Equal(samples[0].Data, want) {
		t.Errorf("sample = % X, want % X (OnReadSymbol value)", samples[0].Data, want)
	}

	// A raw write to the other address pushes the raw-callback value.
	handle(t, ss.Server, buildReq(ads.CmdWrite, 3, writePayload(1, 5, []byte{0x06, 0x00})))
	_, payload = parsePushedFrame(t, fr.nextFrame(t))
	samples, err = ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v", err)
	}
	if len(samples) != 1 || samples[0].Handle != rawNotifHandle {
		t.Fatalf("stream = %+v, want one sample for handle %d", samples, rawNotifHandle)
	}
	if !bytes.Equal(samples[0].Data, []byte{0x06, 0x00}) {
		t.Errorf("sample = % X, want 06 00 (OnRead value)", samples[0].Data)
	}
}

// TestSymbolVersionWatch verifies the ADSIGRP_SYM_VERSION (0xF008) watch:
// official clients register an on-change notification on the group at connect
// (length 1 — the C# RegisterSymbolVersionChanged counterpart) and expect a
// push carrying the version byte whenever the symbol table changes.
func TestSymbolVersionWatch(t *testing.T) {
	fr := newFakeRouter(t)
	ss := startNotifSymbolicServer(t, fr) // adds MAIN.nValue → version 1

	// Register the official-style watch: on-change on (0xF008, 0), length 1.
	_, body := handleSym(t, ss, notifReq(ads.IgrpSymVersion, 0, 1,
		ads.AdsTransServerOnCha, 0, 0))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("notification result = 0x%04X, want NoError", uint32(code))
	}
	notifHandle := binary.LittleEndian.Uint32(body[4:8])
	if notifHandle == 0 {
		t.Fatal("notification handle = 0")
	}

	// The baseline is the current version (1); nothing is pushed yet.
	fr.expectNoFrame(t, 100*time.Millisecond)

	// Adding a symbol bumps the version and pushes the new value.
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nNew", IndexGroup: 1, IndexOffset: 8,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})
	if _, payload := parsePushedFrame(t, fr.nextFrame(t)); true {
		samples, err := ads.ParseNotificationStream(payload)
		if err != nil {
			t.Fatalf("push is not an official notification stream: %v", err)
		}
		if len(samples) != 1 || samples[0].Handle != notifHandle {
			t.Fatalf("stream = %+v, want one sample for handle %d", samples, notifHandle)
		}
		if !bytes.Equal(samples[0].Data, []byte{2}) {
			t.Errorf("sample = % X, want 02 (version after add)", samples[0].Data)
		}
	}

	// Removing a symbol bumps the version again.
	if !ss.RemoveSymbol("MAIN.nValue") {
		t.Fatal("RemoveSymbol = false, want true")
	}
	if _, payload := parsePushedFrame(t, fr.nextFrame(t)); true {
		samples, err := ads.ParseNotificationStream(payload)
		if err != nil {
			t.Fatalf("push is not an official notification stream: %v", err)
		}
		if len(samples) != 1 || !bytes.Equal(samples[0].Data, []byte{3}) {
			t.Fatalf("sample = %+v, want one sample with data 03 (version after remove)", samples)
		}
	}

	// Clearing the table bumps the version once more.
	ss.ClearSymbols()
	if _, payload := parsePushedFrame(t, fr.nextFrame(t)); true {
		samples, err := ads.ParseNotificationStream(payload)
		if err != nil {
			t.Fatalf("push is not an official notification stream: %v", err)
		}
		if len(samples) != 1 || !bytes.Equal(samples[0].Data, []byte{4}) {
			t.Fatalf("sample = %+v, want one sample with data 04 (version after clear)", samples)
		}
	}

	// A second watcher registered now baselines at the current version: no
	// immediate push.
	_, body = handleSym(t, ss, notifReq(ads.IgrpSymVersion, 0, 1,
		ads.AdsTransServerOnCha, 0, 0))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("second notification result = 0x%04X, want NoError", uint32(code))
	}
	fr.expectNoFrame(t, 100*time.Millisecond)

	// Direct reads of the group serve the same version byte. The read
	// response carries [Result][Length][Data], so the version byte is at
	// body[8].
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(ads.IgrpSymVersion, 0, 1)))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("read result = 0x%04X, want NoError", uint32(code))
	}
	if got := body[8]; got != 4 {
		t.Errorf("read version = %d, want 4", got)
	}

	// Read/Write serves the version byte too, but the group is read-only:
	// write data is rejected.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3,
		rwPayload(ads.IgrpSymVersion, 0, 1, nil)))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("read/write result = 0x%04X, want NoError", uint32(code))
	}
	if got := body[8]; got != 4 {
		t.Errorf("read/write version = %d, want 4", got)
	}
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 4,
		rwPayload(ads.IgrpSymVersion, 0, 1, []byte{0xFF})))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
		t.Errorf("write to version group = 0x%04X, want DeviceInvalidSize", uint32(code))
	}
}

// TestNotificationReadErrorSkipsPush covers the read-error path of both push
// modes: when the monitored data cannot be read (OnRead fails), the push is
// skipped instead of sending garbage — and resumes once reads work again.
func TestNotificationReadErrorSkipsPush(t *testing.T) {
	// A server whose sample reads can be switched off while it runs; the
	// flag is atomic because the cycle-push goroutine reads it concurrently.
	var fail atomic.Bool
	var mu sync.Mutex
	var v uint16

	fr := newFakeRouter(t)
	logger.GetLogger(t.TempDir(), 7)
	srv := server.NewServer(25000, "NotifTest")
	srv.SetRouterAddress(fr.addr())
	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if fail.Load() {
			return ads.DeviceNotReady
		}
		mu.Lock()
		defer mu.Unlock()
		if len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, v)
			return ads.NoError
		}
		return ads.DeviceInvalidSize
	}
	srv.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		mu.Lock()
		defer mu.Unlock()
		if len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceInvalidSize
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("server start: %v", err)
	}
	t.Cleanup(srv.Stop)

	fail.Store(true)

	t.Run("OnChaSkipsWhileReadsFail", func(t *testing.T) {
		// The baseline snapshot fails, so no baseline is recorded.
		_, body := handle(t, srv, notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0))
		h := binary.LittleEndian.Uint32(body[4:8])
		if h == 0 {
			t.Fatal("notification handle = 0, want non-zero")
		}

		// The write succeeds, but the on-change push cannot read the new
		// sample: nothing is pushed.
		handle(t, srv, buildReq(ads.CmdWrite, 2, writePayload(1, 7, []byte{0x01, 0x00})))
		fr.expectNoFrame(t, 200*time.Millisecond)

		// Reads recover: the next change pushes the current value.
		fail.Store(false)
		handle(t, srv, buildReq(ads.CmdWrite, 3, writePayload(1, 7, []byte{0x02, 0x00})))
		_, payload := parsePushedFrame(t, fr.nextFrame(t))
		samples, err := ads.ParseNotificationStream(payload)
		if err != nil {
			t.Fatalf("push is not an official notification stream: %v", err)
		}
		if len(samples) != 1 || samples[0].Handle != h || !bytes.Equal(samples[0].Data, []byte{0x02, 0x00}) {
			t.Errorf("sample = %+v, want handle %d with data 02 00", samples, h)
		}
	})

	t.Run("CycleSkipsWhileReadsFail", func(t *testing.T) {
		fail.Store(true)

		// 100ms cycle: while reads fail, no sample may be pushed.
		_, body := handle(t, srv, notifReq(1, 1, 2, ads.AdsTransServerCycle, 0, 100))
		h := binary.LittleEndian.Uint32(body[4:8])
		if h == 0 {
			t.Fatal("notification handle = 0, want non-zero")
		}
		fr.expectNoFrame(t, 350*time.Millisecond) // more than three cycles

		// Reads recover: the running cycle pushes again.
		fail.Store(false)
		hdr, payload := parsePushedFrame(t, fr.nextFrame(t))
		if hdr.CommandID != ads.CmdNotification {
			t.Errorf("CommandID = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdNotification)
		}
		samples, err := ads.ParseNotificationStream(payload)
		if err != nil {
			t.Fatalf("push is not an official notification stream: %v", err)
		}
		if len(samples) != 1 || samples[0].Handle != h {
			t.Errorf("sample = %+v, want one sample for handle %d", samples, h)
		}
	})
}

// TestOnClientDisconnectNote covers the Go router's disconnect announcement
// (ams.RouterNotePeerClosed): the server's note handler fires the
// OnClientDisconnect hook with the peer's AMS identity and reaps the device
// notifications registered by that endpoint — without them they would push
// samples to a dead address forever. The reap runs before the hook, so when
// the hook fires the orphaned registrations are already gone.
func TestOnClientDisconnectNote(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	type hookArg struct {
		netId ams.NetId
		port  uint16
	}
	hookCh := make(chan hookArg, 1)
	srv.OnClientDisconnect = func(netId ams.NetId, port uint16) {
		hookCh <- hookArg{netId, port}
	}

	// A notification registered by the fake client: its source address
	// (clientNetId:clientPort, see buildReq) is the registration's target.
	_, body := handle(t, srv, notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])
	if h == 0 {
		t.Fatal("notification handle = 0, want non-zero")
	}

	// Sanity while the client is "connected": a write pushes.
	handle(t, srv, buildReq(ads.CmdWrite, 2, writePayload(1, 7, []byte{0x39, 0x00})))
	parsePushedFrame(t, fr.nextFrame(t))

	// The router announces the client's disconnect.
	fr.sendNote(t, ams.BuildRouterNotePeerClosed(clientNetId, clientPort))

	select {
	case got := <-hookCh:
		if got.netId != clientNetId || got.port != clientPort {
			t.Errorf("hook identity = %v:%d, want %v:%d (the disconnecting peer)",
				got.netId, got.port, clientNetId, clientPort)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnClientDisconnect did not fire")
	}

	// The notification is reaped: a further write pushes nothing...
	handle(t, srv, buildReq(ads.CmdWrite, 3, writePayload(1, 7, []byte{0x3A, 0x00})))
	fr.expectNoFrame(t, 200*time.Millisecond)

	// ...and the handle is gone: deleting it reports it invalid.
	var del [4]byte
	binary.LittleEndian.PutUint32(del[:], h)
	_, delBody := handle(t, srv, buildReq(ads.CmdDeleteNotification, 4, del[:]))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(delBody[0:4])); code != ads.DeviceNotifyHandleInvalid {
		t.Errorf("delete result = 0x%04X, want DeviceNotifyHandleInvalid", uint32(code))
	}
}

// TestOnClientDisconnectNoteOtherPeer checks the selectivity of the reap:
// a note naming a different endpoint fires the hook but leaves the
// notifications of other clients untouched.
func TestOnClientDisconnectNoteOtherPeer(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	hookCh := make(chan struct{}, 1)
	srv.OnClientDisconnect = func(netId ams.NetId, port uint16) { hookCh <- struct{}{} }

	_, body := handle(t, srv, notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])

	// A note for a stranger: the hook fires, the notification survives.
	fr.sendNote(t, ams.BuildRouterNotePeerClosed(ams.NetId{192, 168, 1, 99, 1, 1}, 41000))

	select {
	case <-hookCh:
	case <-time.After(2 * time.Second):
		t.Fatal("OnClientDisconnect did not fire")
	}

	// The write still pushes: the notification was not reaped.
	handle(t, srv, buildReq(ads.CmdWrite, 2, writePayload(1, 7, []byte{0x39, 0x00})))
	hdr, _ := parsePushedFrame(t, fr.nextFrame(t))
	if hdr.CommandID != ads.CmdNotification {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdNotification)
	}

	// The handle is still deletable.
	var del [4]byte
	binary.LittleEndian.PutUint32(del[:], h)
	_, delBody := handle(t, srv, buildReq(ads.CmdDeleteNotification, 3, del[:]))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(delBody[0:4])); code != ads.NoError {
		t.Errorf("delete result = 0x%04X, want NoError", uint32(code))
	}
}

// TestOnClientDisconnectUnknownNote checks that a router note of an unknown
// type is dropped: no hook, no reaping, and the server keeps serving.
func TestOnClientDisconnectUnknownNote(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	hookCh := make(chan struct{}, 1)
	srv.OnClientDisconnect = func(netId ams.NetId, port uint16) { hookCh <- struct{}{} }

	_, body := handle(t, srv, notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])

	// An unknown note type (99) with a plausible-looking body.
	unknown := make([]byte, ams.RouterNotePeerClosedSize)
	binary.LittleEndian.PutUint16(unknown[0:2], 99)
	fr.sendNote(t, unknown)

	select {
	case <-hookCh:
		t.Error("OnClientDisconnect fired for an unknown note type")
	case <-time.After(200 * time.Millisecond):
	}

	// The notification is untouched: the write still pushes.
	handle(t, srv, buildReq(ads.CmdWrite, 2, writePayload(1, 7, []byte{0x39, 0x00})))
	parsePushedFrame(t, fr.nextFrame(t))

	// The handle is still deletable.
	var del [4]byte
	binary.LittleEndian.PutUint32(del[:], h)
	_, delBody := handle(t, srv, buildReq(ads.CmdDeleteNotification, 3, del[:]))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(delBody[0:4])); code != ads.NoError {
		t.Errorf("delete result = 0x%04X, want NoError", uint32(code))
	}
}
