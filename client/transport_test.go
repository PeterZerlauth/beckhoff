package client

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
)

// newPipeClient returns a Client wired to a net.Pipe: c.conn is the client
// end and peer is the "router" end the test controls. The client looks
// connected (as after a successful Connect) but no router is involved.
func newPipeClient(t *testing.T) (*Client, net.Conn) {
	t.Helper()
	clientConn, peer := net.Pipe()
	t.Cleanup(func() {
		peer.Close()
		clientConn.Close()
	})

	c := NewClient()
	c.timeout = 2 * time.Second
	c.conn = clientConn
	c.addr = ams.Address{NetId: ams.NetId{10, 0, 0, 9, 1, 1}, Port: 851}
	return c, peer
}

// startReader wires the connection reader that routes responses to in-flight
// requests. Tests that call do() directly need it, as Connect does in
// production; register tests must NOT start it, because register() reads its
// handshake response synchronously on the same connection.
func startReader(c *Client) {
	go c.readLoop(c.conn)
}

// readRequestFrame drains one full request frame ([6-byte TCP header][body])
// from the peer end.
func readRequestFrame(t *testing.T, peer net.Conn) []byte {
	t.Helper()
	_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	var tcp [ams.TcpHeaderSize]byte
	if _, err := io.ReadFull(peer, tcp[:]); err != nil {
		t.Fatalf("read request header: %v", err)
	}
	length := binary.LittleEndian.Uint32(tcp[2:6])
	if length > ams.MaxPacketSize {
		t.Fatalf("request length %d too large", length)
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(peer, buf); err != nil {
		t.Fatalf("read request body: %v", err)
	}
	return buf
}

// writeResponse writes one response frame ([6-byte TCP header][AMS header][body]).
func writeResponse(t *testing.T, peer net.Conn, h *ams.Header, body []byte) {
	t.Helper()
	frame := make([]byte, 0, ams.TcpHeaderSize+ams.HeaderSize+len(body))
	frame = binary.LittleEndian.AppendUint16(frame, 0)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(ams.HeaderSize+len(body)))
	frame = append(frame, h.Encode()...)
	frame = append(frame, body...)
	if _, err := peer.Write(frame); err != nil {
		t.Fatalf("write response: %v", err)
	}
}

// respHeader builds a plausible response header echoing the client's request.
func respHeader(cmd uint16, invokeID uint32, amsErr uint32, dataLen int) *ams.Header {
	return &ams.Header{
		TargetNetId: ams.NetId{127, 0, 0, 1, 1, 1},
		SourceNetId: ams.NetId{10, 0, 0, 9, 1, 1},
		SourcePort:  851,
		CommandID:   cmd,
		StateFlags:  ams.AmsStateResponse,
		DataLength:  uint32(dataLen),
		ErrorCode:   amsErr,
		InvokeID:    invokeID,
	}
}

func le32(v uint32) []byte {
	return binary.LittleEndian.AppendUint32(nil, v)
}

func TestDoRequestResponse(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	buf := make([]byte, 4)
	errCh := make(chan error, 1)
	go func() { errCh <- c.Read(1000, 200, buf) }()

	// Verify the request frame byte-for-byte.
	body := readRequestFrame(t, peer)
	h, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if h.CommandID != ads.CmdRead {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdRead)
	}
	if h.StateFlags != ams.AmsStateRequest {
		t.Errorf("StateFlags = 0x%04X, want 0x%04X", h.StateFlags, ams.AmsStateRequest)
	}
	if h.TargetNetId != c.addr.NetId || h.TargetPort != c.addr.Port {
		t.Errorf("target = %v:%d, want %v:%d", h.TargetNetId, h.TargetPort, c.addr.NetId, c.addr.Port)
	}
	if h.SourceNetId != c.localNetId {
		t.Errorf("SourceNetId = %v, want %v", h.SourceNetId, c.localNetId)
	}
	if h.InvokeID != 1 {
		t.Errorf("InvokeID = %d, want 1", h.InvokeID)
	}
	if h.DataLength != 12 {
		t.Errorf("DataLength = %d, want 12", h.DataLength)
	}
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+12]); got != 1000 {
		t.Errorf("index group = %d, want 1000", got)
	}

	// Respond with 4 bytes of data.
	data := []byte{0xDE, 0xAD, 0xBE, 0xEF}
	respBody := le32(uint32(ads.NoError))
	respBody = append(respBody, le32(4)...)
	respBody = append(respBody, data...)
	writeResponse(t, peer, respHeader(ads.CmdRead, 1, 0, len(respBody)), respBody)

	if err := <-errCh; err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !bytes.Equal(buf, data) {
		t.Errorf("buf = % X, want % X", buf, data)
	}
}

