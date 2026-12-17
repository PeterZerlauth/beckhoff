package client

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// readBody assembles a read-style response body: err(4) + length(4) + data.
func readBody(errCode uint32, data []byte) []byte {
	body := make([]byte, 8+len(data))
	binary.LittleEndian.PutUint32(body[0:4], errCode)
	binary.LittleEndian.PutUint32(body[4:8], uint32(len(data)))
	copy(body[8:], data)
	return body
}

// writeBody assembles a write-style response body: err(4).
func writeBody(errCode uint32) []byte {
	return le32(errCode)
}

// symbolEntry builds an AdsSymbolEntry byte slice for a test response, using
// the shared symbol codec.
func symbolEntry(name, typ, comment string, group, offset, size uint32, dt ads.DataType, flags uint32) []byte {
	return symbol.BuildEntry(&symbol.Symbol{
		Name:        name,
		Type:        typ,
		Comment:     comment,
		IndexGroup:  group,
		IndexOffset: offset,
		Size:        size,
		DataType:    dt,
		Flags:       flags,
	})
}

func TestSymbolHandleByNameRequest(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type result struct {
		h   uint32
		err error
	}
	errCh := make(chan result, 1)
	go func() {
		h, err := c.SymbolHandleByName("MAIN.nCounter")
		errCh <- result{h, err}
	}()

	// Verify the ReadWrite request: group HNDBYNAME, offset 0, readLen 4,
	// write data = NUL-terminated name.
	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdReadWrite {
		t.Errorf("CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Errorf("indexGroup = 0x%04X, want HNDBYNAME", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 0 {
		t.Errorf("indexOffset = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4 {
		t.Errorf("readLen = %d, want 4", got)
	}
	if got := string(req[16:]); got != "MAIN.nCounter\x00" {
		t.Errorf("write data = %q, want NUL-terminated name", got)
	}

	// Respond with handle 42.
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(42)))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SymbolHandleByName: %v", res.err)
	}
	if res.h != 42 {
		t.Errorf("handle = %d, want 42", res.h)
	}
}

func TestSymbolHandleByNameServerError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.SymbolHandleByName("MAIN.missing")
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8), readBody(uint32(ads.DeviceSymbolNotFound), nil))

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) {
		t.Fatalf("err = %v, want *StatusError", err)
	}
	if se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("code = 0x%04X, want DeviceSymbolNotFound", se.Code)
	}
}

func TestSymbolInfoByNameRequest(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type result struct {
		info *SymbolInfo
		err  error
	}
	errCh := make(chan result, 1)
	go func() {
		info, err := c.SymbolInfoByName("MAIN.greeting")
		errCh <- result{info, err}
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolInfoByNameEx) {
		t.Errorf("indexGroup = 0x%04X, want INFOBYNAMEEX", got)
	}
	// The official client starts with a 4 KiB read buffer; match it.
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4096 {
		t.Errorf("read length = %d, want 4096", got)
	}
	if got := string(req[16:]); got != "MAIN.greeting\x00" {
		t.Errorf("write data = %q, want NUL-terminated name", got)
	}

	entry := symbolEntry("MAIN.greeting", "STRING", "a test string", 1000, 6, 16, ads.DtString, ads.SymbolFlagReadOnly)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SymbolInfoByName: %v", res.err)
	}
	info := res.info
	if info.Name != "MAIN.greeting" || info.Type != "STRING" || info.Comment != "a test string" {
		t.Errorf("info = %+v, want name/type/comment mismatch", info)
	}
	if info.IndexGroup != 1000 || info.IndexOffset != 6 || info.Size != 16 {
		t.Errorf("addr = (%d,%d) size %d, want (1000,6) size 16", info.IndexGroup, info.IndexOffset, info.Size)
	}
	if info.DataType != ads.DtString || info.Flags != ads.SymbolFlagReadOnly {
		t.Errorf("dataType = %d, flags = %d, want DtString/ReadOnly", info.DataType, info.Flags)
	}
}

// TestSymbolInfoByNameInvalidSizeRetry verifies the INFOBYNAMEEX read
// strategy: start with a 4 KiB read length; on DeviceInvalidSize (0x0705)
// grow ×15 and retry, up to three attempts.
func TestSymbolInfoByNameInvalidSizeRetry(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type result struct {
		info *SymbolInfo
		err  error
	}
	errCh := make(chan result, 1)
	go func() {
		info, err := c.SymbolInfoByName("MAIN.greeting")
		errCh <- result{info, err}
	}()

	// Attempt 1: 4 KiB read length rejected with DeviceInvalidSize.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4096 {
		t.Errorf("attempt 1 read length = %d, want 4096", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceInvalidSize), nil))

	// Attempt 2: buffer grown ×15 to 61440, rejected again.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 61440 {
		t.Errorf("attempt 2 read length = %d, want 61440 (4096×15)", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceInvalidSize), nil))

	// Attempt 3: buffer grown again to 921600, accepted.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 921600 {
		t.Errorf("attempt 3 read length = %d, want 921600 (61440×15)", got)
	}
	entry := symbolEntry("MAIN.greeting", "STRING", "", 1000, 6, 16, ads.DtString, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	res := <-errCh
	if res.err != nil {
		t.Fatalf("SymbolInfoByName: %v", res.err)
	}
	if res.info == nil || res.info.Name != "MAIN.greeting" {
		t.Errorf("info = %+v, want name MAIN.greeting", res.info)
	}
}

// TestSymbolInfoByNameInvalidSizeExhausted verifies that three
// DeviceInvalidSize responses surface the error (the official strategy caps
// at three attempts) and that no fourth request is issued.
func TestSymbolInfoByNameInvalidSizeExhausted(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() { _, err := c.SymbolInfoByName("MAIN.x"); errCh <- err }()

	for i, wantLen := range []uint32{4096, 61440, 921600} {
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		req := body[ams.HeaderSize:]
		if got := binary.LittleEndian.Uint32(req[8:12]); got != wantLen {
			t.Errorf("attempt %d read length = %d, want %d", i+1, got, wantLen)
		}
		writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
			readBody(uint32(ads.DeviceInvalidSize), nil))
	}

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) {
		t.Fatalf("err = %v, want *StatusError", err)
	}
	if se.Code != ads.DeviceInvalidSize {
		t.Errorf("code = 0x%04X, want DeviceInvalidSize", se.Code)
	}

	// No fourth attempt: a client that kept retrying would block on its
	// next write instead of returning the error.
	_ = peer.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var extra [1]byte
	if _, err := peer.Read(extra[:]); err == nil {
		t.Error("unexpected fourth request after retry cap")
	}
}

// TestSymbolInfoByNameNoRetryOnOtherErrors verifies that errors other than
// DeviceInvalidSize are surfaced immediately without a retry.
func TestSymbolInfoByNameNoRetryOnOtherErrors(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() { _, err := c.SymbolInfoByName("MAIN.missing"); errCh <- err }()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) {
		t.Fatalf("err = %v, want *StatusError", err)
	}
	if se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("code = 0x%04X, want DeviceSymbolNotFound", se.Code)
	}
}

func TestReadByNameFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	buf := make([]byte, 2)
	errCh := make(chan error, 1)
	go func() { errCh <- c.ReadByName("MAIN.value", buf) }()

	// Step 1: HNDBYNAME -> handle 7.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Fatalf("step 1 group = 0x%04X, want HNDBYNAME", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))

	// Step 2: VALBYHND read at handle 7.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdRead {
		t.Errorf("step 2 CommandID = 0x%04X, want Read", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("step 2 group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 7 {
		t.Errorf("step 2 offset = %d, want handle 7", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 10), readBody(0, []byte{0x2A, 0x00}))

	if err := <-errCh; err != nil {
		t.Fatalf("ReadByName: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 42 {
		t.Errorf("value = %d, want 42", got)
	}

	// The handle stays cached: a second read goes straight to VALBYHND
	// with the same handle — no HNDBYNAME, no RELEASEHND.
	errCh2 := make(chan error, 1)
	buf2 := make([]byte, 2)
	go func() { errCh2 <- c.ReadByName("MAIN.value", buf2) }()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdRead {
		t.Errorf("second read CommandID = 0x%04X, want Read", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("second read group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 7 {
		t.Errorf("second read offset = %d, want cached handle 7", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 10), readBody(0, []byte{0x2B, 0x00}))

	if err := <-errCh2; err != nil {
		t.Fatalf("second ReadByName: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf2); got != 43 {
		t.Errorf("second value = %d, want 43", got)
	}
}

func TestWriteByNameFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() { errCh <- c.WriteByName("MAIN.value", []byte{0x34, 0x12}) }()

	// Step 1: HNDBYNAME -> handle 9.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(9)))

	// Step 2: VALBYHND write at handle 9.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdWrite {
		t.Errorf("step 2 CommandID = 0x%04X, want Write", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("step 2 group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 9 {
		t.Errorf("step 2 offset = %d, want handle 9", got)
	}
	if got := binary.LittleEndian.Uint16(req[12:14]); got != 0x1234 {
		t.Errorf("step 2 data = 0x%04X, want 0x1234", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))

	if err := <-errCh; err != nil {
		t.Fatalf("WriteByName: %v", err)
	}
}

func TestReadWriteByNameFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	readBuf := make([]byte, 4)
	errCh := make(chan error, 1)
	go func() {
		errCh <- c.ReadWriteByName("MAIN.method", readBuf, []byte{0x01, 0x00, 0x00, 0x00})
	}()

	// Step 1: HNDBYNAME -> handle 11.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(11)))

	// Step 2: VALBYHND via Read/Write at handle 11 — the official method-call
	// command (TcRpcEnable): group VALBYHND, offset = handle, read/write
	// lengths and the write data.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdReadWrite {
		t.Errorf("step 2 CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("step 2 group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 11 {
		t.Errorf("step 2 offset = %d, want handle 11", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4 {
		t.Errorf("step 2 readLen = %d, want 4", got)
	}
	if got := binary.LittleEndian.Uint32(req[12:16]); got != 4 {
		t.Errorf("step 2 writeLen = %d, want 4", got)
	}
	if got := binary.LittleEndian.Uint32(req[16:20]); got != 1 {
		t.Errorf("step 2 writeData = %d, want 1", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(1234)))

	if err := <-errCh; err != nil {
		t.Fatalf("ReadWriteByName: %v", err)
	}
	if got := binary.LittleEndian.Uint32(readBuf); got != 1234 {
		t.Errorf("read value = %d, want 1234", got)
	}
}

func TestWriteStringDirectAddress(t *testing.T) {
	// An info carrying an address must be written with a single Write at
	// that address — no handle flow.
	c, peer := newPipeClient(t)
	startReader(c)

	info := &SymbolInfo{Name: "MAIN.sName", IndexGroup: 1, IndexOffset: 16, Size: 8, DataType: ads.DtString}
	errCh := make(chan error, 1)
	go func() { errCh <- c.WriteString(info, "hi") }()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdWrite {
		t.Fatalf("CommandID = 0x%04X, want Write", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != 1 {
		t.Errorf("indexGroup = %d, want 1", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 16 {
		t.Errorf("indexOffset = %d, want 16", got)
	}
	// STRING "hi": raw bytes plus NUL terminator.
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 3 {
		t.Errorf("write length = %d, want 3", got)
	}
	if !bytes.Equal(req[12:15], []byte("hi\x00")) {
		t.Errorf("data = % X, want 68 69 00", req[12:15])
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))

	if err := <-errCh; err != nil {
		t.Fatalf("WriteString: %v", err)
	}
}

// TestReadByNameStaleHandleRetry verifies the cache's self-healing: when the
// server rejects a cached handle with a stale-handle code, the entry is
// dropped, the name re-resolved and the read retried once.
func TestReadByNameStaleHandleRetry(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	buf := make([]byte, 2)
	go func() { errCh <- c.ReadByName("MAIN.value", buf) }()

	// First resolution -> handle 7; the read is rejected as stale.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Fatalf("group = 0x%04X, want VALBYHND", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 4),
		readBody(uint32(ads.DeviceSymbolVersionInvalid), nil))

	// Re-resolution -> handle 8; the retry succeeds with the fresh handle.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Errorf("retry group = 0x%04X, want HNDBYNAME", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(8)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 8 {
		t.Errorf("retry offset = %d, want fresh handle 8", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 10), readBody(0, []byte{0x2A, 0x00}))

	if err := <-errCh; err != nil {
		t.Fatalf("ReadByName: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 42 {
		t.Errorf("value = %d, want 42", got)
	}

	// The fresh handle is cached: the next read uses handle 8 directly.
	errCh2 := make(chan error, 1)
	buf2 := make([]byte, 2)
	go func() { errCh2 <- c.ReadByName("MAIN.value", buf2) }()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("next read group = 0x%04X, want VALBYHND (cached)", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 8 {
		t.Errorf("next read offset = %d, want cached handle 8", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 10), readBody(0, []byte{0x2B, 0x00}))

	if err := <-errCh2; err != nil {
		t.Fatalf("next ReadByName: %v", err)
	}
}

// TestReadByNameStaleHandlePersistent verifies that a handle the server
// keeps rejecting is not retried forever: the entry is dropped after the
// retry and the error surfaced.
func TestReadByNameStaleHandlePersistent(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	buf := make([]byte, 2)
	go func() { errCh <- c.ReadByName("MAIN.value", buf) }()

	// Resolution -> handle 7; both the first read and the retry (after a
	// fresh handle 8) are rejected with DeviceInvalidOffset — what this
	// module's servers return for unknown handles.
	for _, h := range []uint32{7, 8} {
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(h)))

		body = readRequestFrame(t, peer)
		hdr, _ = ams.Decode(body[:ams.HeaderSize])
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 4),
			readBody(uint32(ads.DeviceInvalidOffset), nil))
	}

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) || se.Code != ads.DeviceInvalidOffset {
		t.Fatalf("err = %v, want StatusError{DeviceInvalidOffset}", err)
	}

	// The entry was dropped: the next call resolves the name again (handle 9)
	// and succeeds.
	errCh2 := make(chan error, 1)
	go func() { errCh2 <- c.ReadByName("MAIN.value", buf) }()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Errorf("group = 0x%04X, want HNDBYNAME (entry was evicted)", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(9)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 10), readBody(0, []byte{0x2A, 0x00}))

	if err := <-errCh2; err != nil {
		t.Fatalf("next ReadByName: %v", err)
	}
}

// TestWriteByNameStaleHandleRetry verifies the write-side retry: a write
// rejected with a stale-handle code is retried once against a freshly
// resolved handle (a rejected write moved no data, so the retry is safe).
func TestWriteByNameStaleHandleRetry(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() { errCh <- c.WriteByName("MAIN.value", []byte{0x34, 0x12}) }()

	// Resolution -> handle 7; the write is rejected as stale.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	// Re-resolution -> handle 8; the retry succeeds.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(8)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdWrite {
		t.Errorf("retry CommandID = 0x%04X, want Write", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 8 {
		t.Errorf("retry offset = %d, want fresh handle 8", got)
	}
	if got := binary.LittleEndian.Uint16(req[12:14]); got != 0x1234 {
		t.Errorf("retry data = 0x%04X, want 0x1234", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))

	if err := <-errCh; err != nil {
		t.Fatalf("WriteByName: %v", err)
	}
}

func TestWriteStringByNameFlow(t *testing.T) {
	// A WSTRING symbol without an address (served via symbol callbacks)
	// goes through the name flow; the value is UTF-16LE terminated.
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() { errCh <- c.WriteStringByName("MAIN.sWide", "hi") }()

	// Step 1: INFOBYNAMEEX -> entry without an address.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolInfoByNameEx) {
		t.Fatalf("group = 0x%04X, want INFOBYNAMEEX", got)
	}
	entry := symbolEntry("MAIN.sWide", "WSTRING(3)", "", 0, 0, 8, ads.DtWString, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	// Step 2: HNDBYNAME -> handle 5.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(5)))

	// Step 3: VALBYHND write at handle 5 with the encoded WSTRING.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdWrite {
		t.Errorf("step 3 CommandID = 0x%04X, want Write", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 5 {
		t.Errorf("step 3 offset = %d, want handle 5", got)
	}
	want := []byte{0x68, 0x00, 0x69, 0x00, 0x00, 0x00} // "hi" + NUL code unit
	if !bytes.Equal(req[12:12+len(want)], want) {
		t.Errorf("step 3 data = % X, want % X", req[12:12+len(want)], want)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))

	if err := <-errCh; err != nil {
		t.Fatalf("WriteStringByName: %v", err)
	}
}

func TestSymbolWriteString(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	// Resolve: INFOBYNAMEEX -> STRING(3) at (1,2).
	symCh := make(chan *Symbol, 1)
	errCh := make(chan error, 1)
	go func() {
		symbol, err := c.NewSymbol("MAIN.sName")
		if err != nil {
			errCh <- err
			return
		}
		symCh <- symbol
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("MAIN.sName", "STRING(3)", "", 1, 2, 4, ads.DtString, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	var symbol *Symbol
	select {
	case symbol = <-symCh:
	case err := <-errCh:
		t.Fatalf("NewSymbol: %v", err)
	}
	defer func() { _ = symbol.Release() }()

	// First WriteString: HNDBYNAME -> handle 6, then the encoded write.
	writeCh := make(chan error, 1)
	go func() { writeCh <- symbol.WriteString("hi") }()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Fatalf("group = 0x%04X, want HNDBYNAME", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(6)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdWrite {
		t.Errorf("CommandID = 0x%04X, want Write", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 6 {
		t.Errorf("offset = %d, want handle 6", got)
	}
	if !bytes.Equal(req[12:15], []byte("hi\x00")) {
		t.Errorf("data = % X, want 68 69 00", req[12:15])
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))

	if err := <-writeCh; err != nil {
		t.Fatalf("Symbol.WriteString: %v", err)
	}
}

func TestWriteStringErrors(t *testing.T) {
	// All failures happen client-side, before anything hits the wire.
	c, _ := newPipeClient(t)

	// Nil symbol.
	if err := c.WriteString(nil, "x"); err == nil {
		t.Error("WriteString(nil) err = nil, want error")
	}

	// Non-string data type.
	info := &SymbolInfo{Name: "MAIN.n", Size: 2, DataType: ads.DtInt16}
	if err := c.WriteString(info, "x"); err == nil {
		t.Error("WriteString(Int16) err = nil, want error")
	}

	// String symbol too small for a terminator.
	info = &SymbolInfo{Name: "MAIN.s", Size: 0, DataType: ads.DtString}
	if err := c.WriteString(info, "x"); err == nil {
		t.Error("WriteString(size 0) err = nil, want error")
	}
}

// asStatusError is errors.As without importing errors in every test.
func asStatusError(err error, target **StatusError) bool {
	se, ok := err.(*StatusError)
	if ok {
		*target = se
	}
	return ok
}

func TestReadValueFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	info := &SymbolInfo{Name: "MAIN.nCounter", Size: 2, DataType: ads.DtInt16}
	type result struct {
		val any
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := c.ReadValue(info)
		resCh <- result{val: v, err: err}
	}()

	// Step 1: HNDBYNAME -> handle 5.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdReadWrite {
		t.Errorf("step 1 CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Errorf("step 1 group = 0x%04X, want HNDBYNAME", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(5)))

	// Step 2: VALBYHND read at handle 5 -> int16 value 42.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdRead {
		t.Errorf("step 2 CommandID = 0x%04X, want Read", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("step 2 group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 5 {
		t.Errorf("step 2 offset = %d, want handle 5", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 2 {
		t.Errorf("step 2 read length = %d, want 2 (the symbol size)", got)
	}
	data := binary.LittleEndian.AppendUint16(nil, 42)
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, data))

	// The handle stays cached: no RELEASEHND follows the read.
	res := <-resCh
	if res.err != nil {
		t.Fatalf("ReadValue: %v", res.err)
	}
	v, ok := res.val.(int16)
	if !ok {
		t.Fatalf("value type = %T, want int16", res.val)
	}
	if v != 42 {
		t.Errorf("value = %d, want 42", v)
	}
}

func TestReadValueBitSizeZero(t *testing.T) {
	// Bit symbols report size 0; ReadValue must still read one byte and
	// decode it to a bool.
	c, peer := newPipeClient(t)
	startReader(c)

	info := &SymbolInfo{Name: "MAIN.flag", Size: 0, DataType: ads.DtBit}
	type result struct {
		val any
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := c.ReadValue(info)
		resCh <- result{val: v, err: err}
	}()

	// Step 1: HNDBYNAME -> handle 3.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(3)))

	// Step 2: VALBYHND read of exactly one byte.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 1 {
		t.Errorf("read length = %d, want 1", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{1}))

	// The handle stays cached: no RELEASEHND follows the read.
	res := <-resCh
	if res.err != nil {
		t.Fatalf("ReadValue: %v", res.err)
	}
	if b, ok := res.val.(bool); !ok || !b {
		t.Errorf("value = %v (%T), want true", res.val, res.val)
	}
}

// scriptValueRead answers the VALBYHND read step of a name-based symbol read
// at the given handle (verified against the expected value bytes). The handle
// stays cached afterwards — no RELEASEHND follows.
func scriptValueRead(t *testing.T, peer net.Conn, handle uint32, value []byte) {
	t.Helper()

	// VALBYHND read at handle.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdRead {
		t.Fatalf("VALBYHND command = 0x%04X, want Read", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Fatalf("VALBYHND group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != handle {
		t.Fatalf("VALBYHND offset = %d, want handle %d", got, handle)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); int(got) != len(value) {
		t.Fatalf("read length = %d, want %d", got, len(value))
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, value))
}

func TestReadValueByNameFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type result struct {
		val any
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := c.ReadValueByName("MAIN.nCounter")
		resCh <- result{val: v, err: err}
	}()

	// Step 1: INFOBYNAMEEX -> symbol entry (UDINT, 4 bytes at (1,5)).
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdReadWrite {
		t.Fatalf("step 1 CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	if got := string(body[ams.HeaderSize+16:]); got != "MAIN.nCounter\x00" {
		t.Errorf("step 1 name = %q, want NUL-terminated MAIN.nCounter", got)
	}
	entry := symbolEntry("MAIN.nCounter", "UDINT", "", 1, 5, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	// Step 2: the info carries the address, so the value is read with a
	// single Read at (1,5) — no handle flow.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdRead {
		t.Fatalf("step 2 CommandID = 0x%04X, want Read", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != 1 {
		t.Errorf("step 2 indexGroup = %d, want 1 (from the symbol entry)", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 5 {
		t.Errorf("step 2 indexOffset = %d, want 5 (from the symbol entry)", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4 {
		t.Errorf("step 2 read length = %d, want 4 (the symbol size)", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12),
		readBody(0, []byte{0x78, 0x56, 0x34, 0x12}))

	res := <-resCh
	if res.err != nil {
		t.Fatalf("ReadValueByName: %v", res.err)
	}
	u, ok := res.val.(uint32)
	if !ok || u != 0x12345678 {
		t.Errorf("value = %v (%T), want uint32(0x12345678)", res.val, res.val)
	}
}

func TestReadValueByNameNotFound(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.ReadValueByName("MAIN.missing")
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("err = %v, want StatusError{DeviceSymbolNotFound}", err)
	}
}

func TestReadValueByNameAsFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	// Success: a UDINT symbol read by name as a typed uint32.
	type okResult struct {
		v   uint32
		err error
	}
	okCh := make(chan okResult, 1)
	go func() {
		v, err := ReadValueByNameAs[uint32](c, "MAIN.nCounter")
		okCh <- okResult{v, err}
	}()

	// Step 1: INFOBYNAMEEX -> symbol entry (UDINT, 4 bytes at (1,5)).
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("MAIN.nCounter", "UDINT", "", 1, 5, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	// Step 2: direct Read at the resolved address (1,5).
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12),
		readBody(0, []byte{0x78, 0x56, 0x34, 0x12}))

	res := <-okCh
	if res.err != nil {
		t.Fatalf("ReadValueByNameAs[uint32]: %v", res.err)
	}
	if res.v != 0x12345678 {
		t.Errorf("value = 0x%08X, want 0x12345678", res.v)
	}

	// Type mismatch: the same UDINT requested as int32 must be an error.
	mmCh := make(chan error, 1)
	go func() {
		_, err := ReadValueByNameAs[int32](c, "MAIN.nCounter")
		mmCh <- err
	}()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	entry = symbolEntry("MAIN.nCounter", "UDINT", "", 1, 5, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{1, 2, 3, 4}))

	if err := <-mmCh; err == nil || !strings.Contains(err.Error(), "decodes to uint32, want int32") {
		t.Errorf("mismatch err = %v, want type mismatch naming uint32 and int32", err)
	}

	// Symbol not found: resolution fails before any value read.
	nfCh := make(chan error, 1)
	go func() {
		_, err := ReadValueByNameAs[uint32](c, "MAIN.missing")
		nfCh <- err
	}()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	var se *StatusError
	if err := <-nfCh; !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("not-found err = %v, want StatusError{DeviceSymbolNotFound}", err)
	}
}

func TestReadValueAs(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	// Success: a UDINT symbol read as uint32.
	type okResult struct {
		v   uint32
		err error
	}
	okCh := make(chan okResult, 1)
	go func() {
		v, err := ReadValueAs[uint32](c, &SymbolInfo{Name: "MAIN.nCounter", Size: 4, DataType: ads.DtUInt32})
		okCh <- okResult{v, err}
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(8)))
	scriptValueRead(t, peer, 8, []byte{0x78, 0x56, 0x34, 0x12})

	res := <-okCh
	if res.err != nil {
		t.Fatalf("ReadValueAs[uint32]: %v", res.err)
	}
	if res.v != 0x12345678 {
		t.Errorf("value = 0x%08X, want 0x12345678", res.v)
	}

	// Mismatch: the same UDINT requested as int32 must report the decoded
	// type instead of panicking or silently converting.
	errCh := make(chan error, 1)
	go func() {
		_, err := ReadValueAs[int32](c, &SymbolInfo{Name: "MAIN.nCounter", Size: 4, DataType: ads.DtUInt32})
		errCh <- err
	}()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdRead {
		t.Errorf("mismatch case CommandID = 0x%04X, want Read (cached handle)", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("mismatch case group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 8 {
		t.Errorf("mismatch case offset = %d, want cached handle 8", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{1, 2, 3, 4}))

	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "decodes to uint32, want int32") {
		t.Errorf("err = %v, want type mismatch naming uint32 and int32", err)
	}

	// A read failure must propagate unchanged.
	failCh := make(chan error, 1)
	go func() {
		_, err := ReadValueAs[uint32](c, &SymbolInfo{Name: "MAIN.missing", Size: 4, DataType: ads.DtUInt32})
		failCh <- err
	}()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	var se *StatusError
	if err := <-failCh; !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("err = %v, want StatusError{DeviceSymbolNotFound}", err)
	}
}

func TestReadValueNilSymbol(t *testing.T) {
	c, _ := newPipeClient(t)
	if _, err := c.ReadValue(nil); err == nil {
		t.Error("ReadValue(nil) err = nil, want error")
	}
}

func TestReadValueServerError(t *testing.T) {
	// A DeviceSymbolNotFound from the handle resolution must propagate.
	c, peer := newPipeClient(t)
	startReader(c)

	info := &SymbolInfo{Name: "MAIN.missing", Size: 2, DataType: ads.DtInt16}
	errCh := make(chan error, 1)
	go func() {
		_, err := c.ReadValue(info)
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("err = %v, want StatusError{DeviceSymbolNotFound}", err)
	}
}

func TestReadValueDirectAddress(t *testing.T) {
	// An info carrying an address must be read with a single Read at that
	// address — no handle flow.
	c, peer := newPipeClient(t)
	startReader(c)

	info := &SymbolInfo{Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 5, Size: 2, DataType: ads.DtInt16}
	type result struct {
		val any
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := c.ReadValue(info)
		resCh <- result{val: v, err: err}
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdRead {
		t.Fatalf("CommandID = 0x%04X, want Read", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != 1 {
		t.Errorf("indexGroup = %d, want 1", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 5 {
		t.Errorf("indexOffset = %d, want 5", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 2 {
		t.Errorf("read length = %d, want 2 (the symbol size)", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{0x2A, 0x00}))

	res := <-resCh
	if res.err != nil {
		t.Fatalf("ReadValue: %v", res.err)
	}
	if v, ok := res.val.(int16); !ok || v != 42 {
		t.Errorf("value = %v (%T), want int16(42)", res.val, res.val)
	}
}

func TestSymbolCachedHandleFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	// NewSymbol resolves the name: INFOBYNAMEEX -> entry (1,2), size 2, INT.
	symCh := make(chan *Symbol, 1)
	errCh := make(chan error, 1)
	go func() {
		symbol, err := c.NewSymbol("BENCH.symbol")
		if err != nil {
			errCh <- err
			return
		}
		symCh <- symbol
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolInfoByNameEx) {
		t.Fatalf("group = 0x%04X, want INFOBYNAMEEX", got)
	}
	entry := symbolEntry("BENCH.symbol", "INT", "", 1, 2, 2, ads.DtInt16, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	var symbol *Symbol
	select {
	case symbol = <-symCh:
	case err := <-errCh:
		t.Fatalf("NewSymbol: %v", err)
	}
	if symbol.Info().Name != "BENCH.symbol" || symbol.Info().IndexGroup != 1 || symbol.Info().Size != 2 {
		t.Errorf("Info() = %+v, want the resolved entry", symbol.Info())
	}
	defer func() { _ = symbol.Release() }()

	// First Read: HNDBYNAME -> handle 7, then VALBYHND read at handle 7.
	readCh := make(chan error, 1)
	buf := make([]byte, 2)
	go func() { readCh <- symbol.Read(buf) }()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Fatalf("first Read group = 0x%04X, want HNDBYNAME", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdRead ||
		binary.LittleEndian.Uint32(req[0:4]) != uint32(ads.IndexGroupSymbolValueByHandle) ||
		binary.LittleEndian.Uint32(req[4:8]) != 7 {
		t.Fatalf("first Read: want VALBYHND read at handle 7, got cmd 0x%04X", hdr.CommandID)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{0x2A, 0x00}))
	if err := <-readCh; err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if v := binary.LittleEndian.Uint16(buf); v != 42 {
		t.Errorf("first Read value = %d, want 42", v)
	}

	// Second Read: the handle is cached — VALBYHND only, no HNDBYNAME.
	go func() { readCh <- symbol.Read(buf) }()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdRead {
		t.Fatalf("second Read CommandID = 0x%04X, want Read (cached handle)", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("second Read group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 7 {
		t.Errorf("second Read offset = %d, want cached handle 7", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{0x34, 0x12}))
	if err := <-readCh; err != nil {
		t.Fatalf("second Read: %v", err)
	}

	// Write: cached handle, VALBYHND write.
	writeCh := make(chan error, 1)
	go func() { writeCh <- symbol.Write([]byte{0x01, 0x00}) }()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdWrite ||
		binary.LittleEndian.Uint32(req[0:4]) != uint32(ads.IndexGroupSymbolValueByHandle) ||
		binary.LittleEndian.Uint32(req[4:8]) != 7 {
		t.Fatalf("Write: want VALBYHND write at handle 7, got cmd 0x%04X", hdr.CommandID)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))
	if err := <-writeCh; err != nil {
		t.Fatalf("Write: %v", err)
	}

	// Value: cached handle read, marshalled to int16.
	valCh := make(chan any, 1)
	go func() {
		v, err := symbol.Value()
		if err != nil {
			valCh <- err
			return
		}
		valCh <- v
	}()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{0x78, 0x56}))
	v := <-valCh
	if i, ok := v.(int16); !ok || i != 0x5678 {
		t.Errorf("Value() = %v (%T), want int16(0x5678)", v, v)
	}

	// ReadWrite: cached handle, VALBYHND via the Read/Write command.
	rwCh := make(chan error, 1)
	readBuf := make([]byte, 4)
	go func() { rwCh <- symbol.ReadWrite(readBuf, []byte{0x2A, 0x00, 0x00, 0x00}) }()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdReadWrite ||
		binary.LittleEndian.Uint32(req[0:4]) != uint32(ads.IndexGroupSymbolValueByHandle) ||
		binary.LittleEndian.Uint32(req[4:8]) != 7 {
		t.Fatalf("ReadWrite: want VALBYHND Read/Write at handle 7, got cmd 0x%04X", hdr.CommandID)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(1234)))
	if err := <-rwCh; err != nil {
		t.Fatalf("ReadWrite: %v", err)
	}
	if got := binary.LittleEndian.Uint32(readBuf); got != 1234 {
		t.Errorf("ReadWrite read value = %d, want 1234", got)
	}

	// Release: RELEASEHND at handle 7; a second Release is a no-op.
	relCh := make(chan error, 1)
	go func() { relCh <- symbol.Release() }()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdWrite ||
		binary.LittleEndian.Uint32(req[0:4]) != uint32(ads.IndexGroupSymbolReleaseHandle) ||
		binary.LittleEndian.Uint32(req[12:16]) != 7 {
		t.Fatalf("Release: want RELEASEHND at handle 7, got cmd 0x%04X", hdr.CommandID)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))
	if err := <-relCh; err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := symbol.Release(); err != nil {
		t.Errorf("second Release: %v, want nil (no-op)", err)
	}

	// A Read after Release acquires a fresh handle.
	go func() { readCh <- symbol.Read(buf) }()
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Fatalf("Read after Release group = 0x%04X, want HNDBYNAME", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(8)))
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 12), readBody(0, []byte{0x01, 0x00}))
	if err := <-readCh; err != nil {
		t.Fatalf("Read after Release: %v", err)
	}
}

func TestSymbolNewSymbolError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.NewSymbol("MAIN.missing")
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	var se *StatusError
	if err := <-errCh; !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("err = %v, want StatusError{DeviceSymbolNotFound}", err)
	}
}

func TestSymbolOperationErrors(t *testing.T) {
	// Every cached-Symbol operation must propagate a handle-acquisition
	// failure instead of hanging or panicking.
	c, peer := newPipeClient(t)
	startReader(c)

	// Resolve the symbol once.
	symCh := make(chan *Symbol, 1)
	go func() {
		symbol, err := c.NewSymbol("BENCH.symbol")
		if err != nil {
			symCh <- nil
			return
		}
		symCh <- symbol
	}()
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("BENCH.symbol", "INT", "", 1, 2, 2, ads.DtInt16, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
	symbol := <-symCh
	if symbol == nil {
		t.Fatal("NewSymbol failed")
	}

	ops := []struct {
		name string
		run  func() error
	}{
		{"Read", func() error { return symbol.Read(make([]byte, 2)) }},
		{"Write", func() error { return symbol.Write([]byte{1}) }},
		{"ReadWrite", func() error { return symbol.ReadWrite(make([]byte, 2), []byte{1}) }},
		{"Value", func() error { _, err := symbol.Value(); return err }},
	}
	for _, op := range ops {
		errCh := make(chan error, 1)
		go func() { errCh <- op.run() }()

		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
			t.Errorf("%s: group = 0x%04X, want HNDBYNAME", op.name, got)
		}
		writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
			readBody(uint32(ads.DeviceSymbolNotFound), nil))

		var se *StatusError
		if err := <-errCh; !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
			t.Errorf("%s: err = %v, want StatusError{DeviceSymbolNotFound}", op.name, err)
		}
	}
}

func TestAddDeviceNotificationByNameFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	got := make(chan DeviceNotification, 1)
	type result struct {
		handle uint32
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		h, err := c.AddDeviceNotificationByName("MAIN.greeting", ads.AdsTransServerOnCha, 50*time.Millisecond, 0,
			func(n DeviceNotification) { got <- n })
		resCh <- result{handle: h, err: err}
	}()

	// Step 1: INFOBYNAMEEX resolves the name to its metadata (the size the
	// subscription carries).
	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdReadWrite {
		t.Errorf("step 1 CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if g := binary.LittleEndian.Uint32(req[0:4]); g != uint32(ads.IndexGroupSymbolInfoByNameEx) {
		t.Errorf("step 1 group = 0x%04X, want INFOBYNAMEEX", g)
	}
	if s := string(req[16:]); s != "MAIN.greeting\x00" {
		t.Errorf("step 1 name = %q, want NUL-terminated MAIN.greeting", s)
	}
	entry := symbolEntry("MAIN.greeting", "STRING", "", 1000, 6, 16, ads.DtString, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	// Step 2: HNDBYNAME resolves the name to a symbol handle (7). Official
	// servers only accept device notifications on symbol handles, so the
	// subscription must carry one.
	body = readRequestFrame(t, peer)
	hdr, err = ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdReadWrite {
		t.Fatalf("step 2 CommandID = 0x%04X, want ReadWrite", hdr.CommandID)
	}
	req = body[ams.HeaderSize:]
	if g := binary.LittleEndian.Uint32(req[0:4]); g != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Errorf("step 2 group = 0x%04X, want HNDBYNAME", g)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))

	// Step 3: the notification is registered on the symbol handle: group
	// VALBYHND (0xF005), offset = handle 7, length 16, mode ONCHA, max
	// delay 50 ms (500000 × 100ns ticks on the wire), cycle time 0.
	body = readRequestFrame(t, peer)
	hdr, err = ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdAddNotification {
		t.Fatalf("step 3 CommandID = 0x%04X, want AddNotification", hdr.CommandID)
	}
	req = body[ams.HeaderSize:]
	if len(req) != 40 {
		t.Fatalf("step 3 payload = %d bytes, want 40", len(req))
	}
	if v := binary.LittleEndian.Uint32(req[0:4]); v != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("index group = 0x%04X, want VALBYHND (official handle flow)", v)
	}
	if v := binary.LittleEndian.Uint32(req[4:8]); v != 7 {
		t.Errorf("index offset = %d, want 7 (the symbol handle)", v)
	}
	if v := binary.LittleEndian.Uint32(req[8:12]); v != 16 {
		t.Errorf("length = %d, want 16 (the symbol size)", v)
	}
	if m := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16])); m != ads.AdsTransServerOnCha {
		t.Errorf("trans mode = %d, want AdsTransServerOnCha", m)
	}
	if v := binary.LittleEndian.Uint32(req[16:20]); v != 500000 {
		t.Errorf("max delay = %d (100ns ticks), want 500000 (50 ms)", v)
	}
	if v := binary.LittleEndian.Uint32(req[20:24]); v != 0 {
		t.Errorf("cycle time = %d (100ns ticks), want 0", v)
	}

	// Answer with result NoError and handle 42.
	respBody := append(le32(uint32(ads.NoError)), le32(42)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(respBody)), respBody)

	res := <-resCh
	if res.err != nil {
		t.Fatalf("AddDeviceNotificationByName: %v", res.err)
	}
	if res.handle != 42 {
		t.Errorf("handle = %d, want 42", res.handle)
	}

	// The handler is registered under the server-assigned handle: a pushed
	// sample for handle 42 reaches it end to end.
	const filetime = uint64(1765680000+11644473600) * 10_000_000
	writeNotificationFrame(t, peer, 42, filetime, []byte("hello\x00"))
	select {
	case n := <-got:
		if n.Handle != 42 {
			t.Errorf("Handle = %d, want 42", n.Handle)
		}
		if !bytes.Equal(n.Data, []byte("hello\x00")) {
			t.Errorf("Data = % X, want 68 65 6C 6C 6F 00", n.Data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notification handler was not called")
	}

	// Deleting the notification sends 0x0007 with handle 42, then the
	// client releases the symbol handle it held for the subscription.
	delCh := make(chan error, 1)
	go func() { delCh <- c.DeleteDeviceNotification(42) }()

	body = readRequestFrame(t, peer)
	hdr, err = ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdDeleteNotification {
		t.Fatalf("delete CommandID = 0x%04X, want DeleteNotification", hdr.CommandID)
	}
	req = body[ams.HeaderSize:]
	if v := binary.LittleEndian.Uint32(req[0:4]); v != 42 {
		t.Errorf("delete handle = %d, want 42", v)
	}
	writeResponse(t, peer, respHeader(ads.CmdDeleteNotification, hdr.InvokeID, 0, 4), writeBody(uint32(ads.NoError)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdWrite {
		t.Fatalf("release CommandID = 0x%04X, want Write (handle release)", hdr.CommandID)
	}
	req = body[ams.HeaderSize:]
	if v := binary.LittleEndian.Uint32(req[0:4]); v != uint32(ads.IndexGroupSymbolReleaseHandle) {
		t.Errorf("release group = 0x%04X, want IndexGroupSymbolReleaseHandle", v)
	}
	if v := binary.LittleEndian.Uint32(req[12:16]); v != 7 {
		t.Errorf("released handle = %d, want 7", v)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(uint32(ads.NoError)))

	if err := <-delCh; err != nil {
		t.Fatalf("DeleteDeviceNotification: %v", err)
	}
}

// TestAddDeviceNotificationByNameRegFailureReleasesHandle verifies that a
// rejected registration releases the symbol handle acquired for it, so a
// failed by-name subscription does not leak handles on the server.
func TestAddDeviceNotificationByNameRegFailureReleasesHandle(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.AddDeviceNotificationByName("MAIN.greeting", ads.AdsTransServerOnCha, 0, 0,
			func(n DeviceNotification) {})
		errCh <- err
	}()

	// Step 1: INFOBYNAMEEX -> entry (size 16).
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("MAIN.greeting", "STRING", "", 1000, 6, 16, ads.DtString, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	// Step 2: HNDBYNAME -> handle 7.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))

	// Step 3: the registration is rejected by the server.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdAddNotification {
		t.Fatalf("step 3 CommandID = 0x%04X, want AddNotification", hdr.CommandID)
	}
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, 4),
		writeBody(uint32(ads.DeviceServiceNotSupported)))

	// Step 4: the client releases the symbol handle it acquired.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdWrite {
		t.Fatalf("step 4 CommandID = 0x%04X, want Write (handle release)", hdr.CommandID)
	}
	// Write payload: [group][offset][data length][data].
	req := body[ams.HeaderSize:]
	if v := binary.LittleEndian.Uint32(req[0:4]); v != uint32(ads.IndexGroupSymbolReleaseHandle) {
		t.Errorf("release group = 0x%04X, want IndexGroupSymbolReleaseHandle", v)
	}
	if v := binary.LittleEndian.Uint32(req[12:16]); v != 7 {
		t.Errorf("released handle = %d, want 7", v)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(uint32(ads.NoError)))

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) || se.Code != ads.DeviceServiceNotSupported {
		t.Errorf("err = %v, want StatusError{DeviceServiceNotSupported}", err)
	}

	// No handler was registered.
	c.notifMu.Lock()
	n := len(c.notifs)
	c.notifMu.Unlock()
	if n != 0 {
		t.Errorf("notifs = %d, want 0", n)
	}
}

