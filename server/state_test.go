package server_test

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/server"
)

// statePayload decodes the pushed sample of a state notification and checks
// it carries the given [adsState u16][deviceState u16] value.
func statePayload(t *testing.T, payload []byte, handle uint32, state ads.ADSState, deviceState uint16) {
	t.Helper()
	samples, err := ads.ParseNotificationStream(payload)
	if err != nil {
		t.Fatalf("push is not an official notification stream: %v", err)
	}
	if len(samples) != 1 {
		t.Fatalf("stream carries %d samples, want 1", len(samples))
	}
	if samples[0].Handle != handle {
		t.Errorf("notification handle = %d, want %d", samples[0].Handle, handle)
	}
	want := []byte{byte(state), byte(state >> 8), byte(deviceState), byte(deviceState >> 8)}
	if !bytes.Equal(samples[0].Data, want) {
		t.Errorf("sample = % X, want % X", samples[0].Data, want)
	}
}

// TestStateNotificationOnCha covers the on-change state notification:
// registration snapshots the baseline, SetState/SetDeviceState push the new
// value, unchanged states push nothing, invalid states are ignored.
func TestStateNotificationOnCha(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	_, body := handle(t, srv, notifReq(uint32(ads.IndexGroupDeviceData), 0, 4, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])
	if h == 0 {
		t.Fatal("notification handle = 0, want non-zero")
	}

	// Registration snapshots the baseline and pushes nothing.
	fr.expectNoFrame(t, 150*time.Millisecond)

	// The default state is STATE_RUN; a change pushes the new state.
	srv.SetState(ads.STATE_CONFIG)
	_, payload := parsePushedFrame(t, fr.nextFrame(t))
	statePayload(t, payload, h, ads.STATE_CONFIG, 0)

	// The same state again pushes nothing (on-change semantics).
	srv.SetState(ads.STATE_CONFIG)
	fr.expectNoFrame(t, 150*time.Millisecond)

	// A device-state change pushes state and device word together.
	srv.SetDeviceState(0xBEEF)
	_, payload = parsePushedFrame(t, fr.nextFrame(t))
	statePayload(t, payload, h, ads.STATE_CONFIG, 0xBEEF)

	// States beyond the valid range are ignored.
	srv.SetState(ads.STATE_MAXSTATES)
	fr.expectNoFrame(t, 150*time.Millisecond)
}

// TestStateNotificationWriteControl covers state changes arriving through
// WriteControl: a valid control pushes the new state and device word, an
// invalid one is rejected without pushing, and a state-only control (the
// older 2-byte layout) leaves the device word alone.
func TestStateNotificationWriteControl(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	_, body := handle(t, srv, notifReq(uint32(ads.IndexGroupDeviceData), 0, 4, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])

	// The official 8-byte layout carries state and device word.
	ctrl := make([]byte, 8)
	binary.LittleEndian.PutUint16(ctrl[0:2], uint16(ads.STATE_INIT))
	binary.LittleEndian.PutUint16(ctrl[2:4], 0x1234)
	handle(t, srv, buildReq(ads.CmdWriteControl, 2, ctrl))
	_, payload := parsePushedFrame(t, fr.nextFrame(t))
	statePayload(t, payload, h, ads.STATE_INIT, 0x1234)

	// A 2-byte control changes the state only; the device word survives.
	var short [2]byte
	binary.LittleEndian.PutUint16(short[:], uint16(ads.STATE_STOP))
	handle(t, srv, buildReq(ads.CmdWriteControl, 3, short[:]))
	_, payload = parsePushedFrame(t, fr.nextFrame(t))
	statePayload(t, payload, h, ads.STATE_STOP, 0x1234)

	// An out-of-range control state is rejected and pushes nothing.
	binary.LittleEndian.PutUint16(short[:], 0xFFFF)
	_, body = handle(t, srv, buildReq(ads.CmdWriteControl, 4, short[:]))
	if code := binary.LittleEndian.Uint32(body[0:4]); code != uint32(ads.DeviceInvalidSize) {
		t.Errorf("write control result = 0x%04X, want DeviceInvalidSize", code)
	}
	fr.expectNoFrame(t, 150*time.Millisecond)
}

// TestStateNotificationCycle covers the cycle-mode state notification: the
// server pushes the state periodically, unchanged or not.
func TestStateNotificationCycle(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	// 100 ms cycle time (notifReq converts ms to 100ns ticks).
	_, body := handle(t, srv, notifReq(uint32(ads.IndexGroupDeviceData), 0, 4, ads.AdsTransServerCycle, 0, 100))
	h := binary.LittleEndian.Uint32(body[4:8])

	// The default state is STATE_RUN; every tick pushes it.
	statePayload(t, func() []byte { _, p := parsePushedFrame(t, fr.nextFrame(t)); return p }(), h, ads.STATE_RUN, 0)
	statePayload(t, func() []byte { _, p := parsePushedFrame(t, fr.nextFrame(t)); return p }(), h, ads.STATE_RUN, 0)
}

// TestStateNotificationInvalidSize covers the registration validation: the
// device state data is exactly 4 bytes, so every other length is rejected.
func TestStateNotificationInvalidSize(t *testing.T) {
	fr := newFakeRouter(t)
	srv := startNotifServer(t, fr)

	for _, length := range []uint32{0, 1, 2, 3, 5, 8} {
		_, body := handle(t, srv, notifReq(uint32(ads.IndexGroupDeviceData), 0, length, ads.AdsTransServerOnCha, 0, 0))
		if code := binary.LittleEndian.Uint32(body[0:4]); code != uint32(ads.DeviceInvalidSize) {
			t.Errorf("length %d: result = 0x%04X, want DeviceInvalidSize", length, code)
		}
	}
}

// TestStateNotificationSymbolicServer covers the SymbolicServer: its symbol
// hooks must not intercept state notifications — the state special case goes
// first.
func TestStateNotificationSymbolicServer(t *testing.T) {
	fr := newFakeRouter(t)
	logger.GetLogger(t.TempDir(), 7)

	srv := server.NewSymbolicServer(25000, "StateSymTest")
	srv.SetRouterAddress(fr.addr())
	srv.AddSymbol(server.Symbol{Name: "MAIN.v", IndexGroup: 1, IndexOffset: 1, Size: 2})
	if err := srv.Start(); err != nil {
		t.Fatalf("server start: %v", err)
	}
	t.Cleanup(srv.Stop)

	_, body := handle(t, srv.Server, notifReq(uint32(ads.IndexGroupDeviceData), 0, 4, ads.AdsTransServerOnCha, 0, 0))
	h := binary.LittleEndian.Uint32(body[4:8])

	srv.SetState(ads.STATE_INIT)
	_, payload := parsePushedFrame(t, fr.nextFrame(t))
	statePayload(t, payload, h, ads.STATE_INIT, 0)
}