func TestReadResponseErrors(t *testing.T) {
	tests := []struct {
		name    string
		respond func(t *testing.T, peer net.Conn)
		wantErr string
	}{
		{
			name: "Oversized",
			respond: func(t *testing.T, peer net.Conn) {
				var tcp [ams.TcpHeaderSize]byte
				binary.LittleEndian.PutUint16(tcp[0:2], 0)
				binary.LittleEndian.PutUint32(tcp[2:6], ams.MaxPacketSize+1)
				if _, err := peer.Write(tcp[:]); err != nil {
					t.Fatalf("write: %v", err)
				}
			},
			wantErr: "too large",
		},
		{
			name: "UnexpectedCommand",
			respond: func(t *testing.T, peer net.Conn) {
				writeResponse(t, peer, respHeader(ads.CmdWrite, 1, 0, 4), make([]byte, 4))
			},
			wantErr: "unexpected command",
		},
		{
			name: "InvokeMismatch",
			respond: func(t *testing.T, peer net.Conn) {
				writeResponse(t, peer, respHeader(ads.CmdRead, 99, 0, 4), make([]byte, 4))
			},
			wantErr: "invoke id mismatch",
		},
		{
			name: "AmsError",
			respond: func(t *testing.T, peer net.Conn) {
				writeResponse(t, peer, respHeader(ads.CmdRead, 1, 0x0506, 4), make([]byte, 4))
			},
			wantErr: "ams error",
		},
		{
			name: "Truncated",
			respond: func(t *testing.T, peer net.Conn) {
				var tcp [ams.TcpHeaderSize]byte
				binary.LittleEndian.PutUint16(tcp[0:2], 0)
				binary.LittleEndian.PutUint32(tcp[2:6], 100)
				if _, err := peer.Write(tcp[:]); err != nil {
					t.Fatalf("write: %v", err)
				}
				if _, err := peer.Write(make([]byte, 10)); err != nil {
					t.Fatalf("write: %v", err)
				}
				peer.Close()
			},
			wantErr: "read payload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, peer := newPipeClient(t)
			startReader(c)

			errCh := make(chan error, 1)
			go func() {
				_, err := c.do("read", ads.CmdRead, nil)
				errCh <- err
			}()

			// Drain the request, then deliver the malformed response.
			readRequestFrame(t, peer)
			tt.respond(t, peer)

			err := <-errCh
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestDoNotConnected(t *testing.T) {
	c := NewClient()
	if _, err := c.do("read", ads.CmdRead, nil); !errors.Is(err, ErrNotConnected) {
		t.Errorf("err = %v, want ErrNotConnected", err)
	}
}

func TestRegisterInvalidResponseCommand(t *testing.T) {
	c, peer := newPipeClient(t)

	errCh := make(chan error, 1)
	go func() { errCh <- c.register(c.conn) }()

	// Drain the PortConnect request, then answer with the wrong command.
	readRequestFrame(t, peer)
	var res [14]byte
	binary.LittleEndian.PutUint16(res[0:2], 0x9999)
	binary.LittleEndian.PutUint32(res[2:6], 8)
	if _, err := peer.Write(res[:]); err != nil {
		t.Fatalf("write: %v", err)
	}

	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "invalid register response") {
		t.Errorf("err = %v, want invalid register response", err)
	}
}

func TestRegisterConnectionLost(t *testing.T) {
	c, peer := newPipeClient(t)

	errCh := make(chan error, 1)
	go func() { errCh <- c.register(c.conn) }()

	// Drain the PortConnect request, then the router vanishes.
	readRequestFrame(t, peer)
	peer.Close()

	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "register response") {
		t.Errorf("err = %v, want register response error", err)
	}
}

func TestStatusFrom(t *testing.T) {
	if err := statusFrom("read", []byte{1, 2, 3}); err == nil ||
		!strings.Contains(err.Error(), "short response") {
		t.Errorf("short body: err = %v, want short response", err)
	}

	if err := statusFrom("read", make([]byte, 4)); err != nil {
		t.Errorf("NoError: err = %v, want nil", err)
	}

	body := le32(uint32(ads.DeviceSymbolNotFound))
	err := statusFrom("read", body)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != ads.DeviceSymbolNotFound || se.Op != "read" {
		t.Errorf("err = %v, want StatusError{read, DeviceSymbolNotFound}", err)
	}
}

func TestDataFrom(t *testing.T) {
	if _, err := dataFrom("read", make([]byte, 7), 8); err == nil ||
		!strings.Contains(err.Error(), "short response") {
		t.Errorf("short body: err = %v, want short response", err)
	}

	// Valid: length field 4 with 4 data bytes.
	body := le32(uint32(ads.NoError))
	body = append(body, le32(4)...)
	body = append(body, 1, 2, 3, 4)
	n, err := dataFrom("read", body, 4)
	if err != nil || n != 4 {
		t.Errorf("dataFrom = (%d, %v), want (4, nil)", n, err)
	}

	// Length field larger than the bytes actually present.
	body = le32(uint32(ads.NoError))
	body = append(body, le32(100)...)
	if _, err := dataFrom("read", body, 8); err == nil ||
		!strings.Contains(err.Error(), "invalid data length") {
		t.Errorf("err = %v, want invalid data length", err)
	}

	// Length valid for the response but larger than the caller's buffer.
	body = le32(uint32(ads.NoError))
	body = append(body, le32(4)...)
	body = append(body, 1, 2, 3, 4)
	if _, err := dataFrom("read", body, 2); err == nil ||
		!strings.Contains(err.Error(), "server returned") {
		t.Errorf("err = %v, want server returned", err)
	}
}

func TestStatusErrorMessage(t *testing.T) {
	se := &StatusError{Op: "read", Code: ads.DeviceSymbolNotFound}
	s := se.Error()
	if !strings.Contains(s, "read") || !strings.Contains(s, "0x0710") {
		t.Errorf("Error() = %q, want containing read and 0x0710", s)
	}
}

// sendNotificationPayload sends an unsolicited device notification (command
// 0x0008) carrying the given payload from the peer end: [6-byte TCP
// header][AMS header][payload].
func sendNotificationPayload(t *testing.T, peer net.Conn, payload []byte) {
	t.Helper()

	h := &ams.Header{
		TargetNetId: ams.NetId{10, 0, 0, 9, 1, 1},
		TargetPort:  851,
		SourceNetId: ams.NetId{192, 168, 1, 20, 1, 1},
		SourcePort:  25000,
		CommandID:   ads.CmdNotification,
		StateFlags:  ams.AmsStateResponse,
		DataLength:  uint32(len(payload)),
		InvokeID:    0,
	}
	writeResponse(t, peer, h, payload)
}

// writeNotificationFrame sends an unsolicited device notification (command
// 0x0008) from the peer end in the official AdsNotificationStream stamp
// format: [6-byte TCP header][AMS header][stream][data].
func writeNotificationFrame(t *testing.T, peer net.Conn, handle uint32, filetime uint64, data []byte) {
	t.Helper()
	sendNotificationPayload(t, peer, ads.BuildNotificationStream(filetime,
		ads.NotificationSample{Handle: handle, Data: data}))
}

func TestNotificationDispatch(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	const handle = uint32(7)
	got := make(chan DeviceNotification, 1)
	c.notifMu.Lock()
	c.notifs[handle] = func(n DeviceNotification) { got <- n }
	c.notifMu.Unlock()

	// A fixed moment: 1765680000 Unix seconds expressed as FILETIME
	// (100ns ticks since 1601-01-01), see TestFiletimeToTime.
	const unix = int64(1765680000)
	const filetime = uint64(unix+11644473600) * 10_000_000
	writeNotificationFrame(t, peer, handle, filetime, []byte{0x2A, 0x00})

	select {
	case n := <-got:
		if n.Handle != handle {
			t.Errorf("Handle = %d, want %d", n.Handle, handle)
		}
		if !bytes.Equal(n.Data, []byte{0x2A, 0x00}) {
			t.Errorf("Data = % X, want 2A 00", n.Data)
		}
		// The timestamp must decode to the exact FILETIME moment.
		if want := time.Unix(unix, 0); !n.Timestamp.Equal(want) {
			t.Errorf("Timestamp = %v, want %v", n.Timestamp, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notification handler was not called")
	}

	// A notification for an unknown handle must be dropped without a panic.
	writeNotificationFrame(t, peer, 999, filetime, []byte{1})
	// A malformed (too short) notification must be dropped as well; the
	// connection stays usable for both cases.
	peer.Write(make([]byte, ams.TcpHeaderSize+ams.HeaderSize+4))
}

func TestNotificationDispatchMultiSampleStream(t *testing.T) {
	// A stamp stream batching several samples (how the TwinCAT runtime
	// flushes its notification buffer) dispatches one handler call per
	// sample, each with its own stamp timestamp.
	c, peer := newPipeClient(t)
	startReader(c)

	const (
		filetime1 = uint64(1765680000+11644473600) * 10_000_000
		filetime2 = filetime1 + 10_000_000 // one second later
	)
	got := make(chan DeviceNotification, 2)
	c.notifMu.Lock()
	c.notifs[7] = func(n DeviceNotification) { got <- n }
	c.notifs[8] = func(n DeviceNotification) { got <- n }
	c.notifMu.Unlock()

	// Two stamps, one sample each — built by hand to exercise the multi-stamp
	// walk (BuildNotificationStream emits a single stamp).
	payload := []byte{
		0, 0, 0, 0, // Length (advisory)
		2, 0, 0, 0, // Stamps
	}
	for _, s := range []struct {
		ft     uint64
		handle uint32
		data   byte
	}{
		{filetime1, 7, 0xA1},
		{filetime2, 8, 0xB2},
	} {
		payload = binary.LittleEndian.AppendUint64(payload, s.ft)
		payload = binary.LittleEndian.AppendUint32(payload, 1) // Samples
		payload = binary.LittleEndian.AppendUint32(payload, s.handle)
		payload = binary.LittleEndian.AppendUint32(payload, 1) // size
		payload = append(payload, s.data)
	}
	sendNotificationPayload(t, peer, payload)

	for i, want := range []struct {
		handle uint32
		ft     uint64
		data   byte
	}{{7, filetime1, 0xA1}, {8, filetime2, 0xB2}} {
		select {
		case n := <-got:
			if n.Handle != want.handle || n.Data[0] != want.data {
				t.Errorf("sample %d = %+v, want handle %d data % X", i, n, want.handle, want.data)
			}
			if !n.Timestamp.Equal(filetimeToTime(want.ft)) {
				t.Errorf("sample %d timestamp = %v, want %v", i, n.Timestamp, filetimeToTime(want.ft))
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("sample %d was not dispatched", i)
		}
	}
}

func TestNotificationDispatchClassic(t *testing.T) {
	// Go-to-Go compatibility path: pushes in the classic AdsNotificationHeader
	// format ([handle][FILETIME][cbSample][data]), as sent by older versions
	// of this library, are still dispatched.
	c, peer := newPipeClient(t)
	startReader(c)

	const handle = uint32(7)
	got := make(chan DeviceNotification, 1)
	c.notifMu.Lock()
	c.notifs[handle] = func(n DeviceNotification) { got <- n }
	c.notifMu.Unlock()

	const unix = int64(1765680000)
	const filetime = uint64(unix+11644473600) * 10_000_000

	payload := make([]byte, 16+2)
	binary.LittleEndian.PutUint32(payload[0:4], handle)
	binary.LittleEndian.PutUint64(payload[4:12], filetime)
	binary.LittleEndian.PutUint32(payload[12:16], 2)
	copy(payload[16:], []byte{0x2A, 0x00})
	sendNotificationPayload(t, peer, payload)

	select {
	case n := <-got:
		if n.Handle != handle || !bytes.Equal(n.Data, []byte{0x2A, 0x00}) {
			t.Errorf("notification = %+v, want handle %d data 2A 00", n, handle)
		}
		if want := time.Unix(unix, 0); !n.Timestamp.Equal(want) {
			t.Errorf("Timestamp = %v, want %v", n.Timestamp, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("classic notification handler was not called")
	}

	// A truncated classic payload (size field past the end) is dropped, and a
	// following official-format push still works — the connection stays
	// usable.
	sendNotificationPayload(t, peer, make([]byte, 20))
	writeNotificationFrame(t, peer, handle, filetime, []byte{0x2B, 0x00})
	select {
	case n := <-got:
		if !bytes.Equal(n.Data, []byte{0x2B, 0x00}) {
			t.Errorf("Data = % X, want 2B 00", n.Data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notification after truncated classic frame was not dispatched")
	}
}

func TestFiletimeToTime(t *testing.T) {
	// FILETIME epoch: 1601-01-01, which is 11644473600 seconds before the
	// Unix epoch, in 100ns ticks: 116444736000000000.
	if got, want := filetimeToTime(116444736000000000), time.Unix(0, 0); !got.Equal(want) {
		t.Errorf("filetimeToTime(1601 epoch) = %v, want %v", got, want)
	}

	// 1765680000 Unix seconds = 2026-12-13T00:00:00Z.
	ft := uint64(1765680000+11644473600) * 10_000_000
	if got, want := filetimeToTime(ft), time.Unix(1765680000, 0); !got.Equal(want) {
		t.Errorf("filetimeToTime(%d) = %v, want %v", ft, got, want)
	}
}

func TestDurationToMS(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want uint32
	}{
		{0, 0},
		{-time.Second, 0},
		{500 * time.Microsecond, 0}, // sub-ms truncates to 0
		{time.Millisecond, 1},
		{1500 * time.Microsecond, 1},
		{200 * time.Millisecond, 200},
		{time.Second, 1000},
		{time.Duration(math.MaxInt64), ^uint32(0)}, // clamped
	}
	for _, tt := range tests {
		if got := durationToMS(tt.d); got != tt.want {
			t.Errorf("durationToMS(%v) = %d, want %d", tt.d, got, tt.want)
		}
	}
}

func TestAddDeviceNotification(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type result struct {
		handle uint32
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		h, err := c.AddDeviceNotification(1000, 1, 4, ads.AdsTransServerOnCha, 50*time.Millisecond, 0,
			func(n DeviceNotification) {})
		resCh <- result{handle: h, err: err}
	}()

	// Verify the request: command 0x0006 and the official 40-byte payload
	// (group, offset, length, trans mode, max delay in 100ns ticks, cycle
	// time in 100ns ticks, 16 reserved zero bytes).
	body := readRequestFrame(t, peer)
	h, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if h.CommandID != ads.CmdAddNotification {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdAddNotification)
	}
	req := body[ams.HeaderSize:]
	if len(req) != 40 {
		t.Fatalf("request payload = %d bytes, want 40", len(req))
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != 1000 {
		t.Errorf("index group = %d, want 1000", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 1 {
		t.Errorf("index offset = %d, want 1", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4 {
		t.Errorf("length = %d, want 4", got)
	}
	if got := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16])); got != ads.AdsTransServerOnCha {
		t.Errorf("trans mode = %d, want AdsTransServerOnCha", got)
	}
	if got := binary.LittleEndian.Uint32(req[16:20]); got != 500000 {
		t.Errorf("max delay = %d (100ns ticks), want 500000 (50 ms)", got)
	}
	if got := binary.LittleEndian.Uint32(req[20:24]); got != 0 {
		t.Errorf("cycle time = %d (100ns ticks), want 0", got)
	}
	for i, b := range req[24:40] {
		if b != 0 {
			t.Errorf("reserved byte %d = %#02X, want 0x00", i, b)
		}
	}

	// Answer with result NoError and handle 42.
	respBody := le32(uint32(ads.NoError))
	respBody = append(respBody, le32(42)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, h.InvokeID, 0, len(respBody)), respBody)

	res := <-resCh
	if res.err != nil {
		t.Fatalf("AddDeviceNotification: %v", res.err)
	}
	if res.handle != 42 {
		t.Errorf("handle = %d, want 42", res.handle)
	}

	// The handler must be registered under the server-assigned handle.
	c.notifMu.Lock()
	_, ok := c.notifs[42]
	c.notifMu.Unlock()
	if !ok {
		t.Error("handler not registered for handle 42")
	}
}

func TestAddDeviceNotificationServerError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.AddDeviceNotification(1000, 1, 4, ads.AdsTransClientCycle, 0, 0,
			func(n DeviceNotification) {})
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	h, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, h.InvokeID, 0, 4),
		le32(uint32(ads.DeviceInvalidSize)))

	err := <-errCh
	var se *StatusError
	if !errors.As(err, &se) || se.Code != ads.DeviceInvalidSize {
		t.Errorf("err = %v, want StatusError{DeviceInvalidSize}", err)
	}

	// A failed registration must not leave a handler behind.
	c.notifMu.Lock()
	n := len(c.notifs)
	c.notifMu.Unlock()
	if n != 0 {
		t.Errorf("notifs = %d, want 0", n)
	}
}

func TestAddDeviceNotificationValidation(t *testing.T) {
	c, _ := newPipeClient(t)

	if _, err := c.AddDeviceNotification(1, 1, 2, ads.AdsTransServerOnCha, 0, 0, nil); err == nil {
		t.Error("nil handler: err = nil, want error")
	}
	if _, err := c.AddDeviceNotification(1, 1, 0, ads.AdsTransServerOnCha, 0, 0,
		func(n DeviceNotification) {}); err == nil {
		t.Error("zero length: err = nil, want error")
	}
}

func TestDeleteDeviceNotification(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	c.notifMu.Lock()
	c.notifs[42] = func(n DeviceNotification) {}
	c.notifMu.Unlock()

	errCh := make(chan error, 1)
	go func() { errCh <- c.DeleteDeviceNotification(42) }()

	// The request carries just the handle.
	body := readRequestFrame(t, peer)
	h, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if h.CommandID != ads.CmdDeleteNotification {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdDeleteNotification)
	}
	req := body[ams.HeaderSize:]
	if len(req) != 4 {
		t.Fatalf("request payload = %d bytes, want 4", len(req))
	}
	if got := binary.LittleEndian.Uint32(req); got != 42 {
		t.Errorf("handle = %d, want 42", got)
	}

	writeResponse(t, peer, respHeader(ads.CmdDeleteNotification, h.InvokeID, 0, 4),
		le32(uint32(ads.NoError)))

	if err := <-errCh; err != nil {
		t.Fatalf("DeleteDeviceNotification: %v", err)
	}

	c.notifMu.Lock()
	_, ok := c.notifs[42]
	c.notifMu.Unlock()
	if ok {
		t.Error("handler still registered after delete")
	}
}

func TestDoTimeoutClearsInflight(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)
	c.timeout = 100 * time.Millisecond

	errCh := make(chan error, 1)
	go func() {
		_, err := c.do("read", ads.CmdRead, nil)
		errCh <- err
	}()

	// Drain the request but never answer it: the client must time out.
	readRequestFrame(t, peer)

	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Errorf("err = %v, want timeout", err)
	}

	// After the timeout the in-flight slot is free again: the next request
	// is sent with a fresh invoke id and answered normally.
	errCh2 := make(chan error, 1)
	go func() {
		_, err := c.do("read", ads.CmdRead, nil)
		errCh2 <- err
	}()
	body := readRequestFrame(t, peer)
	h, _ := ams.Decode(body[:ams.HeaderSize])
	if h.InvokeID != 2 {
		t.Errorf("InvokeID = %d, want 2", h.InvokeID)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, h.InvokeID, 0, 4), make([]byte, 4))
	if err := <-errCh2; err != nil {
		t.Errorf("request after timeout: %v", err)
	}
}

