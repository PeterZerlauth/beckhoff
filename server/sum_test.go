package server_test

import (
	"encoding/binary"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/server"
	"github.com/PeterZerlauth/beckhoff/sum"
)

// resolveHandle resolves a symbol name to its value handle with
// ADSIGRP_SYM_HNDBYNAME.
func resolveHandle(t *testing.T, ss *server.SymbolicServer, name string) uint32 {
	t.Helper()
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq(name))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("resolve %s: result = 0x%04X, want NoError", name, got)
	}
	h := binary.LittleEndian.Uint32(body[8:12])
	if h == 0 {
		t.Fatalf("resolve %s: handle = 0", name)
	}
	return h
}

func TestSumReadSymbolEntries(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.a", IndexGroup: 1, IndexOffset: 1,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.b", IndexGroup: 1, IndexOffset: 5,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})
	ss.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		switch indexOffset {
		case 1:
			binary.LittleEndian.PutUint32(buf, 0xAABBCCDD)
			return ads.NoError
		case 5:
			binary.LittleEndian.PutUint16(buf, 0x1234)
			return ads.NoError
		}
		return ads.DeviceInvalidOffset
	}

	ha := resolveHandle(t, ss, "MAIN.a")
	hb := resolveHandle(t, ss, "MAIN.b")

	entries := []sum.ReadEntry{
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: ha, Length: 4},
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: hb, Length: 2},
		// A raw entry addresses the same memory as MAIN.a.
		{IndexGroup: 1, IndexOffset: 1, Length: 4},
		// An unknown handle fails on its own — the batch still runs.
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: 0xFFFFFFFF, Length: 2},
	}
	readLen := 4*len(entries) + 4 + 2 + 4 + 2

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(ads.IgrpSumRead, uint32(len(entries)), uint32(readLen), sum.MarshalReadHeaders(entries))))

	// The sum executed as a unit: the response error field stays NoError.
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("sum result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[4:8]); got != uint32(readLen) {
		t.Fatalf("data length = %d, want %d", got, readLen)
	}

	codes, data, err := sum.ParseReadResponse(body[8:], len(entries), []int{4, 2, 4, 2})
	if err != nil {
		t.Fatalf("parse sum response: %v", err)
	}
	wantCodes := []ads.ErrorCode{ads.NoError, ads.NoError, ads.NoError, ads.DeviceInvalidOffset}
	for i, want := range wantCodes {
		if codes[i] != want {
			t.Errorf("code[%d] = 0x%04X, want 0x%04X", i, codes[i], want)
		}
	}
	if got := binary.LittleEndian.Uint32(data[0]); got != 0xAABBCCDD {
		t.Errorf("data[0] = 0x%08X, want 0xAABBCCDD", got)
	}
	if got := binary.LittleEndian.Uint16(data[1]); got != 0x1234 {
		t.Errorf("data[1] = 0x%04X, want 0x1234", got)
	}
	if got := binary.LittleEndian.Uint32(data[2]); got != 0xAABBCCDD {
		t.Errorf("raw data[2] = 0x%08X, want 0xAABBCCDD", got)
	}
}

func TestSumWriteSymbolEntries(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.a", IndexGroup: 1, IndexOffset: 1,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.b", IndexGroup: 1, IndexOffset: 5,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	var writtenA uint32
	var writtenB uint16
	ss.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		switch indexOffset {
		case 1:
			writtenA = binary.LittleEndian.Uint32(data)
			return ads.NoError
		case 5:
			writtenB = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceInvalidOffset
	}

	ha := resolveHandle(t, ss, "MAIN.a")
	hb := resolveHandle(t, ss, "MAIN.b")

	entries := []sum.WriteEntry{
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: ha, Data: le32(0x11223344)},
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: hb, Data: []byte{0x34, 0x12}},
		// An unknown handle fails on its own — the batch still runs.
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: 0xFFFFFFFF, Data: le32(1)},
	}

	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(ads.IgrpSumWrite, uint32(len(entries)), 0, sum.BuildWritePayload(entries))))

	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("sum result = 0x%04X, want NoError", got)
	}
	codes, err := sum.ParseWriteResults(body[8:], len(entries))
	if err != nil {
		t.Fatalf("parse sum response: %v", err)
	}
	wantCodes := []ads.ErrorCode{ads.NoError, ads.NoError, ads.DeviceInvalidOffset}
	for i, want := range wantCodes {
		if codes[i] != want {
			t.Errorf("code[%d] = 0x%04X, want 0x%04X", i, codes[i], want)
		}
	}
	if writtenA != 0x11223344 {
		t.Errorf("MAIN.a = 0x%08X, want 0x11223344", writtenA)
	}
	if writtenB != 0x1234 {
		t.Errorf("MAIN.b = 0x%04X, want 0x1234", writtenB)
	}
}

