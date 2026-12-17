package client

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
)

// resurrectNetId must match the NetId in client/settings.json, like the
// external tests' testRouterNetId.
const resurrectNetId = "192.168.1.20.1.1"

func TestResurrectNoAddress(t *testing.T) {
	c := NewClient()
	if _, err := c.Resurrect(); err == nil || !strings.Contains(err.Error(), "no address") {
		t.Errorf("err = %v, want no-address error", err)
	}
}

// TestResurrectReappliesRegistrations drives a full Resurrect over the pipe
// client: device, by-name and state registrations are re-applied, the old
// handles die, and the mapping points at the fresh ones.
func TestResurrectReappliesRegistrations(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type regResult struct {
		h   uint32
		err error
	}

	// Registration 1: a plain device notification on (1000, 5).
	devGot := make(chan DeviceNotification, 4)
	devRes := make(chan regResult, 1)
	go func() {
		h, err := c.AddDeviceNotification(1000, 5, 4, ads.AdsTransServerOnCha, 0, 0,
			func(n DeviceNotification) { devGot <- n })
		devRes <- regResult{h, err}
	}()

	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdAddNotification {
		t.Fatalf("CommandID = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdAddNotification)
	}
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != 1000 {
		t.Errorf("index group = %d, want 1000", got)
	}
	resp := append(le32(uint32(ads.NoError)), le32(100)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)
	if r := <-devRes; r.err != nil || r.h != 100 {
		t.Fatalf("device registration = (%d, %v), want (100, nil)", r.h, r.err)
	}

	// Registration 2: a by-name value notification — INFOBYNAMEEX, then
	// HNDBYNAME, then the notification on the symbol handle.
	byNameGot := make(chan DeviceNotification, 4)
	byNameRes := make(chan regResult, 1)
	go func() {
		h, err := c.AddDeviceNotificationByName("MAIN.nCounter", ads.AdsTransServerOnCha, 0, 0,
			func(n DeviceNotification) { byNameGot <- n })
		byNameRes <- regResult{h, err}
	}()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdReadWrite {
		t.Fatalf("step 1 CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	entry := symbolEntry("MAIN.nCounter", "UDINT", "", 1, 5, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdReadWrite ||
		binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]) != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Fatalf("step 2 = (cmd 0x%04X, group %d), want HNDBYNAME", hdr.CommandID,
			binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]))
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(500)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdAddNotification ||
		binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]) != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Fatalf("step 3 = (cmd 0x%04X, group %d), want VALBYHND notification", hdr.CommandID,
			binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]))
	}
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize+4 : ams.HeaderSize+8]); got != 500 {
		t.Errorf("symbol handle = %d, want 500", got)
	}
	resp = append(le32(uint32(ads.NoError)), le32(200)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)
	if r := <-byNameRes; r.err != nil || r.h != 200 {
		t.Fatalf("by-name registration = (%d, %v), want (200, nil)", r.h, r.err)
	}

	// Registration 3: the state notification (on IndexGroupDeviceData).
	stateRes := make(chan regResult, 1)
	go func() {
		h, err := c.RegisterStateNotification(func(StateInfo) {})
		stateRes <- regResult{h, err}
	}()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdAddNotification ||
		binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]) != uint32(ads.IndexGroupDeviceData) {
		t.Fatalf("state request = (cmd 0x%04X, group %d), want IndexGroupDeviceData notification", hdr.CommandID,
			binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]))
	}
	resp = append(le32(uint32(ads.NoError)), le32(300)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)
	if r := <-stateRes; r.err != nil || r.h != 300 {
		t.Fatalf("state registration = (%d, %v), want (300, nil)", r.h, r.err)
	}

	// Resurrect on the live connection: all three registrations are
	// re-applied (the by-name one re-resolves its symbol handle first).
	// It runs in the background: its requests block on the unbuffered pipe
	// until the test answers them below.
	type resResult struct {
		mapping map[uint32]uint32
		err     error
	}
	resRes := make(chan resResult, 1)
	go func() {
		mapping, err := c.Resurrect()
		resRes <- resResult{mapping, err}
	}()

	// Answer the re-registration frames in whatever order they arrive.
	symbolHandle := uint32(0)
	for i := 0; i < 4; i++ {
		body := readRequestFrame(t, peer)
		hdr, _ = ams.Decode(body[:ams.HeaderSize])
		req := body[ams.HeaderSize:]
		switch hdr.CommandID {
		case ads.CmdAddNotification:
			group := binary.LittleEndian.Uint32(req[0:4])
			var newH uint32
			switch group {
			case 1000:
				if got := binary.LittleEndian.Uint32(req[4:8]); got != 5 {
					t.Errorf("device re-registration offset = %d, want 5", got)
				}
				newH = 101
			case uint32(ads.IndexGroupSymbolValueByHandle):
				if got := binary.LittleEndian.Uint32(req[4:8]); got != symbolHandle {
					t.Errorf("by-name re-registration used symbol handle %d, want %d", got, symbolHandle)
				}
				newH = 201
			case uint32(ads.IndexGroupDeviceData):
				newH = 301
			default:
				t.Errorf("unexpected notification group 0x%X", group)
				continue
			}
			resp := append(le32(uint32(ads.NoError)), le32(newH)...)
			writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)
		case ads.CmdReadWrite:
			if binary.LittleEndian.Uint32(req[0:4]) != uint32(ads.IndexGroupSymbolHandleByName) {
				t.Errorf("unexpected ReadWrite group 0x%X", binary.LittleEndian.Uint32(req[0:4]))
				continue
			}
			symbolHandle = 600
			writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(600)))
		default:
			t.Errorf("unexpected command 0x%04X during resurrect", hdr.CommandID)
		}
	}

	rr := <-resRes
	if rr.err != nil {
		t.Fatalf("resurrect: %v", rr.err)
	}
	mapping := rr.mapping

	want := map[uint32]uint32{100: 101, 200: 201, 300: 301}
	if len(mapping) != len(want) {
		t.Fatalf("mapping = %v, want %v", mapping, want)
	}
	for old, wantH := range want {
		if mapping[old] != wantH {
			t.Errorf("mapping[%d] = %d, want %d", old, mapping[old], wantH)
		}
	}

	// The by-name record keeps its symbol name for a later Resurrect.
	c.notifMu.Lock()
	rec := c.notifs[201]
	c.notifMu.Unlock()
	if rec == nil || rec.symbolName != "MAIN.nCounter" {
		t.Errorf("by-name record = %+v, want symbolName MAIN.nCounter", rec)
	}

	// Samples arrive on the new handles; the old ones are dead.
	writeNotificationFrame(t, peer, 101, stateTestFiletime, []byte{1, 2, 3, 4})
	select {
	case n := <-devGot:
		if n.Handle != 101 {
			t.Errorf("handle = %d, want 101", n.Handle)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sample on the new handle did not arrive")
	}
	writeNotificationFrame(t, peer, 100, stateTestFiletime, []byte{1, 2, 3, 4})
	select {
	case n := <-devGot:
		t.Fatalf("sample on the old handle fired: %+v", n)
	case <-time.After(150 * time.Millisecond):
	}

	// Deleting the new handle removes the record.
	delRes := make(chan error, 1)
	go func() { delRes <- c.DeleteDeviceNotification(101) }()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdDeleteNotification {
		t.Fatalf("CommandID = 0x%04X, want delete notification", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != 101 {
		t.Errorf("deleted handle = %d, want 101", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdDeleteNotification, hdr.InvokeID, 0, 4), le32(uint32(ads.NoError)))
	if err := <-delRes; err != nil {
		t.Fatalf("delete: %v", err)
	}
	c.notifMu.Lock()
	_, ok := c.notifs[101]
	c.notifMu.Unlock()
	if ok {
		t.Error("record survived DeleteDeviceNotification")
	}
}

// TestResurrectPartialFailure covers the error branch: one re-registration
// fails (the by-name symbol is gone), the other subscriptions are still
// re-applied, and the first error is returned. A second phase drives the
// rejected-notification path: the symbol handle re-resolves but the
// registration is refused, so the held symbol handle is released again.
func TestResurrectPartialFailure(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type regResult struct {
		h   uint32
		err error
	}

	// Two plain device notifications, handles 100 and 150.
	for _, g := range []uint32{1000, 2000} {
		res := make(chan regResult, 1)
		go func(g uint32) {
			h, err := c.AddDeviceNotification(g, 0, 4, ads.AdsTransServerOnCha, 0, 0,
				func(n DeviceNotification) {})
			res <- regResult{h, err}
		}(g)
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		want := uint32(100)
		if g == 2000 {
			want = 150
		}
		resp := append(le32(uint32(ads.NoError)), le32(want)...)
		writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)
		if r := <-res; r.err != nil || r.h != want {
			t.Fatalf("registration of group %d = (%d, %v), want (%d, nil)", g, r.h, r.err, want)
		}
	}

	// One by-name registration: INFOBYNAMEEX, HNDBYNAME -> 500, notification -> 200.
	byNameRes := make(chan regResult, 1)
	go func() {
		h, err := c.AddDeviceNotificationByName("MAIN.gone", ads.AdsTransServerOnCha, 0, 0,
			func(n DeviceNotification) {})
		byNameRes <- regResult{h, err}
	}()
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("MAIN.gone", "UDINT", "", 1, 5, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(500)))
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	resp := append(le32(uint32(ads.NoError)), le32(200)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)
	if r := <-byNameRes; r.err != nil || r.h != 200 {
		t.Fatalf("by-name registration = (%d, %v), want (200, nil)", r.h, r.err)
	}

	// Phase 1: resurrect — the two device registrations succeed, the
	// by-name re-resolution fails (the symbol is gone).
	type resResult struct {
		mapping map[uint32]uint32
		err     error
	}
	resRes := make(chan resResult, 1)
	go func() {
		mapping, err := c.Resurrect()
		resRes <- resResult{mapping, err}
	}()
	for i := 0; i < 3; i++ {
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		req := body[ams.HeaderSize:]
		switch hdr.CommandID {
		case ads.CmdAddNotification:
			group := binary.LittleEndian.Uint32(req[0:4])
			newH := uint32(101)
			if group == 2000 {
				newH = 151
			}
			resp := append(le32(uint32(ads.NoError)), le32(newH)...)
			writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)
		case ads.CmdReadWrite:
			// The by-name re-resolution: the symbol is gone.
			writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, uint32(ads.DeviceSymbolNotFound), 0), nil)
		default:
			t.Errorf("unexpected command 0x%04X during resurrect", hdr.CommandID)
		}
	}
	rr := <-resRes
	if rr.err == nil || !strings.Contains(rr.err.Error(), "resurrect") {
		t.Fatalf("err = %v, want resurrect error", rr.err)
	}
	if len(rr.mapping) != 2 || rr.mapping[100] != 101 || rr.mapping[150] != 151 {
		t.Errorf("mapping = %v, want {100:101, 150:151}", rr.mapping)
	}

	// Phase 2: a fresh by-name registration whose re-registration is
	// refused — the held symbol handle must be released again.
	byNameRes = make(chan regResult, 1)
	go func() {
		h, err := c.AddDeviceNotificationByName("MAIN.back", ads.AdsTransServerOnCha, 0, 0,
			func(n DeviceNotification) {})
		byNameRes <- regResult{h, err}
	}()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	entry = symbolEntry("MAIN.back", "UDINT", "", 1, 6, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(501)))
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	resp = append(le32(uint32(ads.NoError)), le32(201)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)
	if r := <-byNameRes; r.err != nil || r.h != 201 {
		t.Fatalf("second by-name registration = (%d, %v), want (201, nil)", r.h, r.err)
	}

	resRes = make(chan resResult, 1)
	go func() {
		mapping, err := c.Resurrect()
		resRes <- resResult{mapping, err}
	}()
	released := false
	// Five frames: the two device re-registrations (both refused), the
	// by-name re-resolution, its refused registration, and the symbol-handle
	// release after the refusal.
	for i := 0; i < 5; i++ {
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		req := body[ams.HeaderSize:]
		switch hdr.CommandID {
		case ads.CmdAddNotification:
			// The notification registration is refused.
			writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, uint32(ads.DeviceNotFound), 0), nil)
		case ads.CmdReadWrite:
			writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(601)))
		case ads.CmdWrite:
			// The held symbol handle is released after the refusal.
			if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolReleaseHandle) {
				t.Errorf("release group = 0x%X, want IndexGroupSymbolReleaseHandle", got)
			}
			if got := binary.LittleEndian.Uint32(req[12:16]); got != 601 {
				t.Errorf("released handle = %d, want 601", got)
			}
			released = true
			writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))
		default:
			t.Errorf("unexpected command 0x%04X during resurrect", hdr.CommandID)
		}
	}
	rr = <-resRes
	if rr.err == nil {
		t.Fatal("err = nil, want error from the refused registration")
	}
	if len(rr.mapping) != 0 {
		t.Errorf("mapping = %v, want empty", rr.mapping)
	}
	if !released {
		t.Error("symbol handle was not released after the refused registration")
	}
}

