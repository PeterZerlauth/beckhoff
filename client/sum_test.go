package client

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
)

// newSumSymbols builds symbols with pre-cached handles so the tests drive
// the batch path without name resolution round trips.
func newSumSymbols(names ...string) []*Symbol {
	symbols := make([]*Symbol, len(names))
	for i, n := range names {
		symbols[i] = &Symbol{
			info:   SymbolInfo{Name: n, Size: 4},
			handle: uint32(10 + i),
		}
	}
	return symbols
}

// sumReq decodes a sum request payload: the ReadWrite frame after the AMS
// header carries group/offset/readLen/writeLen plus the write data.
type sumReq struct {
	group    uint32
	count    uint32
	readLen  uint32
	writeLen uint32
	write    []byte
}

func parseSumReq(t *testing.T, body []byte) sumReq {
	t.Helper()
	req := body[ams.HeaderSize:]
	if len(req) < 16 {
		t.Fatalf("sum request payload too short (%d bytes)", len(req))
	}
	return sumReq{
		group:    binary.LittleEndian.Uint32(req[0:4]),
		count:    binary.LittleEndian.Uint32(req[4:8]),
		readLen:  binary.LittleEndian.Uint32(req[8:12]),
		writeLen: binary.LittleEndian.Uint32(req[12:16]),
		write:    req[16:],
	}
}

func TestSumReadRequestAndResult(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbols := newSumSymbols("MAIN.a", "MAIN.b")
	symbols[1].info.Size = 2 // a 2-byte symbol

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumRead(symbols...)
		errCh <- result{res, err}
	}()

	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdReadWrite {
		t.Errorf("CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	r := parseSumReq(t, body)
	if r.group != ads.IgrpSumRead {
		t.Errorf("indexGroup = 0x%04X, want SUMUP_READ", r.group)
	}
	if r.count != 2 {
		t.Errorf("indexOffset = %d, want 2 entries", r.count)
	}
	// Response: 2 result codes + a 4-byte + a 2-byte data block.
	if r.readLen != 4*2+4+2 {
		t.Errorf("readLen = %d, want %d", r.readLen, 4*2+4+2)
	}
	wantWrite := []byte{
		0x05, 0xF0, 0x00, 0x00, 0x0A, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00,
		0x05, 0xF0, 0x00, 0x00, 0x0B, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
	}
	if len(r.write) != len(wantWrite) {
		t.Fatalf("write payload = %d bytes, want %d", len(r.write), len(wantWrite))
	}
	for i := range wantWrite {
		if r.write[i] != wantWrite[i] {
			t.Fatalf("write payload = % X, want % X", r.write, wantWrite)
		}
	}

	// Respond: entry 0 reads 0x11223344, entry 1 fails with
	// DeviceSymbolNotFound (its data slot stays empty).
	payload := []byte{
		0x00, 0x00, 0x00, 0x00, // entry 0: NoError
		0x10, 0x07, 0x00, 0x00, // entry 1: DeviceSymbolNotFound
		0x44, 0x33, 0x22, 0x11, // entry 0 data
		0x05, 0x06, // entry 1 data slot (ignored on failure)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8+len(payload)), readBody(0, payload))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumRead: %v", res.err)
	}
	if res.res.Result != ads.DeviceSymbolNotFound {
		t.Errorf("Result = 0x%04X, want DeviceSymbolNotFound", res.res.Result)
	}
	if res.res.Errors[0] != ads.NoError || res.res.Errors[1] != ads.DeviceSymbolNotFound {
		t.Errorf("Errors = 0x%04X / 0x%04X", res.res.Errors[0], res.res.Errors[1])
	}
	if got := res.res.Data[0]; len(got) != 4 || got[0] != 0x44 || got[3] != 0x11 {
		t.Errorf("Data[0] = % X, want 44 33 22 11", got)
	}
	if res.res.Data[1] != nil {
		t.Errorf("Data[1] = % X, want nil for the failed entry", res.res.Data[1])
	}
}

func TestSumReadFallbackOnRejection(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbols := newSumSymbols("MAIN.a", "MAIN.b")

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumRead(symbols...)
		errCh <- result{res, err}
	}()

	// The server rejects the sum command with DeviceServiceNotSupported.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceServiceNotSupported), nil))

	// Fallback: two individual reads on ADSIGRP_SYM_VALBYHND.
	for i, symbol := range symbols {
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		if hdr.CommandID != ads.CmdRead {
			t.Errorf("fallback request %d: CommandID = 0x%04X, want Read", i, hdr.CommandID)
		}
		req := body[ams.HeaderSize:]
		if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
			t.Errorf("fallback request %d: indexGroup = 0x%04X, want VALBYHND", i, got)
		}
		if got := binary.LittleEndian.Uint32(req[4:8]); got != symbol.handle {
			t.Errorf("fallback request %d: indexOffset = %d, want handle %d", i, got, symbol.handle)
		}
		value := le32(uint32(1000 + i))
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(value)), readBody(0, value))
	}

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumRead: %v", res.err)
	}
	if res.res.Result != ads.NoError {
		t.Errorf("Result = 0x%04X, want NoError", res.res.Result)
	}
	for i := range symbols {
		got := res.res.Data[i]
		want := uint32(1000 + i)
		if len(got) != 4 || binary.LittleEndian.Uint32(got) != want {
			t.Errorf("Data[%d] = % X, want %d", i, got, want)
		}
	}
}

