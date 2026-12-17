package server_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/server"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// newTestSymbolicServer returns a SymbolicServer with the logger redirected
// to a temp dir. Like newTestServer it is not started.
func newTestSymbolicServer(t *testing.T, name string) *server.SymbolicServer {
	t.Helper()
	logger.GetLogger(t.TempDir(), 7)
	return server.NewSymbolicServer(25000, name)
}

// handleSym sends req to the SymbolicServer and requires a well-formed,
// error-free response (uses the SymbolicServer HandlePacket override).
func handleSym(t *testing.T, ss *server.SymbolicServer, req []byte) (*ams.Header, []byte) {
	t.Helper()
	resp, err := ss.HandlePacket(req)
	if err != nil {
		t.Fatalf("HandlePacket: %v", err)
	}
	if resp == nil {
		t.Fatal("HandlePacket returned no response")
	}
	return parseResp(t, resp)
}

// rwPayload assembles a ReadWrite request payload: index group (4) + index
// offset (4) + read length (4) + write length (4) + write data.
func rwPayload(group, offset, readLen uint32, writeData []byte) []byte {
	payload := make([]byte, 16+len(writeData))
	binary.LittleEndian.PutUint32(payload[0:4], group)
	binary.LittleEndian.PutUint32(payload[4:8], offset)
	binary.LittleEndian.PutUint32(payload[8:12], readLen)
	binary.LittleEndian.PutUint32(payload[12:16], uint32(len(writeData)))
	copy(payload[16:], writeData)
	return payload
}

// rPayload assembles a Read request payload: index group (4) + index offset
// (4) + length (4).
func rPayload(group, offset, length uint32) []byte {
	payload := make([]byte, 12)
	binary.LittleEndian.PutUint32(payload[0:4], group)
	binary.LittleEndian.PutUint32(payload[4:8], offset)
	binary.LittleEndian.PutUint32(payload[8:12], length)
	return payload
}

// wPayload assembles a Write request payload: index group (4) + index offset
// (4) + length (4) + data.
func wPayload(group, offset uint32, data []byte) []byte {
	payload := make([]byte, 12+len(data))
	binary.LittleEndian.PutUint32(payload[0:4], group)
	binary.LittleEndian.PutUint32(payload[4:8], offset)
	binary.LittleEndian.PutUint32(payload[8:12], uint32(len(data)))
	copy(payload[12:], data)
	return payload
}

// symReq builds a NUL-terminated name for a symbol request.
func symReq(name string) []byte {
	return append([]byte(name), 0)
}

func TestSymbolicServerHandleByName(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nCounter", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	// Known name returns a non-zero handle.
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.nCounter"))))

	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[4:8]); got != 4 {
		t.Errorf("data length = %d, want 4", got)
	}
	if h := binary.LittleEndian.Uint32(body[8:12]); h == 0 {
		t.Error("handle = 0, want a non-zero handle")
	}

	// Unknown name returns DeviceSymbolNotFound.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.missing"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceSymbolNotFound) {
		t.Errorf("unknown name result = 0x%04X, want DeviceSymbolNotFound", got)
	}
}

func TestSymbolicServerInfoByNameEx(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.greeting", IndexGroup: 1000, IndexOffset: 6,
		Size: 16, DataType: ads.DtString, Type: "STRING",
		Comment: "a test string", Flags: ads.SymbolFlagReadOnly,
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolInfoByNameEx), 0, 0, symReq("MAIN.greeting"))))

	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("result = 0x%04X, want NoError", got)
	}

	entryLen := binary.LittleEndian.Uint32(body[4:8])
	entry := body[8 : 8+entryLen]

	// Parse the AdsSymbolEntry header.
	if len(entry) < ads.SymbolEntryHeaderSize {
		t.Fatalf("entry too short: %d bytes", len(entry))
	}
	if got := binary.LittleEndian.Uint32(entry[0:4]); got != entryLen {
		t.Errorf("entryLength = %d, want %d", got, entryLen)
	}
	if got := binary.LittleEndian.Uint32(entry[4:8]); got != 1000 {
		t.Errorf("indexGroup = %d, want 1000", got)
	}
	if got := binary.LittleEndian.Uint32(entry[8:12]); got != 6 {
		t.Errorf("indexOffset = %d, want 6", got)
	}
	if got := binary.LittleEndian.Uint32(entry[12:16]); got != 16 {
		t.Errorf("size = %d, want 16", got)
	}
	if got := binary.LittleEndian.Uint32(entry[16:20]); got != uint32(ads.DtString) {
		t.Errorf("dataType = %d, want DtString", got)
	}
	if got := binary.LittleEndian.Uint32(entry[20:24]); got != ads.SymbolFlagReadOnly {
		t.Errorf("flags = %d, want SymbolFlagReadOnly", got)
	}

	nameLen := int(binary.LittleEndian.Uint16(entry[24:26]))
	typeLen := int(binary.LittleEndian.Uint16(entry[26:28]))
	commentLen := int(binary.LittleEndian.Uint16(entry[28:30]))
	if nameLen != len("MAIN.greeting") || typeLen != len("STRING") || commentLen != len("a test string") {
		t.Errorf("string lengths = %d/%d/%d, want %d/%d/%d",
			nameLen, typeLen, commentLen, len("MAIN.greeting"), len("STRING"), len("a test string"))
	}

	off := ads.SymbolEntryHeaderSize
	if got := string(entry[off : off+nameLen]); got != "MAIN.greeting" {
		t.Errorf("name = %q, want MAIN.greeting", got)
	}
	off += nameLen + 1
	if got := string(entry[off : off+typeLen]); got != "STRING" {
		t.Errorf("type = %q, want STRING", got)
	}
	off += typeLen + 1
	if got := string(entry[off : off+commentLen]); got != "a test string" {
		t.Errorf("comment = %q, want 'a test string'", got)
	}
}