func TestAddDeviceNotificationByNameInfoError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.AddDeviceNotificationByName("MAIN.missing", ads.AdsTransServerOnCha, 0, 0,
			func(n DeviceNotification) {})
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
		readBody(uint32(ads.DeviceSymbolNotFound), nil))

	err := <-errCh
	var se *StatusError
	if !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("err = %v, want StatusError{DeviceSymbolNotFound}", err)
	}

	// A failed resolution must not register a handler.
	c.notifMu.Lock()
	n := len(c.notifs)
	c.notifMu.Unlock()
	if n != 0 {
		t.Errorf("notifs = %d, want 0", n)
	}
}

func TestAddDeviceNotificationByNameZeroSize(t *testing.T) {
	// A bit symbol reports size 0; the registration must fail client-side
	// with the zero-length error and never reach the wire.
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.AddDeviceNotificationByName("MAIN.flag", ads.AdsTransServerOnCha, 0, 0,
			func(n DeviceNotification) {})
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("MAIN.flag", "BOOL", "", 1000, 7, 0, ads.DtBit, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))

	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "zero length") {
		t.Errorf("err = %v, want zero length", err)
	}

	// No AddNotification request may follow the failed validation.
	_ = peer.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := peer.Read(make([]byte, 1)); err == nil {
		t.Error("unexpected second request on the wire")
	}
}