func TestSumReadNoFallbackOnOtherErrors(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbols := newSumSymbols("MAIN.a")

	errCh := make(chan error, 1)
	go func() {
		_, err := c.SumRead(symbols...)
		errCh <- err
	}()

	// DeviceInvalidOffset is not a sum-command rejection: the batch failed.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceInvalidOffset), nil))

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) {
		t.Fatalf("err = %v, want *StatusError", err)
	}
	if se.Code != ads.DeviceInvalidOffset {
		t.Errorf("code = 0x%04X, want DeviceInvalidOffset", se.Code)
	}
}

func TestSumWriteRequestAndResult(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbols := newSumSymbols("MAIN.a", "MAIN.b")
	values := [][]byte{{1, 2, 3, 4}, {9}}
	symbols[1].info.Size = 1

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumWrite(symbols, values)
		errCh <- result{res, err}
	}()

	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	r := parseSumReq(t, body)
	if hdr.CommandID != ads.CmdReadWrite {
		t.Errorf("CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	if r.group != ads.IgrpSumWrite {
		t.Errorf("indexGroup = 0x%04X, want SUMUP_WRITE", r.group)
	}
	if r.count != 2 {
		t.Errorf("indexOffset = %d, want 2 entries", r.count)
	}
	// Headers first, then the concatenated data blocks.
	wantWrite := []byte{
		0x05, 0xF0, 0x00, 0x00, 0x0A, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00,
		0x05, 0xF0, 0x00, 0x00, 0x0B, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x02, 0x03, 0x04, 0x09,
	}
	if len(r.write) != len(wantWrite) {
		t.Fatalf("write payload = % X, want % X", r.write, wantWrite)
	}
	for i := range wantWrite {
		if r.write[i] != wantWrite[i] {
			t.Fatalf("write payload = % X, want % X", r.write, wantWrite)
		}
	}

	// The sum-write response carries the result codes only: entry 0
	// succeeded, entry 1 failed. Per-entry codes are data — the overall
	// response error stays NoError, so no fallback happens.
	codes := []byte{0x00, 0x00, 0x00, 0x00, 0x0B, 0x00, 0x00, 0x00}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8+len(codes)), readBody(0, codes))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumWrite: %v", res.err)
	}
	if res.res.Result != ads.UnknownAmsCommand {
		t.Errorf("Result = 0x%04X, want UnknownAmsCommand", res.res.Result)
	}
	if res.res.Errors[0] != ads.NoError || res.res.Errors[1] != ads.UnknownAmsCommand {
		t.Errorf("Errors = 0x%04X / 0x%04X", res.res.Errors[0], res.res.Errors[1])
	}
}

func TestSumWriteCountMismatch(t *testing.T) {
	c, _ := newPipeClient(t)
	_, err := c.SumWrite(newSumSymbols("MAIN.a"), [][]byte{{1}, {2}})
	if err == nil {
		t.Fatal("SumWrite accepted mismatched symbol/value counts")
	}
}