func TestSymbolicServerInfoByNameExNotFound(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolInfoByNameEx), 0, 0, symReq("MAIN.missing"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceSymbolNotFound) {
		t.Errorf("result = 0x%04X, want DeviceSymbolNotFound", got)
	}
}

func TestSymbolicServerValueByHandle(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	var written []byte
	var wroteGroup, wroteOffset uint32
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		if g == 1000 && o == 1 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, 42)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode {
		if g == 1000 && o == 1 {
			written = append([]byte(nil), data...)
			wroteGroup, wroteOffset = g, o
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	// Obtain a handle.
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	// Read through the handle: OnRead must be called at the symbol's address.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("read result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint16(body[8:10]); got != 42 {
		t.Errorf("read value = %d, want 42", got)
	}

	// Write through the handle: OnWrite must be called at the symbol's address.
	newVal := []byte{0x34, 0x12}
	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 3,
		wPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, newVal)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("write result = 0x%04X, want NoError", got)
	}
	if wroteGroup != 1000 || wroteOffset != 1 {
		t.Errorf("OnWrite called at (%d,%d), want (1000,1)", wroteGroup, wroteOffset)
	}
	if len(written) != 2 || binary.LittleEndian.Uint16(written) != 0x1234 {
		t.Errorf("OnWrite data = % X, want 34 12", written)
	}
}

func TestSymbolicServerValueByHandleInvalid(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode { return ads.NoError }
	ss.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode { return ads.NoError }

	// Reading an unknown handle returns DeviceInvalidOffset.
	_, body := handleSym(t, ss, buildReq(ads.CmdRead, 1,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), 999999, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("read invalid handle result = 0x%04X, want DeviceInvalidOffset", got)
	}

	// Writing an unknown handle returns DeviceInvalidOffset.
	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(uint32(ads.IndexGroupSymbolValueByHandle), 999999, []byte{1, 2})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("write invalid handle result = 0x%04X, want DeviceInvalidOffset", got)
	}
}

func TestSymbolicServerValueByHandleOversizedLength(t *testing.T) {
	// Reads larger than a packet can never be answered: reject the bogus
	// length with DeviceInvalidSize instead of allocating.
	ss := newTestSymbolicServer(t, "Test")
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		t.Error("OnRead must not be called for an oversized length")
		return ads.NoError
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, ams.MaxPacketSize+1)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("read result = 0x%04X, want DeviceInvalidSize", got)
	}

	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, ams.MaxPacketSize+1, []byte{1, 2})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("read/write result = 0x%04X, want DeviceInvalidSize", got)
	}
}

func TestSymbolicServerValueNoCallbacks(t *testing.T) {
	// A symbol whose address has no data callbacks: reads, writes and
	// read-write must answer DeviceInvalidOffset rather than panic.
	ss := newTestSymbolicServer(t, "Test")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("read result = 0x%04X, want DeviceInvalidOffset", got)
	}

	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 3,
		wPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, []byte{1, 2})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("write result = 0x%04X, want DeviceInvalidOffset", got)
	}

	// Read-write with no callbacks at all: the write side of the fallback
	// hits its own DeviceInvalidOffset.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 4,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2, []byte{1, 2})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("read/write result = 0x%04X, want DeviceInvalidOffset", got)
	}

	// With only a write callback the fallback write succeeds and the read
	// side then hits its DeviceInvalidOffset.
	ss.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode { return ads.NoError }
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 5,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2, []byte{1, 2})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("read/write (write-only) result = 0x%04X, want DeviceInvalidOffset", got)
	}
}

func TestSymbolicServerReleaseShortRequest(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// A release request whose handle field is shorter than 4 bytes is
	// rejected.
	_, body := handleSym(t, ss, buildReq(ads.CmdWrite, 1,
		wPayload(uint32(ads.IndexGroupSymbolReleaseHandle), 0, []byte{1, 2})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("release result = 0x%04X, want DeviceInvalidSize", got)
	}
}

func TestSymbolicServerSymbolVersionBounds(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// Zero and oversized reads of ADSIGRP_SYM_VERSION are rejected; a
	// plausible length returns the version byte zero-padded.
	for _, length := range []uint32{0, ams.MaxPacketSize + 1} {
		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 1,
			rPayload(uint32(ads.IndexGroupSymbolVersion), 0, length)))
		if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
			t.Errorf("version read length %d result = 0x%04X, want DeviceInvalidSize", length, got)
		}
	}
}

func TestSymbolicServerOnReadSymbol(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// OnRead must NOT be called for symbol reads once OnReadSymbol is set.
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		t.Error("OnRead should not be called when OnReadSymbol is set")
		return ads.NoError
	}
	ss.OnReadSymbol = func(sym server.Symbol, buf []byte) ads.ErrorCode {
		if sym.Name != "MAIN.value" || sym.IndexGroup != 1 || sym.IndexOffset != 1 {
			t.Errorf("OnReadSymbol sym = %+v, want MAIN.value at (1,1)", sym)
		}
		binary.LittleEndian.PutUint16(buf, 99)
		return ads.NoError
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("read result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint16(body[8:10]); got != 99 {
		t.Errorf("read value = %d, want 99", got)
	}
}

func TestSymbolicServerOnWriteSymbol(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	var gotName string
	var gotData []byte
	// OnWrite must NOT be called for symbol writes once OnWriteSymbol is set.
	ss.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode {
		t.Error("OnWrite should not be called when OnWriteSymbol is set")
		return ads.NoError
	}
	ss.OnWriteSymbol = func(sym server.Symbol, data []byte) ads.ErrorCode {
		gotName = sym.Name
		gotData = append([]byte(nil), data...)
		return ads.NoError
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, []byte{0x78, 0x56})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("write result = 0x%04X, want NoError", got)
	}
	if gotName != "MAIN.value" {
		t.Errorf("OnWriteSymbol sym.Name = %q, want MAIN.value", gotName)
	}
	if len(gotData) != 2 || binary.LittleEndian.Uint16(gotData) != 0x5678 {
		t.Errorf("OnWriteSymbol data = % X, want 78 56", gotData)
	}
}