// v3UploadInfo assembles the version-3 upload-info record (64 bytes): symbol
// and data type counts with their blob sizes, zero dynamic-symbol counters
// and the UTF-8 flag.
func v3UploadInfo(symbolCount, symbolSize, dataTypeCount, dataTypeSize uint32) []byte {
	info := make([]byte, 64)
	binary.LittleEndian.PutUint32(info[0:4], symbolCount)
	binary.LittleEndian.PutUint32(info[4:8], symbolSize)
	binary.LittleEndian.PutUint32(info[8:12], dataTypeCount)
	binary.LittleEndian.PutUint32(info[12:16], dataTypeSize)
	binary.LittleEndian.PutUint32(info[32:36], ads.UploadInfoFlagUtf8StringData)
	return info
}

func TestSymbolUploadFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	blob := symbol.BuildEntries([]symbol.Symbol{
		{Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 0, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"},
		{Name: "MAIN.sGreeting", IndexGroup: 1, IndexOffset: 16, Size: 8, DataType: ads.DtString, Type: "STRING(7)"},
	})

	type result struct {
		symbols []SymbolInfo
		err     error
	}
	resCh := make(chan result, 1)
	go func() {
		symbols, err := c.UploadSymbols()
		resCh <- result{symbols: symbols, err: err}
	}()

	// Step 1: UPLOADINFO2 -> the version-3 record with counts and blob
	// sizes (official clients read it first and detect the version from the
	// response length).
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolUploadInfo2) {
		t.Fatalf("step 1 group = 0x%04X, want UPLOADINFO2", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64),
		readBody(0, v3UploadInfo(2, uint32(len(blob)), 0, 0)))

	// Step 2: UPLOAD at offset 0 -> the whole blob.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolUpload) {
		t.Fatalf("step 2 group = 0x%04X, want UPLOAD", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 0 {
		t.Errorf("step 2 offset = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != uint32(len(blob)) {
		t.Errorf("step 2 length = %d, want %d", got, len(blob))
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(blob)), readBody(0, blob))

	res := <-resCh
	if res.err != nil {
		t.Fatalf("UploadSymbols: %v", res.err)
	}
	if len(res.symbols) != 2 {
		t.Fatalf("uploaded %d symbols, want 2", len(res.symbols))
	}
	if res.symbols[0].Name != "MAIN.nCounter" || res.symbols[0].DataType != ads.DtUInt32 || res.symbols[0].Type != "UDINT" {
		t.Errorf("first symbol = %+v, want the MAIN.nCounter record", res.symbols[0])
	}
	if res.symbols[1].Name != "MAIN.sGreeting" || res.symbols[1].Size != 8 || res.symbols[1].DataType != ads.DtString {
		t.Errorf("second symbol = %+v, want the MAIN.sGreeting record", res.symbols[1])
	}
	// The upload feeds the symbol-loader cache.
	if got := c.Symbols(); len(got) != 2 || got[0].Name != "MAIN.nCounter" {
		t.Errorf("Symbols() cache = %+v, want the uploaded table", got)
	}
}