// TestSymbolStaleRetryExhausted covers the two failure tails of the stale
// retry: the retry is stale again (the handle is invalidated, the error
// returned) and the re-acquisition itself fails (the error is returned).
func TestSymbolStaleRetryExhausted(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	// Symbol A: stale rejection, then the retry is stale again.
	symbolRes := make(chan *Symbol, 1)
	go func() {
		symbol, err := c.NewSymbol("MAIN.a")
		if err != nil {
			t.Errorf("NewSymbol: %v", err)
		}
		symbolRes <- symbol
	}()
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("MAIN.a", "UDINT", "", 1, 5, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
	symbolA := <-symbolRes

	readRes := make(chan error, 1)
	buf := make([]byte, 4)
	go func() { readRes <- symbolA.Read(buf) }()

	// HNDBYNAME -> 11, read -> stale.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(11)))
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 4), le32(uint32(ads.DeviceInvalidOffset)))

	// Retry: HNDBYNAME -> 12, read -> stale again.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(12)))
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 4), le32(uint32(ads.DeviceInvalidOffset)))

	err := <-readRes
	if err == nil {
		t.Fatal("read = nil, want the stale error")
	}
	if !staleHandleErr(err) {
		t.Errorf("err = %v, want a stale-handle error", err)
	}
	if symbolA.handle != 0 {
		t.Errorf("cached handle = %d, want 0 (invalidated)", symbolA.handle)
	}

	// Symbol B: stale rejection, then the re-acquisition fails.
	symbolRes = make(chan *Symbol, 1)
	go func() {
		symbol, err := c.NewSymbol("MAIN.b")
		if err != nil {
			t.Errorf("NewSymbol: %v", err)
		}
		symbolRes <- symbol
	}()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	entry = symbolEntry("MAIN.b", "UDINT", "", 1, 6, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
	symbolB := <-symbolRes

	readRes = make(chan error, 1)
	go func() { readRes <- symbolB.Read(buf) }()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(21)))
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 4), le32(uint32(ads.DeviceInvalidOffset)))

	// Re-acquisition: HNDBYNAME fails outright.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, uint32(ads.DeviceSymbolNotFound), 0), nil)

	err = <-readRes
	if err == nil {
		t.Fatal("read = nil, want the re-acquisition error")
	}
	if symbolB.handle != 0 {
		t.Errorf("cached handle = %d, want 0", symbolB.handle)
	}
}