func TestDoWriteFailure(t *testing.T) {
	c, peer := newPipeClient(t)
	// The router end vanishes before the request is written.
	peer.Close()

	errCh := make(chan error, 1)
	go func() {
		_, err := c.do("read", ads.CmdRead, nil)
		errCh <- err
	}()

	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "write") {
		t.Errorf("err = %v, want write error", err)
	}
}

// TestRegisterSymbolVersionChanged verifies the official symbol-version
// watch registration: an on-change AddDeviceNotification on
// ADSIGRP_SYM_VERSION (0xF008), offset 0, length 1 — the request the C#
// client sends for RegisterSymbolVersionChanged.
func TestRegisterSymbolVersionChanged(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type result struct {
		handle uint32
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		h, err := c.RegisterSymbolVersionChanged(func(n DeviceNotification) {})
		resCh <- result{handle: h, err: err}
	}()

	body := readRequestFrame(t, peer)
	h, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if h.CommandID != ads.CmdAddNotification {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdAddNotification)
	}
	req := body[ams.HeaderSize:]
	if len(req) != 40 {
		t.Fatalf("request payload = %d bytes, want 40", len(req))
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != ads.IgrpSymVersion {
		t.Errorf("index group = 0x%04X, want 0x%04X", got, ads.IgrpSymVersion)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 0 {
		t.Errorf("index offset = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 1 {
		t.Errorf("length = %d, want 1", got)
	}
	if got := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16])); got != ads.AdsTransServerOnCha {
		t.Errorf("trans mode = %d, want AdsTransServerOnCha", got)
	}
	if got := binary.LittleEndian.Uint32(req[16:24]); got != 0 {
		t.Errorf("max delay/cycle = %d, want 0", got)
	}

	// Answer with result NoError and handle 7.
	respBody := le32(uint32(ads.NoError))
	respBody = append(respBody, le32(7)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, h.InvokeID, 0, len(respBody)), respBody)

	res := <-resCh
	if res.err != nil {
		t.Fatalf("RegisterSymbolVersionChanged: %v", res.err)
	}
	if res.handle != 7 {
		t.Errorf("handle = %d, want 7", res.handle)
	}
}