func TestSumUnimplementedGroupsFallBack(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")

	// The sum groups the Go stack does not implement (read/write batches,
	// extended reads, notification batches): the server answers
	// DeviceServiceNotSupported so official clients fall back to discrete
	// sub-commands.
	for i, group := range []uint32{
		ads.IgrpSumReadWrite, ads.IgrpSumReadEx, ads.IgrpSumReadEx2,
		ads.IgrpSumAddNotification, ads.IgrpSumDelNotification,
	} {
		_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, uint32(i+1),
			rwPayload(group, 1, 0, make([]byte, sum.HeaderSize))))
		if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceServiceNotSupported) {
			t.Errorf("group 0x%04X result = 0x%04X, want DeviceServiceNotSupported", group, got)
		}
	}
}

func TestSumReadMalformed(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")

	// More entries than headers fit in the payload.
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(ads.IgrpSumRead, 3, 12, make([]byte, sum.HeaderSize))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("short payload result = 0x%04X, want DeviceInvalidSize", got)
	}

	// A negative entry length.
	bad := make([]byte, sum.HeaderSize)
	binary.LittleEndian.PutUint32(bad[8:12], 0xFFFFFFFF)
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(ads.IgrpSumRead, 1, 4, bad)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("negative length result = 0x%04X, want DeviceInvalidSize", got)
	}

	// Zero entries.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3,
		rwPayload(ads.IgrpSumRead, 0, 0, nil)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("zero entries result = 0x%04X, want DeviceInvalidSize", got)
	}
}

// TestSumReadOversizedEntries covers the response-sizing rejects: an entry
// (or the batch as a whole) that can never fit the packet.
func TestSumReadOversizedEntries(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")

	// One 16 MiB entry: larger than a packet on its own.
	big := make([]byte, sum.HeaderSize)
	binary.LittleEndian.PutUint32(big[8:12], 0x01000000)
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(ads.IgrpSumRead, 1, 0, big)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("oversized entry result = 0x%04X, want DeviceInvalidSize", got)
	}

	// Two 6 MiB entries: each fits, the batch does not.
	two := make([]byte, 2*sum.HeaderSize)
	for i := range 2 {
		binary.LittleEndian.PutUint32(two[i*sum.HeaderSize+8:i*sum.HeaderSize+12], 0x00600000)
	}
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(ads.IgrpSumRead, 2, 0, two)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("oversized batch result = 0x%04X, want DeviceInvalidSize", got)
	}
}

func TestSumWriteMalformed(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")

	// Zero entries.
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(ads.IgrpSumWrite, 0, 0, nil)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("zero entries result = 0x%04X, want DeviceInvalidSize", got)
	}

	// More entries than headers fit in the payload.
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(ads.IgrpSumWrite, 3, 0, make([]byte, sum.HeaderSize))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("short payload result = 0x%04X, want DeviceInvalidSize", got)
	}
}

// TestSumWriteOversizedBatch covers the response-sizing reject of the write
// path: the result codes alone overflow the packet. The count is the
// minimum that trips the check, so the request stays as small as possible.
func TestSumWriteOversizedBatch(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")

	count := uint32(ams.MaxPacketSize/4) + 1
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(ads.IgrpSumWrite, count, 0, make([]byte, int(count)*sum.HeaderSize))))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidSize) {
		t.Errorf("oversized batch result = 0x%04X, want DeviceInvalidSize", got)
	}
}

// TestSumReadEntryBranches covers the handler selection of sumReadEntry:
// the RPC branch, the OnReadSymbol branch, the raw-address fallback and the
// no-handler defaults, in that order of precedence.
func TestSumReadEntryBranches(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.n", IndexGroup: 1, IndexOffset: 1,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	ss.AddRpcMethod("MAIN", "M_Echo", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(readBuf) > 0 {
			readBuf[0] = 42
		}
		return ads.NoError
	})

	hn := resolveHandle(t, ss, "MAIN.n")
	hm := resolveHandle(t, ss, "MAIN#M_Echo")

	entries := []sum.ReadEntry{
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: hm, Length: 1}, // RPC method
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: hn, Length: 4}, // handle entry
		{IndexGroup: 1, IndexOffset: 1, Length: 4},                                          // raw address
	}
	sizes := []int{1, 4, 4}
	req := buildReq(ads.CmdReadWrite, 1, rwPayload(ads.IgrpSumRead,
		uint32(len(entries)), uint32(4*len(entries)+9), sum.MarshalReadHeaders(entries)))

	// Phase 1: no handlers — the RPC entry still succeeds; the handle and
	// raw entries hit the no-handler defaults.
	_, body := handleSym(t, ss, req)
	codes, data, err := sum.ParseReadResponse(body[8:], len(entries), sizes)
	if err != nil {
		t.Fatalf("parse sum response: %v", err)
	}
	if codes[0] != ads.NoError || len(data[0]) != 1 || data[0][0] != 42 {
		t.Errorf("RPC entry = 0x%04X / % X, want NoError / 42", codes[0], data[0])
	}
	if codes[1] != ads.DeviceInvalidOffset {
		t.Errorf("handle entry = 0x%04X, want DeviceInvalidOffset", codes[1])
	}
	if codes[2] != ads.DeviceInvalidOffset {
		t.Errorf("raw entry = 0x%04X, want DeviceInvalidOffset", codes[2])
	}

	// Phase 2: OnReadSymbol serves handle entries; the raw entry stays on
	// the default (OnRead is unset).
	ss.OnReadSymbol = func(sym server.Symbol, buf []byte) ads.ErrorCode {
		binary.LittleEndian.PutUint32(buf, 0xBEEF)
		return ads.NoError
	}
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 2, rwPayload(ads.IgrpSumRead,
		uint32(len(entries)), uint32(4*len(entries)+9), sum.MarshalReadHeaders(entries))))
	codes, data, err = sum.ParseReadResponse(body[8:], len(entries), sizes)
	if err != nil {
		t.Fatalf("parse sum response: %v", err)
	}
	if codes[1] != ads.NoError || binary.LittleEndian.Uint32(data[1]) != 0xBEEF {
		t.Errorf("handle entry = 0x%04X / % X, want NoError / BEEF", codes[1], data[1])
	}
	if codes[2] != ads.DeviceInvalidOffset {
		t.Errorf("raw entry = 0x%04X, want DeviceInvalidOffset", codes[2])
	}

	// Phase 3: OnRead serves raw-address entries.
	ss.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		binary.LittleEndian.PutUint32(buf, 0xCAFE)
		return ads.NoError
	}
	_, body = handleSym(t, ss, buildReq(ads.CmdReadWrite, 3, rwPayload(ads.IgrpSumRead,
		uint32(len(entries)), uint32(4*len(entries)+9), sum.MarshalReadHeaders(entries))))
	codes, data, err = sum.ParseReadResponse(body[8:], len(entries), sizes)
	if err != nil {
		t.Fatalf("parse sum response: %v", err)
	}
	if codes[2] != ads.NoError || binary.LittleEndian.Uint32(data[2]) != 0xCAFE {
		t.Errorf("raw entry = 0x%04X / % X, want NoError / CAFE", codes[2], data[2])
	}
}

