package client

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
)

// A fixed FILETIME moment (1765680000 Unix seconds), see TestNotificationDispatch.
const stateTestFiletime = uint64(int64(1765680000)+11644473600) * 10_000_000

func TestRegisterStateNotification(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type result struct {
		handle uint32
		err    error
	}
	resCh := make(chan result, 1)
	got := make(chan ams.StateInfo, 4)
	go func() {
		h, err := c.RegisterStateNotification(func(info ams.StateInfo) { got <- info })
		resCh <- result{handle: h, err: err}
	}()

	// Verify the request: command 0x0006 on the device state group, offset
	// 0, length 4, on-change mode, no delays.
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
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupDeviceData) {
		t.Errorf("index group = 0x%04X, want IndexGroupDeviceData", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 0 {
		t.Errorf("index offset = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4 {
		t.Errorf("length = %d, want 4", got)
	}
	if got := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16])); got != ads.AdsTransServerOnCha {
		t.Errorf("trans mode = %d, want AdsTransServerOnCha", got)
	}

	// Answer with result NoError and handle 42.
	respBody := le32(uint32(ads.NoError))
	respBody = append(respBody, le32(42)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, h.InvokeID, 0, len(respBody)), respBody)

	res := <-resCh
	if res.err != nil {
		t.Fatalf("RegisterStateNotification: %v", res.err)
	}
	if res.handle != 42 {
		t.Errorf("handle = %d, want 42", res.handle)
	}

	// A STATE_RUN push fires the handler with the decoded state.
	writeNotificationFrame(t, peer, 42, stateTestFiletime, []byte{byte(ads.STATE_RUN), 0, 0, 0})
	select {
	case info := <-got:
		if info.AdsState != ads.STATE_RUN || info.DeviceState != 0 {
			t.Errorf("info = %+v, want STATE_RUN/0", info)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("state handler was not called")
	}

	// The same state again is a duplicate push: the handler must not fire.
	writeNotificationFrame(t, peer, 42, stateTestFiletime, []byte{byte(ads.STATE_RUN), 0, 0, 0})
	select {
	case info := <-got:
		t.Fatalf("duplicate push fired the handler: %+v", info)
	case <-time.After(150 * time.Millisecond):
	}

	// A changed state (with a device word) fires again.
	writeNotificationFrame(t, peer, 42, stateTestFiletime,
		[]byte{byte(ads.STATE_CONFIG), 0, 0xEF, 0xBE})
	select {
	case info := <-got:
		if info.AdsState != ads.STATE_CONFIG || info.DeviceState != 0xBEEF {
			t.Errorf("info = %+v, want STATE_CONFIG/0xBEEF", info)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("changed state did not fire the handler")
	}

	// A short (malformed) push is dropped without firing the handler.
	writeNotificationFrame(t, peer, 42, stateTestFiletime, []byte{byte(ads.STATE_STOP)})
	select {
	case info := <-got:
		t.Fatalf("short push fired the handler: %+v", info)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestRegisterStateNotificationNilHandler(t *testing.T) {
	c, _ := newPipeClient(t)
	if _, err := c.RegisterStateNotification(nil); err == nil {
		t.Error("nil handler: err = nil, want error")
	}
}

func TestRegisterStateNotificationServerError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.RegisterStateNotification(func(ams.StateInfo) {})
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	h, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, h.InvokeID, 0, 4),
		le32(uint32(ads.DeviceServiceNotSupported)))

	err := <-errCh
	var se *StatusError
	if !errors.As(err, &se) || se.Code != ads.DeviceServiceNotSupported {
		t.Errorf("err = %v, want StatusError{DeviceServiceNotSupported}", err)
	}

	// A failed registration must not leave a handler behind.
	c.notifMu.Lock()
	n := len(c.notifs)
	c.notifMu.Unlock()
	if n != 0 {
		t.Errorf("notifs = %d, want 0", n)
	}
}

func TestParseStateInfo(t *testing.T) {
	info, ok := parseStateInfo([]byte{0x0F, 0x00, 0xEF, 0xBE})
	if !ok || info.AdsState != ads.STATE_CONFIG || info.DeviceState != 0xBEEF {
		t.Errorf("parseStateInfo = %+v, %v, want STATE_CONFIG/0xBEEF, true", info, ok)
	}
	if _, ok := parseStateInfo([]byte{0x05}); ok {
		t.Error("parseStateInfo accepted a short payload")
	}
}
