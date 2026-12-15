package server_test

import (
	"encoding/binary"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/server"
)

// newTestServer returns a server with the logger redirected to a temp dir.
// It is not started: HandlePacket is exercised without a router.
func newTestServer(t *testing.T, name string) *server.Server {
	t.Helper()
	logger.GetLogger(t.TempDir(), 7)
	return server.NewServer(25000, name)
}

// buildReq assembles an AMS packet ([32-byte AMS header][payload]) like the
// one ams.Connection delivers to HandlePacket.
func buildReq(cmd uint16, invokeID uint32, payload []byte) []byte {
	h := &ams.Header{
		TargetNetId: ams.NetId{192, 168, 1, 20, 1, 1},
		TargetPort:  25000,
		SourceNetId: ams.NetId{192, 168, 1, 30, 1, 1},
		SourcePort:  40000,
		CommandID:   cmd,
		StateFlags:  ams.AmsStateRequest,
		DataLength:  uint32(len(payload)),
		InvokeID:    invokeID,
	}
	return append(h.Encode(), payload...)
}

// handle sends req and requires a well-formed, error-free response.
func handle(t *testing.T, s *server.Server, req []byte) (*ams.Header, []byte) {
	t.Helper()
	resp, err := s.HandlePacket(req)
	if err != nil {
		t.Fatalf("HandlePacket: %v", err)
	}
	if resp == nil {
		t.Fatal("HandlePacket returned no response")
	}
	return parseResp(t, resp)
}

// parseResp decodes a HandlePacket response:
// [6-byte AMS/TCP header][32-byte AMS header][body].
func parseResp(t *testing.T, resp []byte) (*ams.Header, []byte) {
	t.Helper()
	if len(resp) < ams.TcpHeaderSize+ams.HeaderSize {
		t.Fatalf("response too short: %d bytes", len(resp))
	}

	tcp := resp[:ams.TcpHeaderSize]
	if got := binary.LittleEndian.Uint16(tcp[0:2]); got != 0 {
		t.Errorf("AMS/TCP command = 0x%04X, want 0x0000", got)
	}
	if got, want := binary.LittleEndian.Uint32(tcp[2:6]), uint32(len(resp)-ams.TcpHeaderSize); got != want {
		t.Errorf("AMS/TCP length = %d, want %d", got, want)
	}

	body := resp[ams.TcpHeaderSize:]
	h, err := ams.Decode(body)
	if err != nil {
		t.Fatalf("decode AMS header: %v", err)
	}
	if h.StateFlags != ams.AmsStateResponse {
		t.Errorf("StateFlags = 0x%04X, want 0x%04X (response)", h.StateFlags, ams.AmsStateResponse)
	}
	return h, body[ams.HeaderSize:]
}

// le32 builds a little-endian uint32 payload fragment.
func le32(v uint32) []byte {
	return binary.LittleEndian.AppendUint32(nil, v)
}

func TestHandlePacketTooSmall(t *testing.T) {
	srv := newTestServer(t, "Test")

	resp, err := srv.HandlePacket(make([]byte, ams.HeaderSize-1))
	if resp != nil || err != nil {
		t.Errorf("resp = %v, err = %v, want nil, nil", resp, err)
	}
}

func TestHandlePacketUnknownCommand(t *testing.T) {
	srv := newTestServer(t, "Test")

	// 0x000A/0x000B are undefined ADS commands.
	for _, cmd := range []uint16{ads.CmdInvalid, 0x000A, 0x000B, 0xFFFF} {
		resp, err := srv.HandlePacket(buildReq(cmd, 1, nil))
		if resp != nil || err != nil {
			t.Errorf("cmd 0x%04X: resp = %v, err = %v, want nil, nil", cmd, resp, err)
		}
	}
}