func TestSymbolUploadChunked(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	blob := symbol.BuildEntries([]symbol.Symbol{
		{Name: "MAIN.a", IndexGroup: 1, Size: 2, DataType: ads.DtInt16},
		{Name: "MAIN.b", IndexGroup: 1, Size: 2, DataType: ads.DtInt16},
	})

	// Shrink the chunk size so the download splits into two reads; tests run
	// sequentially, so the defer restores it for the next test.
	old := uploadChunkSize
	uploadChunkSize = uint32(len(blob) / 2)
	defer func() { uploadChunkSize = old }()

	type result struct {
		symbols []SymbolInfo
		err     error
	}
	resCh := make(chan result, 1)
	go func() {
		symbols, err := c.UploadSymbols()
		resCh <- result{symbols: symbols, err: err}
	}()

	// Step 1: UPLOADINFO2 -> the version-3 record.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolUploadInfo2) {
		t.Fatalf("step 1 group = 0x%04X, want UPLOADINFO2", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64),
		readBody(0, v3UploadInfo(2, uint32(len(blob)), 0, 0)))

	// Step 2: first chunk at offset 0.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolUpload) {
		t.Fatalf("step 2 group = 0x%04X, want UPLOAD", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 0 {
		t.Errorf("step 2 offset = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != uploadChunkSize {
		t.Errorf("step 2 length = %d, want %d (the chunk size)", got, uploadChunkSize)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+int(uploadChunkSize)),
		readBody(0, blob[:uploadChunkSize]))

	// Step 3: the rest, at the chunk offset.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[4:8]); got != uploadChunkSize {
		t.Errorf("step 3 offset = %d, want %d", got, uploadChunkSize)
	}
	rest := blob[uploadChunkSize:]
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(rest)), readBody(0, rest))

	res := <-resCh
	if res.err != nil {
		t.Fatalf("UploadSymbols(chunked): %v", res.err)
	}
	if len(res.symbols) != 2 || res.symbols[0].Name != "MAIN.a" || res.symbols[1].Name != "MAIN.b" {
		t.Errorf("chunked upload = %+v, want MAIN.a and MAIN.b", res.symbols)
	}
}

func TestSymbolUploadInfoError(t *testing.T) {
	t.Run("NoFallbackOnError", func(t *testing.T) {
		// An error outside the fallback pair propagates before any upload.
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() {
			_, err := c.UploadSymbols()
			errCh <- err
		}()

		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8),
			readBody(uint32(ads.DeviceInvalidSize), nil))

		if err := <-errCh; err == nil {
			t.Fatal("UploadSymbols err = nil, want error")
		}
	})

	t.Run("FallbackFailsToo", func(t *testing.T) {
		// DeviceServiceNotSupported on UPLOADINFO2 falls back to
		// UPLOADINFO; when that fails too, the error propagates.
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() {
			_, err := c.UploadSymbols()
			errCh <- err
		}()

		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8),
			readBody(uint32(ads.DeviceServiceNotSupported), nil))

		body = readRequestFrame(t, peer)
		hdr, _ = ams.Decode(body[:ams.HeaderSize])
		req := body[ams.HeaderSize:]
		if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolUploadInfo) {
			t.Errorf("fallback group = 0x%04X, want UPLOADINFO", got)
		}
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8),
			readBody(uint32(ads.DeviceSymbolNotFound), nil))

		if err := <-errCh; err == nil {
			t.Fatal("UploadSymbols err = nil, want error")
		}
	})
}

// TestSymbolInfoByNameErrors covers the response-validation failures of the
// metadata lookup: a short body, an entry-length field that does not fit the
// body, and a dead transport.
func TestSymbolInfoByNameErrors(t *testing.T) {
	tests := []struct {
		name    string
		respond func(t *testing.T, c *Client, peer net.Conn)
	}{
		{
			name: "short body",
			respond: func(t *testing.T, c *Client, peer net.Conn) {
				errCh := make(chan error, 1)
				go func() { _, err := c.SymbolInfoByName("MAIN.x"); errCh <- err }()

				body := readRequestFrame(t, peer)
				hdr, _ := ams.Decode(body[:ams.HeaderSize])
				writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 4),
					writeBody(uint32(ads.NoError)))
				if err := <-errCh; err == nil {
					t.Error("err = nil, want short-response error")
				}
			},
		},
		{
			name: "invalid entry length",
			respond: func(t *testing.T, c *Client, peer net.Conn) {
				errCh := make(chan error, 1)
				go func() { _, err := c.SymbolInfoByName("MAIN.x"); errCh <- err }()

				body := readRequestFrame(t, peer)
				hdr, _ := ams.Decode(body[:ams.HeaderSize])
				// err(4) + length(4) claiming 1000 bytes, but only 2 follow.
				respBody := append(append(le32(uint32(ads.NoError)), le32(1000)...), 1, 2)
				writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(respBody)), respBody)
				if err := <-errCh; err == nil {
					t.Error("err = nil, want invalid-entry-length error")
				}
			},
		},
		{
			name: "closed peer",
			respond: func(t *testing.T, c *Client, peer net.Conn) {
				peer.Close()
				if _, err := c.SymbolInfoByName("MAIN.x"); err == nil {
					t.Error("err = nil, want transport error")
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, peer := newPipeClient(t)
			startReader(c)
			tt.respond(t, c, peer)
		})
	}
}

// TestReadWriteByNameHandleError verifies that ReadByName/WriteByName surface
// a handle-acquisition failure instead of proceeding with handle zero.
func TestReadWriteByNameHandleError(t *testing.T) {
	calls := []struct {
		name string
		call func(c *Client) error
	}{
		{"ReadByName", func(c *Client) error { return c.ReadByName("MAIN.x", make([]byte, 2)) }},
		{"WriteByName", func(c *Client) error { return c.WriteByName("MAIN.x", []byte{1, 2}) }},
		{"ReadWriteByName", func(c *Client) error { return c.ReadWriteByName("MAIN.x", make([]byte, 2), []byte{1}) }},
	}
	for _, tt := range calls {
		t.Run(tt.name, func(t *testing.T) {
			c, peer := newPipeClient(t)
			startReader(c)

			errCh := make(chan error, 1)
			go func() { errCh <- tt.call(c) }()

			body := readRequestFrame(t, peer)
			hdr, _ := ams.Decode(body[:ams.HeaderSize])
			if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
				t.Errorf("group = 0x%04X, want HNDBYNAME", got)
			}
			writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 4),
				writeBody(uint32(ads.DeviceSymbolNotFound)))

			err := <-errCh
			var se *StatusError
			if !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
				t.Errorf("err = %v, want StatusError{DeviceSymbolNotFound}", err)
			}
		})
	}
}