func TestSymbolicServerOnReadWriteSymbol(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// None of the other callbacks may run for a Read/Write command once
	// OnReadWriteSymbol is set.
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		t.Error("OnRead should not be called when OnReadWriteSymbol is set")
		return ads.NoError
	}
	ss.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode {
		t.Error("OnWrite should not be called when OnReadWriteSymbol is set")
		return ads.NoError
	}
	ss.OnReadSymbol = func(sym server.Symbol, buf []byte) ads.ErrorCode {
		t.Error("OnReadSymbol should not be called when OnReadWriteSymbol is set")
		return ads.NoError
	}
	ss.OnWriteSymbol = func(sym server.Symbol, data []byte) ads.ErrorCode {
		t.Error("OnWriteSymbol should not be called when OnReadWriteSymbol is set")
		return ads.NoError
	}

	var gotSym server.Symbol
	var gotWrite []byte
	ss.OnReadWriteSymbol = func(sym server.Symbol, readBuf, writeData []byte) ads.ErrorCode {
		gotSym = sym
		gotWrite = append([]byte(nil), writeData...)
		binary.LittleEndian.PutUint32(readBuf, binary.LittleEndian.Uint32(writeData)*2)
		return ads.NoError
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.doubler", IndexGroup: 1, IndexOffset: 3,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.doubler"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	// Read/Write on VALBYHND: write 3, read back 3*2 = 6.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 4, []byte{0x03, 0x00, 0x00, 0x00})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[8:12]); got != 6 {
		t.Errorf("read value = %d, want 6 (write * 2)", got)
	}
	if gotSym.Name != "MAIN.doubler" || gotSym.IndexGroup != 1 || gotSym.IndexOffset != 3 {
		t.Errorf("OnReadWriteSymbol sym = %+v, want MAIN.doubler at (1,3)", gotSym)
	}
	if len(gotWrite) != 4 || binary.LittleEndian.Uint32(gotWrite) != 3 {
		t.Errorf("OnReadWriteSymbol writeData = % X, want 03 00 00 00", gotWrite)
	}

	// Unknown handle returns DeviceInvalidOffset.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), 9999, 4, []byte{0x01})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("unknown handle result = 0x%04X, want DeviceInvalidOffset", got)
	}
}

func TestSymbolicServerValueByReadWriteFallback(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// Without OnReadWriteSymbol the server must compose write-then-read from
	// the symbol read/write callbacks.
	var stored uint32
	ss.OnWriteSymbol = func(sym server.Symbol, data []byte) ads.ErrorCode {
		if len(data) < 4 {
			return ads.DeviceInvalidSize
		}
		stored = binary.LittleEndian.Uint32(data)
		return ads.NoError
	}
	ss.OnReadSymbol = func(sym server.Symbol, buf []byte) ads.ErrorCode {
		binary.LittleEndian.PutUint32(buf, stored)
		return ads.NoError
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1, IndexOffset: 1,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	// Write 0x11223344 and read it back in one command.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 4, []byte{0x44, 0x33, 0x22, 0x11})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[8:12]); got != 0x11223344 {
		t.Errorf("read value = 0x%08X, want 0x11223344", got)
	}

	// A read-only Read/Write (no write data) must not invoke the write path.
	stored = 0x55667788
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 4, nil)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("read-only result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[8:12]); got != 0x55667788 {
		t.Errorf("read value = 0x%08X, want 0x55667788", got)
	}
}

func TestSymbolicServerReleaseHandle(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode { return ads.NoError }
	ss.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode { return ads.NoError }
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	// Release the handle.
	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(uint32(ads.IndexGroupSymbolReleaseHandle), 0, le32(h))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("release result = 0x%04X, want NoError", got)
	}

	// The released handle is no longer usable.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 3,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("read after release result = 0x%04X, want DeviceInvalidOffset", got)
	}

	// Releasing again is a no-op (idempotent), not an error.
	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 4,
		wPayload(uint32(ads.IndexGroupSymbolReleaseHandle), 0, le32(h))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Errorf("double release result = 0x%04X, want NoError", got)
	}
}

func TestSymbolicServerRemoveSymbolReleasesHandles(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode { return ads.NoError }
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	if !ss.RemoveSymbol("MAIN.value") {
		t.Fatal("RemoveSymbol returned false, want true")
	}

	// The handle obtained before removal is now invalid.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("read after RemoveSymbol result = 0x%04X, want DeviceInvalidOffset", got)
	}

	// Removing a missing symbol reports false.
	if ss.RemoveSymbol("MAIN.value") {
		t.Error("RemoveSymbol of removed symbol returned true, want false")
	}
}

func TestSymbolicServerClearSymbols(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode { return ads.NoError }
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	h := binary.LittleEndian.Uint32(body[8:12])

	ss.ClearSymbols()

	// The symbol name no longer resolves.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceSymbolNotFound) {
		t.Errorf("handle-by-name after ClearSymbols = 0x%04X, want DeviceSymbolNotFound", got)
	}

	// A handle obtained before clearing is released too.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 3,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidOffset) {
		t.Errorf("read by old handle after ClearSymbols = 0x%04X, want DeviceInvalidOffset", got)
	}
}

