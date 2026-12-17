package client

import (
	"encoding/binary"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
)

func TestAccessCapabilitiesDefault(t *testing.T) {
	c := NewClient()
	if got := c.Capabilities(); got != AccessDefault {
		t.Errorf("Capabilities() = %#02X, want %#02X (AccessDefault)", got, AccessDefault)
	}

	c.SetAccessCapabilities(AccessNone | AccessSumCommandWrite)
	if got := c.Capabilities(); got != AccessNone|AccessSumCommandWrite {
		t.Errorf("Capabilities() = %#02X, want %#02X", got, AccessNone|AccessSumCommandWrite)
	}
}

// TestSumReadCapabilityGate checks that without AccessSumCommandRead the
// batch is never attempted: the wire carries individual VALBYHND reads.
func TestSumReadCapabilityGate(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)
	c.SetAccessCapabilities(AccessDefault &^ AccessSumCommandRead)

	symbols := newSumSymbols("MAIN.a", "MAIN.b")
	res := make(chan *SumResult, 1)
	errCh := make(chan error, 1)
	go func() {
		r, err := c.SumRead(symbols...)
		res <- r
		errCh <- err
	}()

	// Two individual reads — no sum request.
	for i, symbol := range symbols {
		body := readRequestFrame(t, peer)
		hdr, err := ams.Decode(body[:ams.HeaderSize])
		if err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if hdr.CommandID != ads.CmdRead {
			t.Fatalf("CommandID = 0x%04X, want Read (the gate must skip the batch)", hdr.CommandID)
		}
		req := body[ams.HeaderSize:]
		if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
			t.Errorf("index group = 0x%X, want VALBYHND", got)
		}
		if got := binary.LittleEndian.Uint32(req[4:8]); got != symbol.handle {
			t.Errorf("index offset = %d, want %d", got, symbol.handle)
		}
		value := []byte{byte(0xA0 + i), byte(0xB0 + i), 0, 0}
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, value))
	}

	if err := <-errCh; err != nil {
		t.Fatalf("SumRead: %v", err)
	}
	r := <-res
	if r.Result != ads.NoError {
		t.Errorf("Result = 0x%04X, want NoError", r.Result)
	}
	for i, want := range []uint32{0xB0A0, 0xB1A1} {
		if r.Data[i] == nil {
			t.Fatalf("Data[%d] = nil, want a value", i)
		}
		if got := binary.LittleEndian.Uint32(r.Data[i]); got != want {
			t.Errorf("Data[%d] = 0x%08X, want 0x%08X", i, got, want)
		}
	}
}

// TestSumWriteCapabilityGate checks that without AccessSumCommandWrite the
// batch is never attempted: the wire carries individual VALBYHND writes.
func TestSumWriteCapabilityGate(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)
	c.SetAccessCapabilities(AccessDefault &^ AccessSumCommandWrite)

	symbols := newSumSymbols("MAIN.a", "MAIN.b")
	values := [][]byte{{1, 0, 0, 0}, {2, 0, 0, 0}}
	res := make(chan *SumResult, 1)
	errCh := make(chan error, 1)
	go func() {
		r, err := c.SumWrite(symbols, values)
		res <- r
		errCh <- err
	}()

	for i, symbol := range symbols {
		body := readRequestFrame(t, peer)
		hdr, err := ams.Decode(body[:ams.HeaderSize])
		if err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if hdr.CommandID != ads.CmdWrite {
			t.Fatalf("CommandID = 0x%04X, want Write (the gate must skip the batch)", hdr.CommandID)
		}
		req := body[ams.HeaderSize:]
		if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
			t.Errorf("index group = 0x%X, want VALBYHND", got)
		}
		if got := binary.LittleEndian.Uint32(req[4:8]); got != symbol.handle {
			t.Errorf("index offset = %d, want %d", got, symbol.handle)
		}
		if got := binary.LittleEndian.Uint32(req[12:16]); got != uint32(values[i][0]) {
			t.Errorf("written value = %d, want %d", got, values[i][0])
		}
		writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))
	}

	if err := <-errCh; err != nil {
		t.Fatalf("SumWrite: %v", err)
	}
	r := <-res
	if r.Result != ads.NoError {
		t.Errorf("Result = 0x%04X, want NoError", r.Result)
	}
}

// TestSumReadMapCapabilityGate checks that the map form inherits the gate.
func TestSumReadMapCapabilityGate(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)
	c.SetAccessCapabilities(AccessNone) // no sum paths at all

	symbols := map[string]*Symbol{"a": newSumSymbols("MAIN.a")[0]}
	res := make(chan map[string]SumEntryResult, 1)
	errCh := make(chan error, 1)
	go func() {
		r, err := c.SumReadMap(symbols)
		res <- r
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdRead {
		t.Fatalf("CommandID = 0x%04X, want Read (the gate must skip the batch)", hdr.CommandID)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{7, 0, 0, 0}))

	if err := <-errCh; err != nil {
		t.Fatalf("SumReadMap: %v", err)
	}
	r := <-res
	entry, ok := r["a"]
	if !ok {
		t.Fatalf("result = %v, want an entry for key 'a'", r)
	}
	if entry.Err != ads.NoError || entry.Data == nil {
		t.Errorf("entry = %+v, want NoError with data", entry)
	}
}