func TestSumChunking(t *testing.T) {
	old := sumChunkLimit
	sumChunkLimit = 24
	t.Cleanup(func() { sumChunkLimit = old })

	c, peer := newPipeClient(t)
	startReader(c)

	// Three 4-byte symbols: the request limit (12 bytes per header) splits
	// the batch into 2 + 1 entries.
	symbols := newSumSymbols("MAIN.a", "MAIN.b", "MAIN.c")

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumRead(symbols...)
		errCh <- result{res, err}
	}()

	// First chunk: 2 entries (request headers 24 bytes = the limit).
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	r := parseSumReq(t, body)
	if r.count != 2 {
		t.Errorf("first chunk count = %d, want 2", r.count)
	}
	payload := make([]byte, 4*2+8) // NoError codes + two 4-byte blocks
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8+len(payload)), readBody(0, payload))

	// Second chunk: 1 entry.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	r = parseSumReq(t, body)
	if r.count != 1 {
		t.Errorf("second chunk count = %d, want 1", r.count)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8+8), readBody(0, make([]byte, 8)))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumRead: %v", res.err)
	}
	if res.res.Result != ads.NoError {
		t.Errorf("Result = 0x%04X, want NoError", res.res.Result)
	}
	if len(res.res.Data) != 3 {
		t.Fatalf("Data has %d entries, want 3", len(res.res.Data))
	}
}

func TestSumReadEmpty(t *testing.T) {
	c, _ := newPipeClient(t)
	res, err := c.SumRead()
	if err != nil {
		t.Fatalf("SumRead(): %v", err)
	}
	if res.Result != ads.NoError || len(res.Errors) != 0 {
		t.Errorf("result = %+v, want an empty success", res)
	}
}

func TestSumReadMap(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	a := &Symbol{info: SymbolInfo{Name: "MAIN.a", Size: 2}, handle: 10}
	b := &Symbol{info: SymbolInfo{Name: "MAIN.b", Size: 4}, handle: 11}
	// The sorted keys put alpha (2 bytes) before beta (4 bytes).
	symbols := map[string]*Symbol{"beta": b, "alpha": a}

	type result struct {
		res map[string]SumEntryResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumReadMap(symbols)
		errCh <- result{res, err}
	}()

	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	r := parseSumReq(t, body)
	if r.group != ads.IgrpSumRead || r.count != 2 || r.readLen != 4*2+2+4 {
		t.Errorf("request = group 0x%04X count %d readLen %d, want SUMUP_READ/2/14", r.group, r.count, r.readLen)
	}
	wantWrite := []byte{
		0x05, 0xF0, 0x00, 0x00, 0x0A, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
		0x05, 0xF0, 0x00, 0x00, 0x0B, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00,
	}
	if !bytes.Equal(r.write, wantWrite) {
		t.Errorf("write payload = % X, want % X", r.write, wantWrite)
	}

	// alpha succeeds, beta fails with DeviceSymbolNotFound.
	payload := []byte{
		0x00, 0x00, 0x00, 0x00, 0x10, 0x07, 0x00, 0x00,
		0x01, 0x02,
		0x03, 0x04, 0x05, 0x06,
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8+len(payload)), readBody(0, payload))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumReadMap: %v", res.err)
	}
	if res.res["alpha"].Err != ads.NoError || !bytes.Equal(res.res["alpha"].Data, []byte{1, 2}) {
		t.Errorf("alpha = %+v, want NoError + data 01 02", res.res["alpha"])
	}
	if res.res["beta"].Err != ads.DeviceSymbolNotFound || res.res["beta"].Data != nil {
		t.Errorf("beta = %+v, want DeviceSymbolNotFound + nil data", res.res["beta"])
	}
}