// notifReq assembles an AddDeviceNotification request with the official
// layout: group (4) + offset (4) + length (4) + mode (4) + max delay (4) +
// cycle time (4) + 16 reserved bytes. Delays go in as milliseconds and are
// encoded as 100ns ticks, like the official client.
func notifReq(group, offset, length uint32, mode ads.AdsTransMode, maxDelayMS, cycleTimeMS uint32) []byte {
	payload := make([]byte, 40)
	binary.LittleEndian.PutUint32(payload[0:4], group)
	binary.LittleEndian.PutUint32(payload[4:8], offset)
	binary.LittleEndian.PutUint32(payload[8:12], length)
	binary.LittleEndian.PutUint32(payload[12:16], uint32(mode))
	binary.LittleEndian.PutUint32(payload[16:20], maxDelayMS*10000)
	binary.LittleEndian.PutUint32(payload[20:24], cycleTimeMS*10000)
	return buildReq(ads.CmdAddNotification, 3, payload)
}

func TestHandlePacketAddDeviceNotification(t *testing.T) {
	srv := newTestServer(t, "Test")

	t.Run("OnChaRegisters", func(t *testing.T) {
		h, body := handle(t, srv, notifReq(1000, 1, 2, ads.AdsTransServerOnCha, 0, 0))

		if h.CommandID != ads.CmdAddNotification {
			t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdAddNotification)
		}
		if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
			t.Errorf("result = 0x%04X, want NoError", got)
		}
		if handle := binary.LittleEndian.Uint32(body[4:8]); handle == 0 {
			t.Error("notification handle = 0, want non-zero")
		}
	})

	t.Run("HandlesIncrement", func(t *testing.T) {
		_, body1 := handle(t, srv, notifReq(1000, 5, 4, ads.AdsTransServerOnCha, 0, 0))
		_, body2 := handle(t, srv, notifReq(1000, 6, 4, ads.AdsTransServerOnCha, 0, 0))

		h1 := binary.LittleEndian.Uint32(body1[4:8])
		h2 := binary.LittleEndian.Uint32(body2[4:8])
		if h2 == h1 {
			t.Errorf("handles not distinct: %d == %d", h1, h2)
		}
	})

	t.Run("InvalidRequests", func(t *testing.T) {
		invalid := map[string]struct {
			req  []byte
			want ads.ErrorCode
		}{
			"too short":       {buildReq(ads.CmdAddNotification, 1, make([]byte, 20)), ads.DeviceInvalidSize},
			"zero length":     {notifReq(1000, 1, 0, ads.AdsTransServerOnCha, 0, 0), ads.DeviceInvalidSize},
			"oversized":       {notifReq(1000, 1, ams.MaxPacketSize+1, ads.AdsTransServerOnCha, 0, 0), ads.DeviceInvalidWatchsize},
			"client cycle":    {notifReq(1000, 1, 2, ads.AdsTransClientCycle, 0, 0), ads.DeviceTransModeNotSupported},
			"unknown mode":    {notifReq(1000, 1, 2, ads.AdsTransMode(9), 0, 0), ads.DeviceTransModeNotSupported},
			"cycle time zero": {notifReq(1000, 1, 2, ads.AdsTransServerCycle, 0, 0), ads.DeviceInvalidSize},
		}
		for name, tt := range invalid {
			resp, err := srv.HandlePacket(tt.req)
			if err != nil {
				t.Errorf("%s: HandlePacket: %v", name, err)
				continue
			}
			h, body := parseResp(t, resp)
			if h.CommandID != ads.CmdAddNotification {
				t.Errorf("%s: CommandID = 0x%04X, want 0x%04X", name, h.CommandID, ads.CmdAddNotification)
			}
			if got := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); got != tt.want {
				t.Errorf("%s: result = 0x%04X, want 0x%04X", name, uint32(got), uint32(tt.want))
			}
			if got := binary.LittleEndian.Uint32(body[4:8]); got != 0 {
				t.Errorf("%s: handle = %d, want 0", name, got)
			}
		}
	})
}