// TestWriteStringByNameInfoError verifies that the by-name string write
// propagates a metadata-lookup failure.
func TestWriteStringByNameInfoError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() { errCh <- c.WriteStringByName("MAIN.x", "hi") }()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 4),
		writeBody(uint32(ads.DeviceSymbolNotFound)))

	var se *StatusError
	if err := <-errCh; !asStatusError(err, &se) || se.Code != ads.DeviceSymbolNotFound {
		t.Errorf("err = %v, want StatusError{DeviceSymbolNotFound}", err)
	}
}

// TestUploadSymbolsErrors covers the two failure points of the upload flow:
// a read error while fetching a blob chunk, and a blob that does not parse.
func TestUploadSymbolsErrors(t *testing.T) {
	blob := symbol.BuildEntries([]symbol.Symbol{
		{Name: "MAIN.a", IndexGroup: 1, IndexOffset: 0, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"},
	})

	// answerInfo responds to the UPLOADINFO2 read with the given blob size.
	answerInfo := func(t *testing.T, peer net.Conn, size uint32) *ams.Header {
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64),
			readBody(0, v3UploadInfo(1, size, 0, 0)))
		return hdr
	}

	t.Run("chunk read error", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() { _, err := c.UploadSymbols(); errCh <- err }()

		answerInfo(t, peer, uint32(len(blob)))
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 4),
			writeBody(uint32(ads.DeviceNotFound)))

		var se *StatusError
		if err := <-errCh; !asStatusError(err, &se) || se.Code != ads.DeviceNotFound {
			t.Errorf("err = %v, want StatusError{DeviceNotFound}", err)
		}
	})

	t.Run("invalid blob", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() { _, err := c.UploadSymbols(); errCh <- err }()

		answerInfo(t, peer, uint32(len(blob)))
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		// The entry length field is intact but the name length inside the
		// entry claims far more than the entry holds.
		bad := append([]byte(nil), blob...)
		binary.LittleEndian.PutUint16(bad[24:26], 100)
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(bad)), readBody(0, bad))

		err := <-errCh
		if err == nil {
			t.Fatal("err = nil, want parse error")
		}
		if !strings.Contains(err.Error(), "symbolupload") {
			t.Errorf("err = %v, want it wrapped with the symbolupload op", err)
		}
	})
}

// TestSymbolUploadInfoVersions verifies the upload-info record version
// detection: the version comes from the response length (8 = v1, 24 = v2,
// 64 = v3); a version-1 server answers DeviceServiceNotSupported on
// UPLOADINFO2 and the short record on UPLOADINFO.
func TestSymbolUploadInfoVersions(t *testing.T) {
	t.Run("Version3", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() {
			info, err := c.SymbolUploadInfo()
			if err == nil && (info.DataTypeCount != 2 || info.DataTypesBlockSize != 500 ||
				info.Flags != ads.UploadInfoFlagUtf8StringData) {
				errCh <- fmt.Errorf("info = %+v, want the v3 fields", info)
				return
			}
			errCh <- err
		}()

		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		info := v3UploadInfo(10, 900, 2, 500)
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64), readBody(0, info))

		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	})

	t.Run("Version2", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() {
			info, err := c.SymbolUploadInfo()
			if err == nil && (info.DataTypeCount != 3 || info.MaxDynamicSymbols != 7 ||
				info.UsedDynamicSymbols != 5 || info.EncodingCodePage != 0) {
				errCh <- fmt.Errorf("info = %+v, want the v2 fields", info)
				return
			}
			errCh <- err
		}()

		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		rec := make([]byte, 24)
		binary.LittleEndian.PutUint32(rec[0:4], 10)
		binary.LittleEndian.PutUint32(rec[4:8], 900)
		binary.LittleEndian.PutUint32(rec[8:12], 3)
		binary.LittleEndian.PutUint32(rec[12:16], 500)
		binary.LittleEndian.PutUint32(rec[16:20], 7)
		binary.LittleEndian.PutUint32(rec[20:24], 5)
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+24), readBody(0, rec))

		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	})

	t.Run("Version1Fallback", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() {
			info, err := c.SymbolUploadInfo()
			if err == nil && (info.SymbolCount != 4 || info.SymbolSize != 100 || info.DataTypeCount != 0) {
				errCh <- fmt.Errorf("info = %+v, want the v1 fields", info)
				return
			}
			errCh <- err
		}()

		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8),
			readBody(uint32(ads.DeviceServiceNotSupported), nil))

		body = readRequestFrame(t, peer)
		hdr, _ = ams.Decode(body[:ams.HeaderSize])
		rec := make([]byte, 8)
		binary.LittleEndian.PutUint32(rec[0:4], 4)
		binary.LittleEndian.PutUint32(rec[4:8], 100)
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+8), readBody(0, rec))

		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	})

	t.Run("UnexpectedRecordSize", func(t *testing.T) {
		// A record of another length carries no known version.
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() {
			_, err := c.SymbolUploadInfo()
			errCh <- err
		}()

		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+12), readBody(0, make([]byte, 12)))

		err := <-errCh
		if err == nil || !strings.Contains(err.Error(), "unexpected record size") {
			t.Errorf("err = %v, want unexpected record size", err)
		}
	})
}

// TestUploadDataTypesFlow verifies the single-read data type upload: the
// upload-info record advertises the blob, one read at offset 0 carries it and
// the result feeds the DataTypes() cache.
func TestUploadDataTypesFlow(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	entries := []*symbol.DataTypeEntry{
		{EntryName: "ST_POINT", TypeName: "ST_POINT", BaseTypeID: ads.DtBigType,
			Size: 8, Flags: symbol.DataTypeFlagDataType},
		{EntryName: "E_COLOR", TypeName: "E_COLOR", BaseTypeID: ads.DtInt16,
			Size: 2, Flags: symbol.DataTypeFlagDataType | symbol.DataTypeFlagEnumInfos,
			Enums: []symbol.EnumInfo{{Name: "Red", Value: []byte{0, 0}}}},
	}
	blob := symbol.BuildDataTypeEntries(entries)

	type result struct {
		types []*symbol.DataTypeEntry
		err   error
	}
	resCh := make(chan result, 1)
	go func() {
		types, err := c.UploadDataTypes()
		resCh <- result{types: types, err: err}
	}()

	// Step 1: UPLOADINFO2 -> the version-3 record with the data type block.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize : ams.HeaderSize+4]); got != uint32(ads.IndexGroupSymbolUploadInfo2) {
		t.Fatalf("step 1 group = 0x%04X, want UPLOADINFO2", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64),
		readBody(0, v3UploadInfo(0, 0, uint32(len(entries)), uint32(len(blob)))))

	// Step 2: DT upload at offset 0 -> the whole blob in one read.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolDataTypeUpload) {
		t.Fatalf("step 2 group = 0x%04X, want DT_UPLOAD", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 0 {
		t.Errorf("step 2 offset = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != uint32(len(blob)) {
		t.Errorf("step 2 length = %d, want %d", got, len(blob))
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(blob)), readBody(0, blob))

	res := <-resCh
	if res.err != nil {
		t.Fatalf("UploadDataTypes: %v", res.err)
	}
	if len(res.types) != 2 {
		t.Fatalf("uploaded %d data types, want 2", len(res.types))
	}
	if res.types[0].EntryName != "ST_POINT" || res.types[0].BaseTypeID != ads.DtBigType {
		t.Errorf("first type = %+v, want ST_POINT", res.types[0])
	}
	if len(res.types[1].Enums) != 1 || res.types[1].Enums[0].Name != "Red" {
		t.Errorf("second type = %+v, want E_COLOR with the Red enumerator", res.types[1])
	}
	if got := c.DataTypes(); len(got) != 2 || got[0].EntryName != "ST_POINT" {
		t.Errorf("DataTypes() cache = %+v, want the uploaded table", got)
	}
}

// TestUploadDataTypesChunked verifies the chunked walk: a blob too large for
// one read is delivered entry-by-entry — each read resumes at the
// 0x80000000 entry offset after the entries parsed so far, and an entry split
// across chunks is re-read whole from its start.
func TestUploadDataTypesChunked(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	// Many small entries: the blob stays above the 65536-byte chunking
	// threshold while every entry stays far below one chunk.
	var entries []*symbol.DataTypeEntry
	for i := range 2000 {
		entries = append(entries, &symbol.DataTypeEntry{
			EntryName: fmt.Sprintf("T%04d", i), TypeName: "INT", BaseTypeID: ads.DtInt16,
			Size: 2, Flags: symbol.DataTypeFlagDataType,
		})
	}
	blob := symbol.BuildDataTypeEntries(entries)
	if len(blob) < 65536 {
		t.Fatalf("blob = %d bytes, want at least 65536 (the chunking threshold)", len(blob))
	}

	old := dataTypeUploadChunkSize
	dataTypeUploadChunkSize = 65536
	defer func() { dataTypeUploadChunkSize = old }()

	type result struct {
		types []*symbol.DataTypeEntry
		err   error
	}
	resCh := make(chan result, 1)
	go func() {
		types, err := c.UploadDataTypes()
		resCh <- result{types: types, err: err}
	}()

	// Step 1: UPLOADINFO2 -> the version-3 record.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64),
		readBody(0, v3UploadInfo(0, 0, uint32(len(entries)), uint32(len(blob)))))

	// The walk: chunk by chunk, resuming at the entry offset. The fake
	// server mirrors the real one — the response may split an entry; the
	// client re-reads it from its start.
	for count := uint32(0); count < uint32(len(entries)); {
		body := readRequestFrame(t, peer)
		hdr, _ = ams.Decode(body[:ams.HeaderSize])
		req := body[ams.HeaderSize:]
		if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolDataTypeUpload) {
			t.Fatalf("group = 0x%04X, want DT_UPLOAD", got)
		}
		offset := binary.LittleEndian.Uint32(req[4:8])
		if offset&0x80000000 == 0 || offset&0x7FFFFFFF != count {
			t.Fatalf("resume offset = 0x%08X, want 0x8000%08X", offset, count)
		}
		// The server returns the blob from the resume entry on, capped at
		// one chunk (possibly splitting an entry).
		start, ok := symbol.StreamOffsetAfterEntries(blob, count)
		if !ok {
			t.Fatalf("stream walk failed at entry %d", count)
		}
		end := start + int(dataTypeUploadChunkSize)
		if end > len(blob) {
			end = len(blob)
		}
		writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+(end-start)),
			readBody(0, blob[start:end]))

		parsed, _ := symbol.ParseDataTypeEntriesPrefix(blob[start:end])
		if len(parsed) == 0 {
			t.Fatalf("chunk at entry %d parsed no complete entry", count)
		}
		count += uint32(len(parsed))
	}

	res := <-resCh
	if res.err != nil {
		t.Fatalf("UploadDataTypes(chunked): %v", res.err)
	}
	if len(res.types) != len(entries) {
		t.Fatalf("uploaded %d data types, want %d", len(res.types), len(entries))
	}
	for i := range res.types {
		if res.types[i].EntryName != fmt.Sprintf("T%04d", i) {
			t.Fatalf("type %d = %q, want T%04d", i, res.types[i].EntryName, i)
		}
	}
}