func TestSumWriteMap(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	a := &Symbol{info: SymbolInfo{Name: "MAIN.a", Size: 2}, handle: 10}
	b := &Symbol{info: SymbolInfo{Name: "MAIN.b", Size: 4}, handle: 11}
	symbols := map[string]*Symbol{"beta": b, "alpha": a}
	values := map[string][]byte{"alpha": {1, 2}, "beta": {3, 4, 5, 6}}

	errCh := make(chan map[string]SumEntryResult, 1)
	go func() {
		res, _ := c.SumWriteMap(symbols, values)
		errCh <- res
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	r := parseSumReq(t, body)
	if r.group != ads.IgrpSumWrite {
		t.Errorf("indexGroup = 0x%04X, want SUMUP_WRITE", r.group)
	}
	// Sorted keys: alpha's block precedes beta's.
	wantWrite := []byte{
		0x05, 0xF0, 0x00, 0x00, 0x0A, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
		0x05, 0xF0, 0x00, 0x00, 0x0B, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00,
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06,
	}
	if !bytes.Equal(r.write, wantWrite) {
		t.Errorf("write payload = % X, want % X", r.write, wantWrite)
	}

	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8+8), readBody(0, make([]byte, 8)))

	res := <-errCh
	if res["alpha"].Err != ads.NoError || res["beta"].Err != ads.NoError {
		t.Errorf("results = %+v / %+v, want both NoError", res["alpha"], res["beta"])
	}
}

func TestSumMapErrors(t *testing.T) {
	c, _ := newPipeClient(t)

	// A nil symbol is rejected before any request.
	if _, err := c.SumReadMap(map[string]*Symbol{"x": nil}); err == nil {
		t.Error("SumReadMap accepted a nil symbol")
	}

	// A symbol without a value is rejected before any request.
	symbol := &Symbol{info: SymbolInfo{Name: "MAIN.a", Size: 2}, handle: 10}
	if _, err := c.SumWriteMap(map[string]*Symbol{"a": symbol}, nil); err == nil {
		t.Error("SumWriteMap accepted a missing value")
	}

	// A nil symbol in the write map is rejected too.
	if _, err := c.SumWriteMap(map[string]*Symbol{"a": nil}, map[string][]byte{"a": {1}}); err == nil {
		t.Error("SumWriteMap accepted a nil symbol")
	}

	// Empty maps are no-ops.
	res, err := c.SumReadMap(map[string]*Symbol{})
	if err != nil || len(res) != 0 {
		t.Errorf("SumReadMap(empty) = %v, %v, want empty, nil", res, err)
	}
	res, err = c.SumWriteMap(map[string]*Symbol{}, nil)
	if err != nil || len(res) != 0 {
		t.Errorf("SumWriteMap(empty) = %v, %v, want empty, nil", res, err)
	}
}

// TestSumHandleResolutionError covers the handle-resolution failure path:
// a symbol without a cached handle resolves through HNDBYNAME, and a
// failed resolution aborts the whole batch.
func TestSumHandleResolutionError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	// The symbol carries no cached handle: the batch must resolve it
	// through the client first.
	uncached := &Symbol{c: c, info: SymbolInfo{Name: "MAIN.a", Size: 4}}

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumRead(uncached)
		errCh <- result{res, err}
	}()

	// The batch first resolves the name to a handle; that fails.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	res := <-errCh
	if res.err == nil {
		t.Fatal("SumRead accepted an unresolvable symbol")
	}
	if res.res != nil {
		t.Errorf("SumRead returned a result with an error: %+v", res.res)
	}

	// The write batch fails the same way.
	uncached2 := &Symbol{c: c, info: SymbolInfo{Name: "MAIN.b", Size: 4}}
	errCh2 := make(chan error, 1)
	go func() {
		_, err := c.SumWrite([]*Symbol{uncached2}, [][]byte{{1, 2, 3, 4}})
		errCh2 <- err
	}()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))
	if err := <-errCh2; err == nil {
		t.Error("SumWrite accepted an unresolvable symbol")
	}
}

func TestSumWriteEmpty(t *testing.T) {
	c, _ := newPipeClient(t)
	res, err := c.SumWrite([]*Symbol{}, [][]byte{})
	if err != nil {
		t.Fatalf("SumWrite(empty): %v", err)
	}
	if res.Result != ads.NoError || len(res.Errors) != 0 {
		t.Errorf("result = %+v, want an empty success", res)
	}
}