func TestHandlePacketDeleteDeviceNotification(t *testing.T) {
	srv := newTestServer(t, "Test")

	// Register one, then delete it by its handle.
	_, body := handle(t, srv, notifReq(1000, 1, 2, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])

	var delReq [4]byte
	binary.LittleEndian.PutUint32(delReq[:], h)
	_, delBody := handle(t, srv, buildReq(ads.CmdDeleteNotification, 4, delReq[:]))
	if got := binary.LittleEndian.Uint32(delBody[0:4]); got != uint32(ads.NoError) {
		t.Errorf("result = 0x%04X, want NoError", got)
	}

	// Deleting the same handle again must fail with the official
	// "notification handle is invalid" code.
	resp, err := srv.HandlePacket(buildReq(ads.CmdDeleteNotification, 5, delReq[:]))
	if err != nil {
		t.Fatalf("second delete: %v", err)
	}
	_, delBody2 := parseResp(t, resp)
	if got := binary.LittleEndian.Uint32(delBody2[0:4]); got != uint32(ads.DeviceNotifyHandleInvalid) {
		t.Errorf("second delete result = 0x%04X, want DeviceNotifyHandleInvalid", got)
	}

	// An unknown handle reports the same official code.
	resp, err = srv.HandlePacket(buildReq(ads.CmdDeleteNotification, 6, []byte{0xFF, 0xFF, 0, 0}))
	if err != nil {
		t.Fatalf("unknown handle: HandlePacket: %v", err)
	}
	_, body = parseResp(t, resp)
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceNotifyHandleInvalid) {
		t.Errorf("unknown handle result = 0x%04X, want DeviceNotifyHandleInvalid", got)
	}

	// A too-short request is a size problem and keeps the size code.
	resp, err = srv.HandlePacket(buildReq(ads.CmdDeleteNotification, 7, nil))
	if err != nil {
		t.Fatalf("too short: HandlePacket: %v", err)
	}
	_, body = parseResp(t, resp)
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("too short result = 0x%04X, want DeviceInvalidSize", got)
	}
}

func TestHandlePacketReadDeviceInfo(t *testing.T) {
	srv := newTestServer(t, "MyDevice")

	h, body := handle(t, srv, buildReq(ads.CmdReadDeviceInfo, 7, nil))

	if h.CommandID != ads.CmdReadDeviceInfo {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdReadDeviceInfo)
	}
	if h.InvokeID != 7 {
		t.Errorf("InvokeID = %d, want 7 (echo)", h.InvokeID)
	}
	// The response must swap request target and source.
	if h.TargetNetId != (ams.NetId{192, 168, 1, 30, 1, 1}) || h.TargetPort != 40000 {
		t.Errorf("target = %v:%d, want 192.168.1.30.1.1:40000", h.TargetNetId, h.TargetPort)
	}
	if h.SourceNetId != (ams.NetId{192, 168, 1, 20, 1, 1}) || h.SourcePort != 25000 {
		t.Errorf("source = %v:%d, want 192.168.1.20.1.1:25000", h.SourceNetId, h.SourcePort)
	}

	// Body: err(4) + major(1) + minor(1) + build(2) + name(16).
	if len(body) != 24 {
		t.Fatalf("body length = %d, want 24", len(body))
	}
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Errorf("error = 0x%04X, want NoError", uint32(code))
	}
	if body[4] != 1 || body[5] != 2 || binary.LittleEndian.Uint16(body[6:8]) != 3 {
		t.Errorf("version = %d.%d.%d, want 1.2.3", body[4], body[5], binary.LittleEndian.Uint16(body[6:8]))
	}
	if name := string(body[8:24]); name != "MyDevice\x00\x00\x00\x00\x00\x00\x00\x00" {
		t.Errorf("name = %q, want NUL-padded %q", name, "MyDevice")
	}
}

func TestHandlePacketReadDeviceInfoLongName(t *testing.T) {
	srv := newTestServer(t, "ThisNameIsWayTooLong")

	_, body := handle(t, srv, buildReq(ads.CmdReadDeviceInfo, 1, nil))

	if len(body) != 24 {
		t.Fatalf("body length = %d, want 24", len(body))
	}
	if name := string(body[8:24]); name != "ThisNameIsWayToo" {
		t.Errorf("name = %q, want truncated %q", name, "ThisNameIsWayToo")
	}
}