// writeRespBody answers a pending Write request with result NoError.
func writeRespBody(t *testing.T, peer net.Conn, h *ams.Header) {
	t.Helper()
	writeResponse(t, peer, respHeader(ads.CmdWrite, h.InvokeID, 0, 4), le32(uint32(ads.NoError)))
}

// TestWriteAnyStringEncodings verifies the official any-string write: the
// value is truncated to length characters (the PLC character count), then
// written with a NUL terminator — ANSI as a NUL byte, Unicode as UTF-16LE
// plus a NUL code unit (the WSTRING(n) = 2n+2 wire convention).
func TestWriteAnyStringEncodings(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		length   int
		encoding StringEncoding
		wantData []byte
	}{
		{
			name:     "ANSI writes value plus NUL",
			value:    "hello",
			length:   16,
			encoding: EncodingAnsi,
			wantData: []byte("hello\x00"),
		},
		{
			name:     "ANSI truncates to length",
			value:    "hello world",
			length:   3,
			encoding: EncodingAnsi,
			wantData: []byte("hel\x00"),
		},
		{
			name:     "Unicode writes UTF-16LE plus NUL code unit",
			value:    "héllo",
			length:   16,
			encoding: EncodingUnicode,
			// "héllo" = h 68 00, é E9 00, l 6C 00, l 6C 00, o 6F 00,
			// plus the terminator 00 00.
			wantData: []byte{0x68, 0, 0xE9, 0, 0x6C, 0, 0x6C, 0, 0x6F, 0, 0, 0},
		},
		{
			name:     "Unicode truncates at a code unit boundary",
			value:    "héllo",
			length:   3,
			encoding: EncodingUnicode,
			wantData: []byte{0x68, 0, 0xE9, 0, 0x6C, 0, 0, 0},
		},
		{
			name:     "Unicode truncation never splits a surrogate pair",
			value:    "\U0001F600x", // grinning face: one rune, two UTF-16 units
			length:   1,
			encoding: EncodingUnicode,
			// One unit would be a lone high surrogate: dropped, leaving
			// just the terminator.
			wantData: []byte{0, 0},
		},
		{
			name:     "empty value writes just the terminator",
			value:    "",
			length:   5,
			encoding: EncodingAnsi,
			wantData: []byte{0},
		},
		{
			name:     "zero-length Unicode writes just the terminator",
			value:    "x",
			length:   0,
			encoding: EncodingUnicode,
			wantData: []byte{0, 0},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, peer := newPipeClient(t)
			startReader(c)

			errCh := make(chan error, 1)
			go func() { errCh <- c.WriteAnyString(1000, 6, tt.value, tt.length, tt.encoding) }()

			body := readRequestFrame(t, peer)
			h, err := ams.Decode(body[:ams.HeaderSize])
			if err != nil {
				t.Fatalf("decode request: %v", err)
			}
			if h.CommandID != ads.CmdWrite {
				t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdWrite)
			}
			req := body[ams.HeaderSize:]
			if got := binary.LittleEndian.Uint32(req[0:4]); got != 1000 {
				t.Errorf("index group = %d, want 1000", got)
			}
			if got := binary.LittleEndian.Uint32(req[4:8]); got != 6 {
				t.Errorf("index offset = %d, want 6", got)
			}
			if got := binary.LittleEndian.Uint32(req[8:12]); got != uint32(len(tt.wantData)) {
				t.Fatalf("declared data length = %d, want %d", got, len(tt.wantData))
			}
			if got := req[12:]; !bytes.Equal(got, tt.wantData) {
				t.Errorf("data = % X, want % X", got, tt.wantData)
			}

			writeRespBody(t, peer, h)
			if err := <-errCh; err != nil {
				t.Fatalf("WriteAnyString: %v", err)
			}
		})
	}

	t.Run("NegativeLengthRejected", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)
		defer peer.Close()

		if err := c.WriteAnyString(1000, 6, "x", -1, EncodingAnsi); err == nil {
			t.Fatal("negative length should fail")
		}
	})

	t.Run("UnknownEncodingRejected", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)
		defer peer.Close()

		if err := c.WriteAnyString(1000, 6, "x", 8, StringEncoding(99)); err == nil {
			t.Fatal("unknown encoding should fail")
		}
	})
}

// TestReadAnyStringUnicode verifies the WSTRING read side: UTF-16LE decoded
// up to the first NUL code unit, while the ANSI mode keeps trimming trailing
// NUL bytes.
func TestReadAnyStringUnicode(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	var got string
	go func() {
		s, err := c.ReadAnyString(1000, 6, 16, EncodingUnicode)
		got = s
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	h, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}

	// "hi" in UTF-16LE followed by NUL padding up to 16 bytes.
	respBody := le32(uint32(ads.NoError))
	respBody = append(respBody, le32(16)...)
	respBody = append(respBody, 0x68, 0, 0x69, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	writeResponse(t, peer, respHeader(ads.CmdRead, h.InvokeID, 0, len(respBody)), respBody)

	if err := <-errCh; err != nil {
		t.Fatalf("ReadAnyString: %v", err)
	}
	if got != "hi" {
		t.Errorf("string = %q, want %q", got, "hi")
	}
}