// TestUploadDataTypesEmpty verifies that an empty data type table yields nil
// without touching the DT upload index group.
func TestUploadDataTypesEmpty(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		types, err := c.UploadDataTypes()
		if err == nil && types != nil {
			errCh <- fmt.Errorf("types = %+v, want nil", types)
			return
		}
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64),
		readBody(0, v3UploadInfo(0, 0, 0, 0)))

	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	// No DT upload request may follow the empty record.
	_ = peer.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := peer.Read(make([]byte, 1)); err == nil {
		t.Error("unexpected DT upload request on the wire")
	}
}

// TestUploadDataTypesStall verifies the walk's stall guard: a chunk that
// carries no complete entry stops the upload with an error instead of
// spinning.
func TestUploadDataTypesStall(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.UploadDataTypes()
		errCh <- err
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	// Advertise a chunked block, then answer the first DT read with bytes
	// that complete no entry.
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64),
		readBody(0, v3UploadInfo(0, 0, 10, 200000)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+10), readBody(0, make([]byte, 10)))

	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Errorf("err = %v, want the stall error", err)
	}
}

// TestSymbolWriteStringNonStringType verifies that writing a Go string to a
// non-string symbol fails at encoding time instead of sending garbage.
func TestSymbolWriteStringNonStringType(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symCh := make(chan *Symbol, 1)
	go func() {
		symbol, err := c.NewSymbol("MAIN.nCounter")
		if err == nil {
			symCh <- symbol
		}
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	entry := symbolEntry("MAIN.nCounter", "UDINT", "", 1, 2, 4, ads.DtUInt32, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
	symbol := <-symCh

	// EncodeString refuses non-string types — no write request may follow.
	if err := symbol.WriteString("42"); err == nil {
		t.Error("WriteString on a UDINT symbol err = nil, want error")
	}
	peer.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	tcp := make([]byte, ams.TcpHeaderSize)
	if _, err := io.ReadFull(peer, tcp); err == nil {
		t.Error("unexpected request after the encoding error")
	}
}

// TestSymbolValueBitSizeZero covers the bit-symbol convention: Size 0 means
// one bit, and Value() reads a single byte for it.
func TestSymbolValueBitSizeZero(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symCh := make(chan *Symbol, 1)
	go func() {
		symbol, err := c.NewSymbol("MAIN.bFlag")
		if err == nil {
			symCh <- symbol
		}
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	// A bit symbol: BOOL with Size 0.
	entry := symbolEntry("MAIN.bFlag", "BOOL", "", 1, 3, 0, ads.DtBit, 0)
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
	symbol := <-symCh

	// Value: HNDBYNAME -> handle, then a one-byte read of the value.
	valCh := make(chan any, 1)
	go func() {
		v, err := symbol.Value()
		if err != nil {
			t.Errorf("Value: %v", err)
		}
		valCh <- v
	}()

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(6)))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	req := body[ams.HeaderSize:]
	if hdr.CommandID != ads.CmdRead {
		t.Errorf("CommandID = 0x%04X, want Read", hdr.CommandID)
	}
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("group = 0x%04X, want VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 1 {
		t.Errorf("read length = %d, want 1 (bit symbols read one byte)", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+1), readBody(0, []byte{1}))

	if v := <-valCh; v != true {
		t.Errorf("Value() = %v (%T), want true", v, v)
	}
}

// TestSymbolHandleByNameErrors covers the handle-resolution failures: a dead
// transport and a response whose handle field does not fit the body.
func TestSymbolHandleByNameErrors(t *testing.T) {
	t.Run("closed peer", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)
		peer.Close()

		if _, err := c.SymbolHandleByName("MAIN.x"); err == nil {
			t.Error("SymbolHandleByName err = nil, want transport error")
		}
	})

	t.Run("short body", func(t *testing.T) {
		c, peer := newPipeClient(t)
		startReader(c)

		errCh := make(chan error, 1)
		go func() {
			h, err := c.SymbolHandleByName("MAIN.x")
			errCh <- err
			_ = h
		}()

		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		// err(4) + length(4) + handle — but the body stops before the handle.
		writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 8),
			readBody(uint32(ads.NoError), nil))
		if err := <-errCh; err == nil {
			t.Error("SymbolHandleByName err = nil, want short-response error")
		}
	})
}

// TestSymbolHandleByNameShortData covers the data-length validation of the
// handle resolution: a body too short even for the length field must fail
// in dataFrom rather than index past the body.
func TestSymbolHandleByNameShortData(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		h, err := c.SymbolHandleByName("MAIN.x")
		errCh <- err
		_ = h
	}()

	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	// Only the error field: not even the response length field follows.
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 4),
		le32(uint32(ads.NoError)))
	if err := <-errCh; err == nil {
		t.Error("SymbolHandleByName err = nil, want short-response error")
	}
}

/* ===================== RPC METHOD INVOCATION ===================== */

// TestInvokeRpcMethodRequest drives the RPC wire flow: the access path
// "MAIN#M_Add" is resolved via ADSIGRP_SYM_HNDBYNAME, then the call is a
// Read/Write command on ADSIGRP_SYM_VALBYHND. The second call must reuse the
// cached handle.
func TestInvokeRpcMethodRequest(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	readBuf := make([]byte, 4)
	writeData := make([]byte, 8)
	binary.LittleEndian.PutUint32(writeData[0:4], 3)
	binary.LittleEndian.PutUint32(writeData[4:8], 4)

	type result struct{ err error }
	resCh := make(chan result, 1)
	go func() {
		resCh <- result{c.InvokeRpcMethod("MAIN", "M_Add", readBuf, writeData)}
	}()

	// First request: HNDBYNAME on the access path "MAIN#M_Add".
	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdReadWrite {
		t.Fatalf("CommandID = 0x%04X, want CmdReadWrite", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolHandleByName) {
		t.Errorf("index group = 0x%04X, want ADSIGRP_SYM_HNDBYNAME", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4 {
		t.Errorf("read length = %d, want 4 (handle size)", got)
	}
	if got := symbol.NameFromRequest(req[16:]); got != "MAIN#M_Add" {
		t.Errorf("access path = %q, want MAIN#M_Add", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(42)))

	// Second request: Read/Write on VALBYHND with the returned handle.
	body = readRequestFrame(t, peer)
	hdr, err = ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("index group = 0x%04X, want ADSIGRP_SYM_VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 42 {
		t.Errorf("index offset = %d, want the resolved handle 42", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); got != 4 {
		t.Errorf("read length = %d, want 4", got)
	}
	if got := binary.LittleEndian.Uint32(req[12:16]); got != 8 {
		t.Errorf("write length = %d, want 8", got)
	}
	if binary.LittleEndian.Uint32(req[16:20]) != 3 || binary.LittleEndian.Uint32(req[20:24]) != 4 {
		t.Error("write data does not carry the in-parameters")
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))

	res := <-resCh
	if res.err != nil {
		t.Fatalf("InvokeRpcMethod: %v", res.err)
	}
	if got := binary.LittleEndian.Uint32(readBuf); got != 7 {
		t.Errorf("readBuf = %d, want the return value 7", got)
	}

	// Second call: the cached handle skips HNDBYNAME — a single
	// Read/Write command on VALBYHND.
	resCh = make(chan result, 1)
	go func() {
		resCh <- result{c.InvokeRpcMethod("MAIN", "M_Add", readBuf, writeData)}
	}()
	body = readRequestFrame(t, peer)
	hdr, err = ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("cached call index group = 0x%04X, want ADSIGRP_SYM_VALBYHND (no HNDBYNAME)", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))
	if res := <-resCh; res.err != nil {
		t.Fatalf("cached InvokeRpcMethod: %v", res.err)
	}
}

// TestInvokeRpcMethodValidation checks the argument validation: empty symbol
// path or method name are rejected without sending anything.
func TestInvokeRpcMethodValidation(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	if err := c.InvokeRpcMethod("", "M_Add", nil, nil); err == nil {
		t.Error("empty symbol path: err = nil, want an error")
	}
	if err := c.InvokeRpcMethod("MAIN", "", nil, nil); err == nil {
		t.Error("empty method name: err = nil, want an error")
	}

	// Nothing must have reached the wire.
	_ = peer.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	var tcp [ams.TcpHeaderSize]byte
	if _, err := io.ReadFull(peer, tcp[:]); err == nil {
		t.Error("validation error still sent a request")
	}
}

// TestInvokeRpcMethodProperty covers the official RpcInvokeParser convention:
// a "__get"/"__set" prefixed method name addresses the property symbol
// "path#Name" — the prefix is stripped from the access path, and get vs set
// is the write data (none for a get, the marshalled value for a set).
func TestInvokeRpcMethodProperty(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	type result struct{ err error }

	// __getSetpoint: HNDBYNAME on "fb#Setpoint" (prefix stripped), then a
	// Read/Write on the handle with empty write data — a get.
	out := make([]byte, 4)
	resCh := make(chan result, 1)
	go func() { resCh <- result{c.InvokeRpcMethod("fb", "__getSetpoint", out, nil)} }()

	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	req := body[ams.HeaderSize:]
	if got := symbol.NameFromRequest(req[16:]); got != "fb#Setpoint" {
		t.Errorf("access path = %q, want fb#Setpoint (prefix stripped)", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(7)))

	body = readRequestFrame(t, peer)
	hdr, err = ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("index group = 0x%04X, want ADSIGRP_SYM_VALBYHND", got)
	}
	if got := binary.LittleEndian.Uint32(req[12:16]); got != 0 {
		t.Errorf("write length = %d, want 0 (a get carries no write data)", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(42)))

	res := <-resCh
	if res.err != nil {
		t.Fatalf("get: %v", res.err)
	}
	if got := binary.LittleEndian.Uint32(out); got != 42 {
		t.Errorf("get result = %d, want 42", got)
	}

	// __setSetpoint: the cached handle skips HNDBYNAME — a single Read/Write
	// on VALBYHND carrying the marshalled value.
	in := make([]byte, 4)
	binary.LittleEndian.PutUint32(in, 99)
	resCh = make(chan result, 1)
	go func() { resCh <- result{c.InvokeRpcMethod("fb", "__setSetpoint", nil, in)} }()

	body = readRequestFrame(t, peer)
	hdr, err = ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	req = body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolValueByHandle) {
		t.Errorf("set index group = 0x%04X, want ADSIGRP_SYM_VALBYHND (cached handle)", got)
	}
	if got := binary.LittleEndian.Uint32(req[12:16]); got != 4 {
		t.Errorf("set write length = %d, want 4", got)
	}
	if got := binary.LittleEndian.Uint32(req[16:20]); got != 99 {
		t.Errorf("set write data = %d, want 99", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 4), readBody(0, nil))
	if res := <-resCh; res.err != nil {
		t.Fatalf("set: %v", res.err)
	}

	// Degenerate accessor name: "__get" alone has an empty property name.
	if err := c.InvokeRpcMethod("fb", "__get", out, nil); err == nil {
		t.Error("__get with empty property name: err = nil, want an error")
	}
}