func TestHandlePacketReadState(t *testing.T) {
	srv := newTestServer(t, "Test")

	// Default state is STATE_RUN.
	h, body := handle(t, srv, buildReq(ads.CmdReadState, 1, nil))
	if h.CommandID != ads.CmdReadState {
		t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdReadState)
	}
	if len(body) != 8 {
		t.Fatalf("body length = %d, want 8", len(body))
	}
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Errorf("error = 0x%04X, want NoError", uint32(code))
	}
	if state := ads.ADSState(binary.LittleEndian.Uint16(body[4:6])); state != ads.STATE_RUN {
		t.Errorf("state = %d, want STATE_RUN (%d)", state, ads.STATE_RUN)
	}
	if dev := binary.LittleEndian.Uint16(body[6:8]); dev != 0 {
		t.Errorf("device state = %d, want 0", dev)
	}
}

func TestSetStateAndDeviceState(t *testing.T) {
	srv := newTestServer(t, "Test")

	srv.SetState(ads.STATE_CONFIG)
	srv.SetDeviceState(0x1234)

	_, body := handle(t, srv, buildReq(ads.CmdReadState, 1, nil))
	if state := ads.ADSState(binary.LittleEndian.Uint16(body[4:6])); state != ads.STATE_CONFIG {
		t.Errorf("state = %d, want STATE_CONFIG (%d)", state, ads.STATE_CONFIG)
	}
	if dev := binary.LittleEndian.Uint16(body[6:8]); dev != 0x1234 {
		t.Errorf("device state = 0x%04X, want 0x1234", dev)
	}

	// Invalid states are ignored, the valid device state word remains.
	srv.SetState(ads.STATE_MAXSTATES)
	_, body = handle(t, srv, buildReq(ads.CmdReadState, 2, nil))
	if state := ads.ADSState(binary.LittleEndian.Uint16(body[4:6])); state != ads.STATE_CONFIG {
		t.Errorf("state = %d, want STATE_CONFIG (%d) after invalid SetState", state, ads.STATE_CONFIG)
	}
}

func TestHandlePacketWriteControl(t *testing.T) {
	srv := newTestServer(t, "Test")

	t.Run("ValidStateChangesState", func(t *testing.T) {
		h, body := handle(t, srv, buildReq(ads.CmdWriteControl, 2, []byte{byte(ads.STATE_CONFIG), 0}))
		if h.CommandID != ads.CmdWriteControl {
			t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdWriteControl)
		}
		if len(body) != 4 {
			t.Fatalf("body length = %d, want 4", len(body))
		}
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
			t.Errorf("error = 0x%04X, want NoError", uint32(code))
		}

		_, body = handle(t, srv, buildReq(ads.CmdReadState, 3, nil))
		if state := ads.ADSState(binary.LittleEndian.Uint16(body[4:6])); state != ads.STATE_CONFIG {
			t.Errorf("state = %d, want STATE_CONFIG (%d)", state, ads.STATE_CONFIG)
		}
	})

	t.Run("InvalidStateRejected", func(t *testing.T) {
		// STATE_MAXSTATES is the first invalid state.
		payload := le32(0)
		payload[0] = byte(ads.STATE_MAXSTATES)
		h, body := handle(t, srv, buildReq(ads.CmdWriteControl, 4, payload))
		if h.CommandID != ads.CmdWriteControl {
			t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdWriteControl)
		}
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}

		// The previous state must be unchanged.
		_, body = handle(t, srv, buildReq(ads.CmdReadState, 5, nil))
		if state := ads.ADSState(binary.LittleEndian.Uint16(body[4:6])); state != ads.STATE_CONFIG {
			t.Errorf("state = %d, want STATE_CONFIG (%d)", state, ads.STATE_CONFIG)
		}
	})

	t.Run("TooShort", func(t *testing.T) {
		_, body := handle(t, srv, buildReq(ads.CmdWriteControl, 6, []byte{byte(ads.STATE_RUN)}))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})
}