func TestSymbolicServerSymbols(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// An empty table lists nothing.
	if got := ss.Symbols(); len(got) != 0 {
		t.Errorf("Symbols() on empty table = %+v, want empty", got)
	}

	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nCounter", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})
	ss.AddSymbol(server.Symbol{
		Name: "GVL.greeting", IndexGroup: 1000, IndexOffset: 6,
		Size: 16, DataType: ads.DtString, Type: "STRING", Comment: "a test string",
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.flag", IndexGroup: 1000, IndexOffset: 20,
		Size: 0, DataType: ads.DtBit, Type: "BOOL",
	})

	got := ss.Symbols()
	if len(got) != 3 {
		t.Fatalf("Symbols() = %d entries, want 3", len(got))
	}

	// The list is sorted by name.
	wantNames := []string{"GVL.greeting", "MAIN.flag", "MAIN.nCounter"}
	for i, want := range wantNames {
		if got[i].Name != want {
			t.Errorf("Symbols()[%d].Name = %q, want %q", i, got[i].Name, want)
		}
	}

	// Every field survives the copy.
	gvl := got[0]
	if gvl.IndexGroup != 1000 || gvl.IndexOffset != 6 || gvl.Size != 16 ||
		gvl.DataType != ads.DtString || gvl.Type != "STRING" || gvl.Comment != "a test string" {
		t.Errorf("GVL.greeting = %+v, want field mismatch", gvl)
	}

	// RemoveSymbol shrinks the list.
	ss.RemoveSymbol("MAIN.flag")
	if got := ss.Symbols(); len(got) != 2 {
		t.Errorf("Symbols() after RemoveSymbol = %d entries, want 2", len(got))
	}

	// ClearSymbols empties it again.
	ss.ClearSymbols()
	if got := ss.Symbols(); len(got) != 0 {
		t.Errorf("Symbols() after ClearSymbols = %+v, want empty", got)
	}
}

// TestSymbolicServerDelegatesNonSymbol verifies that commands which are not
// symbol index groups are delegated to the wrapped normal server (here: a
// plain Read at a regular index group).
func TestSymbolicServerDelegatesNonSymbol(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		if g == 1000 && o == 1 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, 7)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}

	_, body := handleSym(t, ss, buildReq(ads.CmdRead, 1, rPayload(1000, 1, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint16(body[8:10]); got != 7 {
		t.Errorf("value = %d, want 7", got)
	}
}

// TestSymbolicServerOnStartHook verifies the OnStart lifecycle hook (the Go
// counterpart of the C# TcAdsService.OnInit/OnConnected hook): it runs once
// after Start has connected to the router, symbols registered from inside the
// hook are immediately resolvable, and it does not run when the start fails.
func TestSymbolicServerOnStartHook(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	// A fake router that answers the PortConnect handshake and then holds the
	// connection open until the client closes it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		var req [8]byte
		if _, err := io.ReadFull(conn, req[:]); err != nil {
			return
		}
		var res [14]byte
		binary.LittleEndian.PutUint16(res[0:2], 0x1000)
		binary.LittleEndian.PutUint32(res[2:6], 8)
		binary.LittleEndian.PutUint16(res[12:14], 32768)
		if _, err := conn.Write(res[:]); err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, conn)
	}()

	ss := server.NewSymbolicServer(25000, "HookTest")
	ss.SetRouterAddress(ln.Addr().String())

	hookCalled := make(chan struct{})
	ss.OnStart = func() {
		ss.AddSymbol(server.Symbol{
			Name: "MAIN.fromHook", IndexGroup: 1000, IndexOffset: 0,
			Size: 2, DataType: ads.DtInt16, Type: "INT",
		})
		close(hookCalled)
	}

	if err := ss.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-hookCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("OnStart was not called")
	}

	// The symbol registered from the hook resolves by name.
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.fromHook"))))
	if h := binary.LittleEndian.Uint32(body[8:12]); h == 0 {
		t.Error("symbol registered in OnStart does not resolve")
	}

	ss.Stop()

	// The hook must not run when the start fails.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	deadAddr := deadLn.Addr().String()
	_ = deadLn.Close()

	ss2 := server.NewSymbolicServer(25001, "HookTest2")
	ss2.SetRouterAddress(deadAddr)
	called := false
	ss2.OnStart = func() { called = true }
	if err := ss2.Start(); err == nil {
		t.Error("Start against a dead router should fail")
	}
	if called {
		t.Error("OnStart must not run when Start fails")
	}
}

func TestSymbolicServerSymbolUpload(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nCounter", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT", Comment: "counter",
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.sGreeting", IndexGroup: 1000, IndexOffset: 16,
		Size: 32, DataType: ads.DtString, Type: "STRING(31)",
	})

	// UPLOADINFO: the version-1 record — symbol count and blob size.
	_, body := handleSym(t, ss, buildReq(ads.CmdRead, 1,
		rPayload(uint32(ads.IndexGroupSymbolUploadInfo), 0, 8)))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("uploadinfo result = 0x%04X, want NoError", uint32(code))
	}
	count := binary.LittleEndian.Uint32(body[8:12])
	size := binary.LittleEndian.Uint32(body[12:16])
	if count != 2 {
		t.Errorf("symbol count = %d, want 2", count)
	}

	// UPLOAD: the whole blob; parse it and compare against the records.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolUpload), 0, size)))
	if got := binary.LittleEndian.Uint32(body[4:8]); got != size {
		t.Fatalf("blob data length = %d, want %d", got, size)
	}
	blob := body[8 : 8+size]
	syms, err := symbol.ParseEntries(blob)
	if err != nil {
		t.Fatalf("ParseEntries: %v", err)
	}
	if len(syms) != 2 {
		t.Fatalf("parsed %d symbols, want 2", len(syms))
	}
	// Sorted by name: MAIN.nCounter before MAIN.sGreeting.
	if syms[0].Name != "MAIN.nCounter" || syms[0].IndexGroup != 1000 || syms[0].IndexOffset != 1 ||
		syms[0].Size != 2 || syms[0].DataType != ads.DtInt16 || syms[0].Type != "INT" || syms[0].Comment != "counter" {
		t.Errorf("first symbol = %+v, want the MAIN.nCounter record", syms[0])
	}
	if syms[1].Name != "MAIN.sGreeting" || syms[1].Size != 32 || syms[1].DataType != ads.DtString {
		t.Errorf("second symbol = %+v, want the MAIN.sGreeting record", syms[1])
	}

	// Chunked read: first half, then the rest; the concatenation parses.
	half := size / 2
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 3,
		rPayload(uint32(ads.IndexGroupSymbolUpload), 0, half)))
	first := append([]byte(nil), body[8:]...)
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 4,
		rPayload(uint32(ads.IndexGroupSymbolUpload), half, size-half)))
	second := body[8:]
	chunked, err := symbol.ParseEntries(append(first, second...))
	if err != nil {
		t.Fatalf("ParseEntries(chunked): %v", err)
	}
	if len(chunked) != 2 {
		t.Errorf("chunked parse = %d symbols, want 2", len(chunked))
	}

	// A read past the end of the blob is rejected.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 5,
		rPayload(uint32(ads.IndexGroupSymbolUpload), size+1, 4)))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidOffset {
		t.Errorf("past-end result = 0x%04X, want DeviceInvalidOffset", uint32(code))
	}

	// An oversized read length is rejected.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 6,
		rPayload(uint32(ads.IndexGroupSymbolUpload), 0, ams.MaxPacketSize+1)))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
		t.Errorf("oversized result = 0x%04X, want DeviceInvalidSize", uint32(code))
	}
}