// TestSymbolDownloadRequest covers client.DownloadSymbols: a single Write
// command on ADSIGRP_SYM_DOWNLOAD (0xF00A) carrying the download payload
// (upload-info header + AdsSymbolEntry blob), the reverse of UploadSymbols.
func TestSymbolDownloadRequest(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	symbols := []SymbolInfo{
		{Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 5, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"},
		{Name: "MAIN.injected", IndexGroup: 1, IndexOffset: 200, Size: 2, DataType: ads.DtInt16, Type: "INT"},
	}
	wantPayload := symbol.BuildDownloadPayload(symbols)

	errCh := make(chan error, 1)
	go func() { errCh <- c.DownloadSymbols(symbols) }()

	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if hdr.CommandID != ads.CmdWrite {
		t.Errorf("command = 0x%04X, want CmdWrite (0x%04X)", hdr.CommandID, ads.CmdWrite)
	}
	req := body[ams.HeaderSize:]
	if got := binary.LittleEndian.Uint32(req[0:4]); got != uint32(ads.IndexGroupSymbolDownload) {
		t.Errorf("index group = 0x%04X, want ADSIGRP_SYM_DOWNLOAD (0xF00A)", got)
	}
	if got := binary.LittleEndian.Uint32(req[4:8]); got != 0 {
		t.Errorf("index offset = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(req[8:12]); uint32(len(req)-12) != got {
		t.Errorf("write length = %d, want %d", got, len(req)-12)
	}
	if got := req[12:]; !bytes.Equal(got, wantPayload) {
		t.Errorf("write payload = %x, want %x", got, wantPayload)
	}

	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))
	if err := <-errCh; err != nil {
		t.Fatalf("DownloadSymbols: %v", err)
	}
}

// TestSymbolDownloadServerError checks that a rejected download surfaces the
// server's error code (e.g. DeviceInvalidData for a malformed payload).
func TestSymbolDownloadServerError(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() {
		errCh <- c.DownloadSymbols([]SymbolInfo{
			{Name: "MAIN.a", IndexGroup: 1, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"},
		})
	}()

	body := readRequestFrame(t, peer)
	hdr, err := ams.Decode(body[:ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	writeResponse(t, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4),
		writeBody(uint32(ads.DeviceInvalidData)))

	err = <-errCh
	if err == nil {
		t.Fatal("DownloadSymbols err = nil, want the server error")
	}
	var se *StatusError
	if !errors.As(err, &se) || se.Code != ads.DeviceInvalidData {
		t.Errorf("err = %v, want StatusError DeviceInvalidData", err)
	}
}

// TestSubscribeAllRequest covers the bulk subscription helper: the table is
// enumerated with the upload flow, then one AddDeviceNotification is
// registered per symbol (raw address, size from the record), skipping the
// RPC method entries.
func TestSubscribeAllRequest(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	blob := symbol.BuildEntries([]symbol.Symbol{
		{Name: "MAIN.a", IndexGroup: 1, IndexOffset: 0, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"},
		{Name: "FB#M_Add", DataType: ads.DtBigType, Type: "RPC"}, // RPC entry: (0,0)
		{Name: "MAIN.flag", IndexGroup: 1, IndexOffset: 8, Size: 0, DataType: ads.DtBit, Type: "BOOL"},
	})

	type result struct {
		handles []uint32
		err     error
	}
	resCh := make(chan result, 1)
	go func() {
		handles, err := c.SubscribeAll(ads.AdsTransServerOnCha, 50*time.Millisecond, 0,
			func(DeviceNotification) {})
		resCh <- result{handles, err}
	}()

	// Step 1: UPLOADINFO2 -> the version-3 record.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize:][:4]); got != uint32(ads.IndexGroupSymbolUploadInfo2) {
		t.Fatalf("step 1 group = 0x%04X, want UPLOADINFO2", got)
	}
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+64),
		readBody(0, v3UploadInfo(3, uint32(len(blob)), 0, 0)))

	// Step 2: UPLOAD.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(blob)), readBody(0, blob))

	// Step 3: MAIN.a — raw address (1,0), length 4, ONCHA, 50 ms max delay.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdAddNotification {
		t.Fatalf("step 3 command = 0x%04X, want AddNotification", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if g := binary.LittleEndian.Uint32(req[0:4]); g != 1 {
		t.Errorf("step 3 group = %d, want 1", g)
	}
	if g := binary.LittleEndian.Uint32(req[4:8]); g != 0 {
		t.Errorf("step 3 offset = %d, want 0", g)
	}
	if g := binary.LittleEndian.Uint32(req[8:12]); g != 4 {
		t.Errorf("step 3 length = %d, want 4", g)
	}
	if m := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16])); m != ads.AdsTransServerOnCha {
		t.Errorf("step 3 mode = %d, want ONCHA", m)
	}
	if g := binary.LittleEndian.Uint32(req[16:20]); g != 500000 {
		t.Errorf("step 3 max delay = %d ticks, want 500000 (50 ms)", g)
	}
	respBody := append(le32(uint32(ads.NoError)), le32(42)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(respBody)), respBody)

	// Step 4: MAIN.flag — the RPC entry in between is skipped; the bit
	// symbol registers with length 1 (the smallest meaningful sample).
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdAddNotification {
		t.Fatalf("step 4 command = 0x%04X, want AddNotification", hdr.CommandID)
	}
	req = body[ams.HeaderSize:]
	if g := binary.LittleEndian.Uint32(req[0:4]); g != 1 {
		t.Errorf("step 4 group = %d, want 1", g)
	}
	if g := binary.LittleEndian.Uint32(req[4:8]); g != 8 {
		t.Errorf("step 4 offset = %d, want 8", g)
	}
	if g := binary.LittleEndian.Uint32(req[8:12]); g != 1 {
		t.Errorf("step 4 length = %d, want 1 (bit symbol)", g)
	}
	respBody = append(le32(uint32(ads.NoError)), le32(43)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(respBody)), respBody)

	res := <-resCh
	if res.err != nil {
		t.Fatalf("SubscribeAll: %v", res.err)
	}
	if len(res.handles) != 2 || res.handles[0] != 42 || res.handles[1] != 43 {
		t.Errorf("handles = %v, want [42 43] (RPC entry skipped)", res.handles)
	}
}

// TestSubscribeAllRollback checks the failure path: when a registration
// fails midway, everything registered so far is deleted again and the error
// surfaces.
func TestSubscribeAllRollback(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	blob := symbol.BuildEntries([]symbol.Symbol{
		{Name: "MAIN.a", IndexGroup: 1, IndexOffset: 0, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"},
		{Name: "MAIN.bad", IndexGroup: 1, IndexOffset: 20, Size: 1 << 20, DataType: ads.DtUInt32, Type: "UDINT"},
	})

	errCh := make(chan error, 1)
	go func() {
		_, err := c.SubscribeAll(ads.AdsTransServerOnCha, 0, 0, func(DeviceNotification) {})
		errCh <- err
	}()

	// Upload flow.
	body := readRequestFrame(t, peer)
	hdr, _ := ams.Decode(body[:ams.HeaderSize])
	infoBody := make([]byte, 8)
	binary.LittleEndian.PutUint32(infoBody[0:4], 2)
	binary.LittleEndian.PutUint32(infoBody[4:8], uint32(len(blob)))
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 16), readBody(0, infoBody))

	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(blob)), readBody(0, blob))

	// First registration succeeds (handle 7).
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	respBody := append(le32(uint32(ads.NoError)), le32(7)...)
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(respBody)), respBody)

	// Second registration is rejected (oversized notification).
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	writeResponse(t, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, 4),
		writeBody(uint32(ads.DeviceInvalidWatchsize)))

	// Rollback: handle 7 is deleted again.
	body = readRequestFrame(t, peer)
	hdr, _ = ams.Decode(body[:ams.HeaderSize])
	if hdr.CommandID != ads.CmdDeleteNotification {
		t.Fatalf("rollback command = 0x%04X, want DeleteNotification", hdr.CommandID)
	}
	req := body[ams.HeaderSize:]
	if g := binary.LittleEndian.Uint32(req[0:4]); g != 7 {
		t.Errorf("rollback handle = %d, want 7", g)
	}
	writeResponse(t, peer, respHeader(ads.CmdDeleteNotification, hdr.InvokeID, 0, 4), writeBody(0))

	err := <-errCh
	if err == nil {
		t.Fatal("SubscribeAll err = nil, want the server error")
	}
	var se *StatusError
	if !errors.As(err, &se) || se.Code != ads.DeviceInvalidWatchsize {
		t.Errorf("err = %v, want StatusError DeviceInvalidWatchsize", err)
	}
}

// TestUnsubscribeAllRequest covers UnsubscribeAll: one delete per handle,
// attempted in order; the first error surfaces after all were tried.
func TestUnsubscribeAllRequest(t *testing.T) {
	c, peer := newPipeClient(t)
	startReader(c)

	errCh := make(chan error, 1)
	go func() { errCh <- c.UnsubscribeAll([]uint32{11, 12}) }()

	for _, want := range []uint32{11, 12} {
		body := readRequestFrame(t, peer)
		hdr, _ := ams.Decode(body[:ams.HeaderSize])
		if hdr.CommandID != ads.CmdDeleteNotification {
			t.Fatalf("command = 0x%04X, want DeleteNotification", hdr.CommandID)
		}
		req := body[ams.HeaderSize:]
		if g := binary.LittleEndian.Uint32(req[0:4]); g != want {
			t.Errorf("deleted handle = %d, want %d", g, want)
		}
		writeResponse(t, peer, respHeader(ads.CmdDeleteNotification, hdr.InvokeID, 0, 4), writeBody(0))
	}

	if err := <-errCh; err != nil {
		t.Fatalf("UnsubscribeAll: %v", err)
	}
}