func TestSumWriteChunking(t *testing.T) {
	old := sumChunkLimit
	sumChunkLimit = 24
	t.Cleanup(func() { sumChunkLimit = old })

	c, peer := newPipeClient(t)
	startReader(c)

	// Two 4-byte symbols: the request limit (12 bytes per header plus the
	// data) splits the batch into 1 + 1 entries.
	symbols := newSumSymbols("MAIN.a", "MAIN.b")
	values := [][]byte{{1, 2, 3, 4}, {5, 6, 7, 8}}

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumWrite(symbols, values)
		errCh <- result{res, err}
	}()

	for i, wantCount := range []uint32{1, 1} {
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		r := parseSumReq(t, body)
		if r.group != ads.IgrpSumWrite {
			t.Errorf("chunk %d: indexGroup = 0x%04X, want SUMUP_WRITE", i, r.group)
		}
		if r.count != wantCount {
			t.Errorf("chunk %d: count = %d, want %d", i, r.count, wantCount)
		}
		writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8+4),
			readBody(0, make([]byte, 4)))
	}

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumWrite: %v", res.err)
	}
	if res.res.Result != ads.NoError {
		t.Errorf("Result = 0x%04X, want NoError", res.res.Result)
	}
}

// TestSumWriteNoFallbackOnOtherErrors covers the batch failure path that
// must not fall back: a non-rejection status error aborts the whole write.
func TestSumWriteNoFallbackOnOtherErrors(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbols := newSumSymbols("MAIN.a")

	errCh := make(chan error, 1)
	go func() {
		_, err := c.SumWrite(symbols, [][]byte{{1, 2, 3, 4}})
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceInvalidOffset), nil))

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) {
		t.Fatalf("err = %v, want *StatusError", err)
	}
	if se.Code != ads.DeviceInvalidOffset {
		t.Errorf("code = 0x%04X, want DeviceInvalidOffset", se.Code)
	}
}

// TestSumReadFallbackEntryError covers the per-entry failure inside the
// read fallback: a discrete read that fails with a status code lands in
// the result instead of aborting the batch.
func TestSumReadFallbackEntryError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbols := newSumSymbols("MAIN.a", "MAIN.b")

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumRead(symbols...)
		errCh <- result{res, err}
	}()

	// The server rejects the sum command.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceServiceNotSupported), nil))

	// The first discrete read fails with a status code.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceInvalidAccess), nil))

	// The second succeeds.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	value := le32(77)
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(value)), readBody(0, value))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumRead: %v", res.err)
	}
	if res.res.Errors[0] != ads.DeviceInvalidAccess {
		t.Errorf("Errors[0] = 0x%04X, want DeviceInvalidAccess", res.res.Errors[0])
	}
	if res.res.Errors[1] != ads.NoError || binary.LittleEndian.Uint32(res.res.Data[1]) != 77 {
		t.Errorf("entry 1 = 0x%04X / % X, want NoError / 77", res.res.Errors[1], res.res.Data[1])
	}
	if res.res.Result != ads.DeviceInvalidAccess {
		t.Errorf("Result = 0x%04X, want DeviceInvalidAccess", res.res.Result)
	}
}

// TestSumWriteFallbackEntryError covers the per-entry failure inside the
// write fallback: a discrete write that fails with a status code lands in
// the result instead of aborting the batch.
func TestSumWriteFallbackEntryError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbols := newSumSymbols("MAIN.a", "MAIN.b")

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumWrite(symbols, [][]byte{{1, 2, 3, 4}, {5, 6, 7, 8}})
		errCh <- result{res, err}
	}()

	// The server rejects the sum command.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceServiceNotSupported), nil))

	// The first discrete write fails with a status code.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdWrite {
		t.Errorf("fallback request 0: CommandID = 0x%04X, want Write", hdr.CommandID)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceInvalidAccess), nil))

	// The second succeeds.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 8), readBody(0, nil))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumWrite: %v", res.err)
	}
	if res.res.Errors[0] != ads.DeviceInvalidAccess {
		t.Errorf("Errors[0] = 0x%04X, want DeviceInvalidAccess", res.res.Errors[0])
	}
	if res.res.Errors[1] != ads.NoError {
		t.Errorf("Errors[1] = 0x%04X, want NoError", res.res.Errors[1])
	}
}