// TestSymbolicServerUploadInfo2 verifies the version-3 symbol/data type
// upload info record (ADSIGRP_SYM_UPLOADINFO2, 0xF00F): counts and blob
// sizes of the symbol and data type tables, zero dynamic-symbol counters and
// the UTF-8/64-bit flags. Official clients detect the record version from
// the response length.
func TestSymbolicServerUploadInfo2(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1000, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})
	ss.AddDataType(&symbol.DataTypeEntry{
		EntryName: "ST_POINT", TypeName: "ST_POINT", BaseTypeID: ads.DtBigType,
		Size: 8, Flags: symbol.DataTypeFlagDataType,
	})

	_, body := handleSym(t, ss, buildReq(ads.CmdRead, 1,
		rPayload(uint32(ads.IndexGroupSymbolUploadInfo2), 0, 64)))
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		t.Fatalf("uploadinfo2 result = 0x%04X, want NoError", uint32(code))
	}
	data := body[8:]
	if len(data) != 64 {
		t.Fatalf("record length = %d, want 64 (version 3)", len(data))
	}
	le32 := func(off int) uint32 { return binary.LittleEndian.Uint32(data[off : off+4]) }
	if got := le32(0); got != 1 {
		t.Errorf("symbol count = %d, want 1", got)
	}
	if got := le32(4); got == 0 {
		t.Error("symbol block size = 0, want the built blob size")
	}
	if got := le32(8); got != 1 {
		t.Errorf("data type count = %d, want 1", got)
	}
	if got := le32(12); got == 0 {
		t.Error("data type block size = 0, want the built blob size")
	}
	for _, off := range []int{16, 20, 24} {
		if got := le32(off); got != 0 {
			t.Errorf("dynamic counter at %d = %d, want 0", off, got)
		}
	}
	if got := le32(32); got&ads.UploadInfoFlagUtf8StringData == 0 {
		t.Errorf("flags = %#08X, want the UTF-8 flag", got)
	}
	if got := le32(32); got&ads.UploadInfoFlagIncludesBaseTypes != 0 {
		t.Errorf("flags = %#08X, want no base-types flag", got)
	}
}

// TestSymbolicServerDataTypeUpload verifies the data type stream (0xF00E):
// a full read, a short read past the end, an oversized length, the entry
// resume offset of the chunked path and the empty table.
func TestSymbolicServerDataTypeUpload(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	first := &symbol.DataTypeEntry{
		EntryName: "ST_POINT", TypeName: "ST_POINT", BaseTypeID: ads.DtBigType,
		Size: 8, Flags: symbol.DataTypeFlagDataType,
	}
	second := &symbol.DataTypeEntry{
		EntryName: "INT", TypeName: "INT", BaseTypeID: ads.DtInt16,
		Size: 2, Flags: symbol.DataTypeFlagDataType,
	}
	ss.AddDataType(first)
	ss.AddDataType(second)

	blob := symbol.BuildDataTypeEntries([]*symbol.DataTypeEntry{first, second})

	t.Run("FullRead", func(t *testing.T) {
		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 1,
			rPayload(uint32(ads.IndexGroupSymbolDataTypeUpload), 0, ams.MaxPacketSize)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
			t.Fatalf("result = 0x%04X, want NoError", uint32(code))
		}
		if got := body[8:]; !bytes.Equal(got, blob) {
			t.Errorf("blob = %d bytes, want %d", len(got), len(blob))
		}
	})

	t.Run("ShortReadPastEnd", func(t *testing.T) {
		// A read starting inside the blob returns the remaining bytes.
		mid := len(blob) - 4
		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 2,
			rPayload(uint32(ads.IndexGroupSymbolDataTypeUpload), uint32(mid), 100)))
		if got := body[8:]; !bytes.Equal(got, blob[mid:]) {
			t.Errorf("tail = %d bytes, want %d", len(got), len(blob)-mid)
		}
	})

	t.Run("OversizedLength", func(t *testing.T) {
		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 3,
			rPayload(uint32(ads.IndexGroupSymbolDataTypeUpload), 0, ams.MaxPacketSize+1)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidSize {
			t.Errorf("result = 0x%04X, want DeviceInvalidSize", uint32(code))
		}
	})

	t.Run("EntryResume", func(t *testing.T) {
		// The chunked path: resume after the first entry delivers the
		// rest of the blob.
		firstLen := int(binary.LittleEndian.Uint32(blob[0:4]))
		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 4,
			rPayload(uint32(ads.IndexGroupSymbolDataTypeUpload), 0x80000000|1, ams.MaxPacketSize)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
			t.Fatalf("result = 0x%04X, want NoError", uint32(code))
		}
		if got := body[8:]; !bytes.Equal(got, blob[firstLen:]) {
			t.Errorf("resume tail = %d bytes, want %d", len(got), len(blob)-firstLen)
		}
	})

	t.Run("ResumeBeyondTable", func(t *testing.T) {
		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 5,
			rPayload(uint32(ads.IndexGroupSymbolDataTypeUpload), 0x80000000|99, ams.MaxPacketSize)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidOffset {
			t.Errorf("result = 0x%04X, want DeviceInvalidOffset", uint32(code))
		}
	})

	t.Run("OffsetPastEnd", func(t *testing.T) {
		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 6,
			rPayload(uint32(ads.IndexGroupSymbolDataTypeUpload), uint32(len(blob))+1, 10)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.DeviceInvalidOffset {
			t.Errorf("result = 0x%04X, want DeviceInvalidOffset", uint32(code))
		}
	})

	t.Run("EmptyTable", func(t *testing.T) {
		empty := newTestSymbolicServer(t, "Empty")
		_, body := handleSym(t, empty, buildReq(ads.CmdRead, 7,
			rPayload(uint32(ads.IndexGroupSymbolDataTypeUpload), 0, ams.MaxPacketSize)))
		if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
			t.Fatalf("result = 0x%04X, want NoError", uint32(code))
		}
		if len(body[8:]) != 0 {
			t.Errorf("blob = %d bytes, want 0", len(body[8:]))
		}
	})

	t.Run("ReplaceByName", func(t *testing.T) {
		// Registering an entry under an existing name replaces it.
		ss2 := newTestSymbolicServer(t, "Replace")
		ss2.AddDataType(&symbol.DataTypeEntry{
			EntryName: "INT", TypeName: "INT", BaseTypeID: ads.DtInt16,
			Size: 2, Flags: symbol.DataTypeFlagDataType,
		})
		ss2.AddDataType(&symbol.DataTypeEntry{
			EntryName: "INT", TypeName: "INT2", BaseTypeID: ads.DtInt16,
			Size: 2, Flags: symbol.DataTypeFlagDataType,
		})
		types := ss2.DataTypes()
		if len(types) != 1 || types[0].TypeName != "INT2" {
			t.Errorf("data types = %+v, want the replaced entry", types)
		}
	})
}