// TestSumWriteEntryBranches covers the handler selection of sumWriteEntry:
// the RPC branch, the OnWriteSymbol branch, the raw-address fallback and the
// no-handler defaults.
func TestSumWriteEntryBranches(t *testing.T) {
	ss := newTestSymbolicServer(t, "SumTest")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.n", IndexGroup: 1, IndexOffset: 1,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	ss.AddRpcMethod("MAIN", "M_Echo", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(readBuf) > 0 {
			readBuf[0] = 42
		}
		return ads.NoError
	})

	hn := resolveHandle(t, ss, "MAIN.n")
	hm := resolveHandle(t, ss, "MAIN#M_Echo")

	entries := []sum.WriteEntry{
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: hm, Data: []byte{7}}, // RPC method
		{IndexGroup: uint32(ads.IndexGroupSymbolValueByHandle), IndexOffset: hn, Data: le32(9)},   // handle entry
		{IndexGroup: 1, IndexOffset: 1, Data: le32(11)},                                           // raw address
	}
	payload := func() []byte {
		return rwPayload(ads.IgrpSumWrite, uint32(len(entries)), 0, sum.BuildWritePayload(entries))
	}
	parse := func(_ *ams.Header, body []byte) []ads.ErrorCode {
		codes, err := sum.ParseWriteResults(body[8:], len(entries))
		if err != nil {
			t.Fatalf("parse sum response: %v", err)
		}
		return codes
	}

	// Phase 1: no handlers — the RPC entry still succeeds; the handle and
	// raw entries hit the no-handler defaults.
	codes := parse(handleSym(t, ss, buildReq(ads.CmdReadWrite, 1, payload())))
	if codes[0] != ads.NoError {
		t.Errorf("RPC entry = 0x%04X, want NoError", codes[0])
	}
	if codes[1] != ads.DeviceInvalidOffset {
		t.Errorf("handle entry = 0x%04X, want DeviceInvalidOffset", codes[1])
	}
	if codes[2] != ads.DeviceInvalidOffset {
		t.Errorf("raw entry = 0x%04X, want DeviceInvalidOffset", codes[2])
	}

	// Phase 2: OnWriteSymbol serves handle entries; the raw entry stays on
	// the default (OnWrite is unset).
	var symWrites []string
	ss.OnWriteSymbol = func(sym server.Symbol, data []byte) ads.ErrorCode {
		symWrites = append(symWrites, sym.Name)
		return ads.NoError
	}
	codes = parse(handleSym(t, ss, buildReq(ads.CmdReadWrite, 2, payload())))
	if codes[1] != ads.NoError || len(symWrites) != 1 || symWrites[0] != "MAIN.n" {
		t.Errorf("handle entry = 0x%04X / %v, want NoError for MAIN.n", codes[1], symWrites)
	}
	if codes[2] != ads.DeviceInvalidOffset {
		t.Errorf("raw entry = 0x%04X, want DeviceInvalidOffset", codes[2])
	}

	// Phase 3: OnWrite serves raw-address entries.
	ss.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		return ads.NoError
	}
	codes = parse(handleSym(t, ss, buildReq(ads.CmdReadWrite, 3, payload())))
	if codes[2] != ads.NoError {
		t.Errorf("raw entry = 0x%04X, want NoError", codes[2])
	}
}