// TestSumFallbackTransportError covers the abort path of both fallbacks:
// a discrete sub-command that fails below the status level (here: the link
// drops) aborts the batch instead of producing per-entry results.
func TestSumFallbackTransportError(t *testing.T) {
	// Read fallback.
	c, peer := newPipeClient(t)
	startReader(c)
	errCh := make(chan error, 1)
	go func() {
		_, err := c.SumRead(newSumSymbols("MAIN.a")...)
		errCh <- err
	}()
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceServiceNotSupported), nil))
	peer.Close() // the discrete read can no longer reach a server
	err := <-errCh
	var se *StatusError
	if asStatusError(err, &se) {
		t.Errorf("read fallback err = %v, want a transport error", err)
	}

	// Write fallback.
	c2, peer2 := newPipeClient(t)
	startReader(c2)
	errCh2 := make(chan error, 1)
	go func() {
		_, err := c2.SumWrite(newSumSymbols("MAIN.b"), [][]byte{{1, 2, 3, 4}})
		errCh2 <- err
	}()
	body = readRequestFrame(t, peer2)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer2, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceServiceNotSupported), nil))
	peer2.Close()
	err = <-errCh2
	if asStatusError(err, &se) {
		t.Errorf("write fallback err = %v, want a transport error", err)
	}
}

// TestSumReadBitSymbol covers the bit-symbol convention in a batch: a size
// of 0 travels as a one-byte entry.
func TestSumReadBitSymbol(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	bit := &Symbol{info: SymbolInfo{Name: "MAIN.flag", Size: 0}, handle: 10}

	type result struct {
		res *SumResult
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		res, err := c.SumRead(bit)
		errCh <- result{res, err}
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	r := parseSumReq(t, body)
	if r.count != 1 || r.readLen != 4+1 {
		t.Errorf("request = count %d readLen %d, want 1/5", r.count, r.readLen)
	}
	// The entry header carries the one-byte size.
	if got := binary.LittleEndian.Uint32(r.write[8:12]); got != 1 {
		t.Errorf("entry length = %d, want 1", got)
	}

	payload := []byte{0x00, 0x00, 0x00, 0x00, 0xFF} // NoError + one data byte
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8+len(payload)), readBody(0, payload))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SumRead: %v", res.err)
	}
	if len(res.res.Data[0]) != 1 || res.res.Data[0][0] != 0xFF {
		t.Errorf("Data[0] = % X, want FF", res.res.Data[0])
	}
}

// TestSumMapBatchErrors covers the map forms propagating a batch-level
// failure (a non-rejection status error aborts SumRead/SumWrite).
func TestSumMapBatchErrors(t *testing.T) {
	// Read map.
	c, peer := newPipeClient(t)
	startReader(c)
	errCh := make(chan error, 1)
	go func() {
		_, err := c.SumReadMap(map[string]*Symbol{"a": {info: SymbolInfo{Name: "MAIN.a", Size: 4}, handle: 10}})
		errCh <- err
	}()
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceInvalidOffset), nil))
	if err := <-errCh; err == nil {
		t.Error("SumReadMap swallowed a batch error")
	}

	// Write map.
	c2, peer2 := newPipeClient(t)
	startReader(c2)
	errCh2 := make(chan error, 1)
	go func() {
		symbol := &Symbol{info: SymbolInfo{Name: "MAIN.a", Size: 4}, handle: 10}
		_, err := c2.SumWriteMap(map[string]*Symbol{"a": symbol}, map[string][]byte{"a": {1, 2, 3, 4}})
		errCh2 <- err
	}()
	body = readRequestFrame(t, peer2)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer2, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceInvalidOffset), nil))
	if err := <-errCh2; err == nil {
		t.Error("SumWriteMap swallowed a batch error")
	}
}

func TestSumRejectedNonStatus(t *testing.T) {
	// A non-status error never triggers the fallback.
	if sumRejected(errors.New("boom")) {
		t.Error("sumRejected accepted a plain error")
	}
}