func TestSymbolicServerSymbolUploadEmpty(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	_, body := handleSym(t, ss, buildReq(ads.CmdRead, 1,
		rPayload(uint32(ads.IndexGroupSymbolUploadInfo), 0, 8)))
	if count := binary.LittleEndian.Uint32(body[8:12]); count != 0 {
		t.Errorf("symbol count = %d, want 0", count)
	}
	if size := binary.LittleEndian.Uint32(body[12:16]); size != 0 {
		t.Errorf("blob size = %d, want 0", size)
	}

	// Uploading an empty table yields an empty blob.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolUpload), 0, 16)))
	if dataLen := binary.LittleEndian.Uint32(body[4:8]); dataLen != 0 {
		t.Errorf("empty blob data length = %d, want 0", dataLen)
	}
	if syms, err := symbol.ParseEntries(nil); err != nil || len(syms) != 0 {
		t.Errorf("ParseEntries(empty) = %v, %v, want nil, nil", syms, err)
	}
}

/* ===================== RPC METHOD INVOCATION ===================== */

// TestSymbolicServerRpcMethod exercises the full RPC flow the official
// client uses: HNDBYNAME on the "instance#method" access path, then a
// Read/Write command on the method's value handle. The handler receives the
// write data (in-parameters) and fills the response buffer (out-parameters +
// return value); plain reads and writes dispatch to it as well.
func TestSymbolicServerRpcMethod(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// The global hooks must not run for an RPC symbol: the per-method
	// handler takes precedence.
	ss.OnReadSymbol = func(sym server.Symbol, buf []byte) ads.ErrorCode {
		t.Errorf("OnReadSymbol should not be called for RPC symbol %q", sym.Name)
		return ads.NoError
	}
	ss.OnWriteSymbol = func(sym server.Symbol, data []byte) ads.ErrorCode {
		t.Errorf("OnWriteSymbol should not be called for RPC symbol %q", sym.Name)
		return ads.NoError
	}
	ss.OnReadWriteSymbol = func(sym server.Symbol, readBuf, writeData []byte) ads.ErrorCode {
		t.Errorf("OnReadWriteSymbol should not be called for RPC symbol %q", sym.Name)
		return ads.NoError
	}

	// M_Add: two int32 in, their sum out.
	var lastIn []byte
	var readCalls, writeCalls int
	ss.AddRpcMethod("MAIN", "M_Add", func(readBuf, writeData []byte) ads.ErrorCode {
		lastIn = append([]byte(nil), writeData...)
		if len(writeData) < 8 {
			return ads.DeviceInvalidSize
		}
		a := binary.LittleEndian.Uint32(writeData[0:4])
		b := binary.LittleEndian.Uint32(writeData[4:8])
		binary.LittleEndian.PutUint32(readBuf, a+b)
		return ads.NoError
	})
	ss.AddRpcMethod("MAIN", "M_Status", func(readBuf, writeData []byte) ads.ErrorCode {
		readCalls++
		if writeData != nil && len(writeData) > 0 {
			t.Errorf("plain read should deliver empty write data, got % X", writeData)
		}
		readBuf[0] = 42
		return ads.NoError
	})
	ss.AddRpcMethod("MAIN", "M_Reset", func(readBuf, writeData []byte) ads.ErrorCode {
		writeCalls++
		if readBuf != nil {
			t.Error("plain write should deliver a nil read buffer")
		}
		return ads.NoError
	})
	ss.AddRpcMethod("MAIN", "M_Fail", func(readBuf, writeData []byte) ads.ErrorCode {
		return ads.DeviceInvalidAccess
	})

	// Resolve the access path like any symbol name.
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN#M_Add"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("HNDBYNAME result = 0x%04X, want NoError", got)
	}
	h := binary.LittleEndian.Uint32(body[8:12])
	if h == 0 {
		t.Fatal("handle = 0, want a non-zero handle")
	}

	// Read/Write on the method handle: 3 + 4 = 7.
	in := make([]byte, 8)
	binary.LittleEndian.PutUint32(in[0:4], 3)
	binary.LittleEndian.PutUint32(in[4:8], 4)
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 4, in)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("RPC result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[8:12]); got != 7 {
		t.Errorf("RPC return value = %d, want 7", got)
	}
	if len(lastIn) != 8 || binary.LittleEndian.Uint32(lastIn) != 3 {
		t.Errorf("handler writeData = % X, want 03 00 00 00 04 00 00 00", lastIn)
	}

	// A handler error propagates as the response code.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 4, in)))
	_ = body // covered by M_Fail below with a dedicated handle

	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 4,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN#M_Fail"))))
	hFail := binary.LittleEndian.Uint32(body[8:12])
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 5,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), hFail, 4, in)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidAccess) {
		t.Errorf("failing handler result = 0x%04X, want DeviceInvalidAccess", got)
	}

	// Plain read: the handler is called with empty write data.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 6,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN#M_Status"))))
	hStatus := binary.LittleEndian.Uint32(body[8:12])
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 7,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), hStatus, 1)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("plain read result = 0x%04X, want NoError", got)
	}
	if body[8] != 42 {
		t.Errorf("plain read data = %d, want 42", body[8])
	}
	if readCalls != 1 {
		t.Errorf("M_Status handler calls = %d, want 1", readCalls)
	}

	// Plain write: the handler is called with a nil read buffer.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 8,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN#M_Reset"))))
	hReset := binary.LittleEndian.Uint32(body[8:12])
	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 9,
		wPayload(uint32(ads.IndexGroupSymbolValueByHandle), hReset, []byte{0x01})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Errorf("plain write result = 0x%04X, want NoError", got)
	}
	if writeCalls != 1 {
		t.Errorf("M_Reset handler calls = %d, want 1", writeCalls)
	}

	// Unknown method: DeviceSymbolNotFound, like any unknown name.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 10,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN#Nope"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceSymbolNotFound) {
		t.Errorf("unknown method result = 0x%04X, want DeviceSymbolNotFound", got)
	}

	// The method appears in the symbol table as an opaque RPC entry.
	found := false
	for _, sym := range ss.Symbols() {
		if sym.Name == "MAIN#M_Add" {
			found = true
			if sym.DataType != ads.DtBigType || sym.Type != "RPC" {
				t.Errorf("RPC symbol = %+v, want DataType DtBigType, Type RPC", sym)
			}
			if sym.IndexGroup != 0 || sym.IndexOffset != 0 {
				t.Errorf("RPC symbol address = (%d,%d), want the (0,0) sentinel", sym.IndexGroup, sym.IndexOffset)
			}
		}
	}
	if !found {
		t.Error("MAIN#M_Add missing from the symbol table")
	}
}