// TestAddDeviceNotificationByNameHandleError covers the failure tail where
// the symbol info resolves but the handle resolution fails: the error is
// returned and no registration record is left behind.
func TestAddDeviceNotificationByNameHandleError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type handleErrResult struct {
		h   uint32
		err error
	}
	res := make(chan handleErrResult, 1)
	go func() {
		h, err := c.AddDeviceNotificationByName("MAIN.fail", ads.AdsTransServerOnCha, 0, 0,
			func(n DeviceNotification) {})
		res <- handleErrResult{h, err}
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("MAIN.fail", "UDINT", "", 1, 5, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, uint32(ads.DeviceSymbolNotFound), 0), nil)

	r := <-res
	if r.err == nil {
		t.Fatal("err = nil, want the handle-resolution error")
	}
	c.notifMu.Lock()
	n := len(c.notifs)
	c.notifMu.Unlock()
	if n != 0 {
		t.Errorf("notifs = %d records, want 0", n)
	}
}

// startResurrectStack starts a router and an ADS server with the fixed test
// data for the resurrect tests, plus a connected client. The router is
// returned so a test can stop it to drive reconnect failures.
func startResurrectStack(t *testing.T) (*Client, *router.Router) {
	t.Helper()

	logger.GetLogger(t.TempDir(), 7)

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("start router: %v", err)
	}
	t.Cleanup(r.Stop)

	var written uint32
	srv := server.NewServer(25000, "TestServer")
	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		switch {
		case indexGroup == 1000 && indexOffset == 1 && len(buf) >= 2:
			binary.LittleEndian.PutUint16(buf, 42)
			return ads.NoError
		case indexGroup == 1000 && indexOffset == 5 && len(buf) >= 4:
			binary.LittleEndian.PutUint32(buf, written)
			return ads.NoError
		default:
			return ads.DeviceSymbolNotFound
		}
	}
	srv.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1000 && indexOffset == 5 && len(data) >= 4 {
			written = binary.LittleEndian.Uint32(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(srv.Stop)

	c := NewClient()
	c.SetTimeout(3 * time.Second)
	if err := c.Connect(resurrectNetId, 25000); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, r
}

// TestResurrectAfterLinkLoss drops the router connection under a connected
// client, resurrects, and verifies reads and notifications work again.
func TestResurrectAfterLinkLoss(t *testing.T) {
	c, _ := startResurrectStack(t)

	devGot := make(chan DeviceNotification, 4)
	oldDevH, err := c.AddDeviceNotification(1000, 5, 4, ads.AdsTransServerOnCha, 0, 0,
		func(n DeviceNotification) { devGot <- n })
	if err != nil {
		t.Fatalf("add device notification: %v", err)
	}
	stateGot := make(chan StateInfo, 4)
	oldStateH, err := c.RegisterStateNotification(func(info StateInfo) { stateGot <- info })
	if err != nil {
		t.Fatalf("register state notification: %v", err)
	}

	// The notification flows before the link loss.
	if err := c.WriteAny(1000, 5, le32(7)); err != nil {
		t.Fatalf("write: %v", err)
	}
	select {
	case n := <-devGot:
		if n.Handle != oldDevH {
			t.Errorf("handle = %d, want %d", n.Handle, oldDevH)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notification did not arrive before link loss")
	}

	// Link loss: drop the router connection under the client.
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		t.Fatal("no connection to drop")
	}
	conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for c.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if c.IsConnected() {
		t.Fatal("IsConnected = true after link loss")
	}

	// Resurrect re-dials and re-applies the registrations.
	mapping, err := c.Resurrect()
	if err != nil {
		t.Fatalf("resurrect: %v", err)
	}
	newDevH, ok := mapping[oldDevH]
	if !ok || newDevH == 0 {
		t.Fatalf("mapping = %v, want old %d re-registered", mapping, oldDevH)
	}
	if _, ok := mapping[oldStateH]; !ok {
		t.Errorf("state notification missing from mapping %v", mapping)
	}

	// Reads work again.
	buf := make([]byte, 2)
	if err := c.Read(1000, 1, buf); err != nil {
		t.Fatalf("read after resurrect: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 42 {
		t.Errorf("value = %d, want 42", got)
	}

	// Notifications flow again, on the new handle.
	if err := c.WriteAny(1000, 5, le32(9)); err != nil {
		t.Fatalf("write after resurrect: %v", err)
	}
	select {
	case n := <-devGot:
		if n.Handle != newDevH {
			t.Errorf("handle = %d, want new %d", n.Handle, newDevH)
		}
		if got := binary.LittleEndian.Uint32(n.Data); got != 9 {
			t.Errorf("sample = %d, want 9", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notification did not arrive after resurrect")
	}

	// The state notification fires on a changed state after resurrect.
	if err := c.WriteControl(StateInfo{AdsState: ads.STATE_CONFIG}); err != nil {
		t.Fatalf("write control: %v", err)
	}
	select {
	case info := <-stateGot:
		if info.AdsState != ads.STATE_CONFIG {
			t.Errorf("state = %+v, want STATE_CONFIG", info)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("state notification did not fire after resurrect")
	}
}

// TestResurrectReconnectFails checks the reconnect error when the router is
// gone at resurrect time.
func TestResurrectReconnectFails(t *testing.T) {
	c, r := startResurrectStack(t)

	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for c.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// Stop the router so the re-dial has nowhere to go.
	r.Stop()
	if _, err := c.Resurrect(); err == nil || !strings.Contains(err.Error(), "reconnect") {
		t.Errorf("err = %v, want reconnect error", err)
	}
}

// TestSymbolStaleHandleRetry verifies the Symbol self-heals when the server
// rejects its cached handle: the handle is re-acquired and the operation
// retried once.
func TestSymbolStaleHandleRetry(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbolRes := make(chan *Symbol, 1)
	go func() {
		symbol, err := c.NewSymbol("MAIN.nCounter")
		if err != nil {
			t.Errorf("NewSymbol: %v", err)
		}
		symbolRes <- symbol
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdReadWrite {
		t.Fatalf("CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	entry := symbolEntry("MAIN.nCounter", "UDINT", "", 1, 5, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
	symbol := <-symbolRes
	if symbol == nil {
		t.Fatal("no symbol")
	}

	// First attempt: handle 11, then a stale-handle rejection.
	readRes := make(chan error, 1)
	buf := make([]byte, 4)
	go func() { readRes <- symbol.Read(buf) }()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdReadWrite ||
		binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]) != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Fatalf("step 1 = (cmd 0x%04X, group %d), want HNDBYNAME", hdr.CommandID,
			binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]))
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(11)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdRead ||
		binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]) != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Fatalf("step 2 = (cmd 0x%04X, group %d), want VALBYHND read", hdr.CommandID,
			binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]))
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 4), le32(uint32(ads.DeviceInvalidOffset)))

	// Retry: handle 12, then the value arrives.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdReadWrite ||
		binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]) != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Fatalf("step 3 = (cmd 0x%04X, group %d), want HNDBYNAME retry", hdr.CommandID,
			binary.LittleEndian.Uint32(body[ams.HeaderSize:ams.HeaderSize+4]))
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(12)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdRead {
		t.Fatalf("step 4 CommandID = 0x%04X, want Read", hdr.CommandID)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12),
		readBody(0, []byte{0x78, 0x56, 0x34, 0x12}))

	if err := <-readRes; err != nil {
		t.Fatalf("read with stale retry: %v", err)
	}
	if got := binary.LittleEndian.Uint32(buf); got != 0x12345678 {
		t.Errorf("value = 0x%08X, want 0x12345678", got)
	}
	if symbol.handle != 12 {
		t.Errorf("cached handle = %d, want 12", symbol.handle)
	}
}