func TestHandlePacketRead(t *testing.T) {
	t.Run("WithData", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		srv.OnRead = func(group, offset uint32, buf []byte) ads.ErrorCode {
			if group != 1000 || offset != 200 || len(buf) != 4 {
				return ads.DeviceInvalidSize
			}
			copy(buf, []byte{0xDE, 0xAD, 0xBE, 0xEF})
			return ads.NoError
		}

		req := le32(1000)
		req = append(req, le32(200)...)
		req = append(req, le32(4)...)

		h, body := handle(t, srv, buildReq(ads.CmdRead, 1, req))
		if h.CommandID != ads.CmdRead {
			t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdRead)
		}
		// Body: err(4) + length(4) + data.
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
			t.Fatalf("error = 0x%04X, want NoError", uint32(code))
		}
		if n := binary.LittleEndian.Uint32(body[4:8]); n != 4 {
			t.Fatalf("data length = %d, want 4", n)
		}
		if got := string(body[8:12]); got != "\xDE\xAD\xBE\xEF" {
			t.Errorf("data = % X, want DE AD BE EF", body[8:12])
		}
	})

	t.Run("TooShortRequest", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		srv.OnRead = func(group, offset uint32, buf []byte) ads.ErrorCode { return ads.NoError }

		_, body := handle(t, srv, buildReq(ads.CmdRead, 2, make([]byte, 8)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})

	t.Run("NoCallback", func(t *testing.T) {
		srv := newTestServer(t, "Test")

		req := le32(1000)
		req = append(req, le32(200)...)
		req = append(req, le32(4)...)

		_, body := handle(t, srv, buildReq(ads.CmdRead, 3, req))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidOffset {
			t.Errorf("error = 0x%04X, want DeviceInvalidOffset", uint32(code))
		}
	})

	t.Run("OversizedLength", func(t *testing.T) {
		// A read larger than a packet can never be answered: reject with
		// DeviceInvalidSize instead of allocating.
		srv := newTestServer(t, "Test")
		srv.OnRead = func(group, offset uint32, buf []byte) ads.ErrorCode {
			t.Error("OnRead must not be called for an oversized length")
			return ads.NoError
		}

		req := le32(1000)
		req = append(req, le32(200)...)
		req = append(req, le32(ams.MaxPacketSize+1)...)

		_, body := handle(t, srv, buildReq(ads.CmdRead, 4, req))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})
}

func TestHandlePacketWrite(t *testing.T) {
	writeReq := func(group, offset uint32, data []byte) []byte {
		req := le32(group)
		req = append(req, le32(offset)...)
		req = append(req, le32(uint32(len(data)))...)
		return append(req, data...)
	}

	t.Run("WithData", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		var gotGroup, gotOffset uint32
		var gotData []byte
		srv.OnWrite = func(group, offset uint32, data []byte) ads.ErrorCode {
			gotGroup, gotOffset, gotData = group, offset, append([]byte(nil), data...)
			return ads.NoError
		}

		h, body := handle(t, srv, buildReq(ads.CmdWrite, 1, writeReq(1000, 200, []byte{1, 2, 3})))
		if h.CommandID != ads.CmdWrite {
			t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdWrite)
		}
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
			t.Errorf("error = 0x%04X, want NoError", uint32(code))
		}
		if gotGroup != 1000 || gotOffset != 200 || len(gotData) != 3 {
			t.Errorf("callback got %d:%d % X, want 1000:200 [1 2 3]", gotGroup, gotOffset, gotData)
		}
	})

	t.Run("TooShortRequest", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		srv.OnWrite = func(group, offset uint32, data []byte) ads.ErrorCode { return ads.NoError }

		_, body := handle(t, srv, buildReq(ads.CmdWrite, 2, make([]byte, 8)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})

	t.Run("LengthExceedsPayload", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		srv.OnWrite = func(group, offset uint32, data []byte) ads.ErrorCode { return ads.NoError }

		// Claims 100 bytes of data but carries only 3.
		req := le32(1000)
		req = append(req, le32(200)...)
		req = append(req, le32(100)...)
		req = append(req, 1, 2, 3)

		_, body := handle(t, srv, buildReq(ads.CmdWrite, 3, req))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})

	t.Run("NoCallback", func(t *testing.T) {
		srv := newTestServer(t, "Test")

		_, body := handle(t, srv, buildReq(ads.CmdWrite, 4, writeReq(1000, 200, []byte{1})))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidOffset {
			t.Errorf("error = 0x%04X, want DeviceInvalidOffset", uint32(code))
		}
	})
}