// TestSymbolicServerRemoveRpcMethod checks that removing (or clearing) the
// symbol table also drops the RPC handler: the access path no longer
// resolves afterwards.
func TestSymbolicServerRemoveRpcMethod(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.AddRpcMethod("MAIN", "M_Add", func(readBuf, writeData []byte) ads.ErrorCode {
		t.Error("handler must not run after the method was removed")
		return ads.NoError
	})

	if !ss.RemoveSymbol("MAIN#M_Add") {
		t.Fatal("RemoveSymbol(MAIN#M_Add) = false, want true")
	}
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN#M_Add"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceSymbolNotFound) {
		t.Errorf("removed method result = 0x%04X, want DeviceSymbolNotFound", got)
	}

	// ClearSymbols drops the remaining handlers too.
	ss.AddRpcMethod("MAIN", "M_Other", func(readBuf, writeData []byte) ads.ErrorCode {
		t.Error("handler must not run after ClearSymbols")
		return ads.NoError
	})
	ss.ClearSymbols()
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN#M_Other"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceSymbolNotFound) {
		t.Errorf("cleared method result = 0x%04X, want DeviceSymbolNotFound", got)
	}
}

// TestSymbolicServerRpcProperty covers the official RpcInvokeParser
// convention: a "__get"/"__set" prefixed accessor addresses the property
// symbol "instance#Name" — the prefix is stripped, so the Go server exposes
// the same names a real PLC does. Because both accessors share that one
// path, a property is ONE handler that tells get from set by the write data:
// empty is a get, non-empty a set.
func TestSymbolicServerRpcProperty(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// A read/write property "Setpoint" registered under its plain name.
	var setpoint uint32 = 10
	ss.AddRpcMethod("fb", "Setpoint", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(readBuf) < 4 {
			return ads.DeviceInvalidSize
		}
		if len(writeData) == 0 {
			// Get: return the current value.
			binary.LittleEndian.PutUint32(readBuf, setpoint)
			return ads.NoError
		}
		// Set: consume the value, read the new value back.
		if len(writeData) < 4 {
			return ads.DeviceInvalidSize
		}
		setpoint = binary.LittleEndian.Uint32(writeData)
		binary.LittleEndian.PutUint32(readBuf, setpoint)
		return ads.NoError
	})

	// A read-only property registered under the accessor name: the prefix
	// is stripped into the symbol table.
	var mode uint32 = 7
	ss.AddRpcMethod("fb", "__getMode", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(writeData) > 0 {
			return ads.DeviceInvalidAccess // read-only: a set is rejected
		}
		binary.LittleEndian.PutUint32(readBuf, mode)
		return ads.NoError
	})

	// The stripped names are what lands in the symbol table.
	names := map[string]bool{}
	for _, sym := range ss.Symbols() {
		names[sym.Name] = true
	}
	if !names["fb#Setpoint"] || !names["fb#Mode"] {
		t.Errorf("symbol table = %v, want fb#Setpoint and fb#Mode", names)
	}
	if names["fb#__getMode"] {
		t.Error("unstripped accessor name leaked into the symbol table")
	}

	// Get via the stripped path: Read/Write with empty write data -> 10.
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("fb#Setpoint"))))
	h := binary.LittleEndian.Uint32(body[8:12])
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 4, nil)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("get result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[8:12]); got != 10 {
		t.Errorf("get value = %d, want 10", got)
	}

	// Set via the same path: write data 99 -> reads back 99.
	in := make([]byte, 4)
	binary.LittleEndian.PutUint32(in, 99)
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 4, in)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("set result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[8:12]); got != 99 {
		t.Errorf("set read-back = %d, want 99", got)
	}

	// A read-only property: get works, a set is rejected by the handler.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 4,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("fb#Mode"))))
	hMode := binary.LittleEndian.Uint32(body[8:12])
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 5,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), hMode, 4, nil)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("read-only get result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[8:12]); got != 7 {
		t.Errorf("read-only get value = %d, want 7", got)
	}
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 6,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), hMode, 4, in)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidAccess) {
		t.Errorf("read-only set result = 0x%04X, want DeviceInvalidAccess", got)
	}
}

