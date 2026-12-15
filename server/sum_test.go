package server_test

import (
	"encoding/binary"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/server"
	"github.com/PeterZerlauth/beckhoff/sum"
)

// resolveHandle resolves a symbol name to its value handle with
// ADSIGRP_SYM_HNDBYNAME.
func resolveHandle(t *testing.T, ss *server.SymbolicServer, name string) uint32 {
	t.Helper()
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(ads.IgrpSymHandleByName, 0, 4, symReq(name))))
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
		{IndexGroup: ads.IgrpSymValueByHandle, IndexOffset: ha, Length: 4},
		{IndexGroup: ads.IgrpSymValueByHandle, IndexOffset: hb, Length: 2},
		// A raw entry addresses the same memory as MAIN.a.
		{IndexGroup: 1, IndexOffset: 1, Length: 4},
		// An unknown handle fails on its own — the batch still runs.
		{IndexGroup: ads.IgrpSymValueByHandle, IndexOffset: 0xFFFFFFFF, Length: 2},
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
		{IndexGroup: ads.IgrpSymValueByHandle, IndexOffset: ha, Data: le32(0x11223344)},
		{IndexGroup: ads.IgrpSymValueByHandle, IndexOffset: hb, Data: []byte{0x34, 0x12}},
		// An unknown handle fails on its own — the batch still runs.
		{IndexGroup: ads.IgrpSymValueByHandle, IndexOffset: 0xFFFFFFFF, Data: le32(1)},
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