func TestHandlePacketReadWrite(t *testing.T) {
	rwReq := func(group, offset, readLen, writeLen uint32, writeData []byte) []byte {
		req := le32(group)
		req = append(req, le32(offset)...)
		req = append(req, le32(readLen)...)
		req = append(req, le32(writeLen)...)
		return append(req, writeData...)
	}

	t.Run("WithData", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		var gotWrite []byte
		srv.OnReadWrite = func(group, offset uint32, readData, writeData []byte) ads.ErrorCode {
			gotWrite = append([]byte(nil), writeData...)
			copy(readData, []byte{0x01, 0x02})
			return ads.NoError
		}

		h, body := handle(t, srv, buildReq(ads.CmdReadWrite, 1, rwReq(1000, 200, 2, 2, []byte{0x2A, 0x01})))
		if h.CommandID != ads.CmdReadWrite {
			t.Errorf("CommandID = 0x%04X, want 0x%04X", h.CommandID, ads.CmdReadWrite)
		}
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
			t.Fatalf("error = 0x%04X, want NoError", uint32(code))
		}
		if n := binary.LittleEndian.Uint32(body[4:8]); n != 2 {
			t.Fatalf("data length = %d, want 2", n)
		}
		if body[8] != 0x01 || body[9] != 0x02 {
			t.Errorf("data = % X, want 01 02", body[8:10])
		}
		if len(gotWrite) != 2 || gotWrite[0] != 0x2A {
			t.Errorf("write data = % X, want 2A 01", gotWrite)
		}
	})

	t.Run("TooShortRequest", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		srv.OnReadWrite = func(group, offset uint32, readData, writeData []byte) ads.ErrorCode {
			return ads.NoError
		}

		_, body := handle(t, srv, buildReq(ads.CmdReadWrite, 2, make([]byte, 12)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})

	t.Run("WriteLenExceedsPayload", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		srv.OnReadWrite = func(group, offset uint32, readData, writeData []byte) ads.ErrorCode {
			return ads.NoError
		}

		// Claims 50 write bytes but carries only 2.
		_, body := handle(t, srv, buildReq(ads.CmdReadWrite, 3, rwReq(1000, 200, 2, 50, []byte{1, 2})))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})

	t.Run("ReadLenTooBig", func(t *testing.T) {
		srv := newTestServer(t, "Test")
		srv.OnReadWrite = func(group, offset uint32, readData, writeData []byte) ads.ErrorCode {
			return ads.NoError
		}

		_, body := handle(t, srv, buildReq(ads.CmdReadWrite, 4, rwReq(1000, 200, ams.MaxPacketSize+1, 0, nil)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("error = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})

	t.Run("NoCallback", func(t *testing.T) {
		srv := newTestServer(t, "Test")

		_, body := handle(t, srv, buildReq(ads.CmdReadWrite, 5, rwReq(1000, 200, 2, 0, nil)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidOffset {
			t.Errorf("error = 0x%04X, want DeviceInvalidOffset", uint32(code))
		}
	})
}

// TestServerClose covers Close: it tears the connection down and is safe to
// call repeatedly. (Logging after the close is silently dropped by the
// logger, so later tests of this binary keep running.)
func TestServerClose(t *testing.T) {
	srv := newTestServer(t, "CloseTest")
	srv.Close()
	srv.Close() // idempotent: the connection is already gone
}