// TestSymbolicServerDownload covers ADSIGRP_SYM_DOWNLOAD (0xF00A). The write
// payload (symbol.BuildDownloadPayload, the upload wire format mirrored back)
// fills the symbol table. It replaces same-name entries and releases their
// outstanding handles. Malformed payloads are rejected with
// DeviceInvalidData and leave the table untouched.
func TestSymbolicServerDownload(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")

	// An existing symbol with an outstanding handle: a download replacing it
	// must release the handle, exactly like RemoveSymbol.
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1, IndexOffset: 100,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("handle resolution = 0x%04X, want NoError", got)
	}
	oldHandle := binary.LittleEndian.Uint32(body[8:12])

	payload := symbol.BuildDownloadPayload([]server.Symbol{
		{
			Name: "MAIN.injected", IndexGroup: 1, IndexOffset: 200,
			Size: 2, DataType: ads.DtInt16, Type: "INT", Comment: "from a client",
		},
		{
			Name: "MAIN.value", IndexGroup: 2, IndexOffset: 0,
			Size: 8, DataType: ads.DtReal64, Type: "LREAL",
		},
	})

	// Write command: the download applies.
	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(uint32(ads.IndexGroupSymbolDownload), 0, payload)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("download result = 0x%04X, want NoError", got)
	}

	// The replaced entry carries the downloaded metadata.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3,
		rwPayload(uint32(ads.IndexGroupSymbolInfoByNameEx), 0, 64, symReq("MAIN.value"))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("info lookup = 0x%04X, want NoError", got)
	}
	n := int(binary.LittleEndian.Uint32(body[4:8]))
	info, err := symbol.ParseEntry(body[8 : 8+n])
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if info.IndexGroup != 2 || info.DataType != ads.DtReal64 || info.Type != "LREAL" {
		t.Errorf("replaced symbol = %+v, want IG 2 / LREAL", *info)
	}

	// The new entry resolves too.
	if _, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 4,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.injected")))); binary.LittleEndian.Uint32(body[0:4]) != uint32(ads.NoError) {
		t.Error("MAIN.injected does not resolve after the download")
	}

	// The old handle is released by the replacement: a read through it fails.
	_, body = handleSym(t, ss, buildReq(ads.CmdRead, 5,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), oldHandle, 4)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got == uint32(ads.NoError) {
		t.Error("old handle still serves after the replacement, want it released")
	}

	// The Read/Write variant of the download command applies as well.
	payload2 := symbol.BuildDownloadPayload([]server.Symbol{
		{Name: "MAIN.extra", IndexGroup: 3, IndexOffset: 0, Size: 1, DataType: ads.DtBit, Type: "BOOL"},
	})
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 6,
		rwPayload(uint32(ads.IndexGroupSymbolDownload), 0, 0, payload2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("Read/Write download result = 0x%04X, want NoError", got)
	}
	if _, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 7,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.extra")))); binary.LittleEndian.Uint32(body[0:4]) != uint32(ads.NoError) {
		t.Error("MAIN.extra does not resolve after the Read/Write download")
	}
}

// TestSymbolicServerDownloadInvalid checks the rejection paths: a malformed
// payload fails with DeviceInvalidData and leaves the table untouched
// (atomicity — a rejected download is not a partial one).
func TestSymbolicServerDownloadInvalid(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1, IndexOffset: 100,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})

	// Truncated payload: header intact, blob cut.
	full := symbol.BuildDownloadPayload([]server.Symbol{
		{Name: "MAIN.injected", IndexGroup: 1, IndexOffset: 200, Size: 2, DataType: ads.DtInt16, Type: "INT"},
	})
	_, body := handleSym(t, ss, buildReq(ads.CmdWrite, 1,
		wPayload(uint32(ads.IndexGroupSymbolDownload), 0, full[:len(full)-3])))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidData) {
		t.Errorf("truncated download result = 0x%04X, want DeviceInvalidData (0x%04X)", got, ads.DeviceInvalidData)
	}

	// Header/blob inconsistency: the declared count lies.
	bad := append([]byte(nil), full...)
	binary.LittleEndian.PutUint32(bad[0:4], 9)
	_, body = handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(uint32(ads.IndexGroupSymbolDownload), 0, bad)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidData) {
		t.Errorf("bad-count download result = 0x%04X, want DeviceInvalidData", got)
	}

	// The table is untouched by both rejections.
	if syms := ss.Symbols(); len(syms) != 1 || syms[0].Name != "MAIN.value" {
		t.Errorf("symbol table after rejected downloads = %+v, want only MAIN.value", syms)
	}
}
