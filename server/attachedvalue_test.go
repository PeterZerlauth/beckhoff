package server_test

import (
	"encoding/binary"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/server"
)

// attachedValueSymbol registers MAIN.value with the given value attached and
// returns a handle to it.
func attachedValueSymbol(t *testing.T, ss *server.SymbolicServer, value []byte) uint32 {
	t.Helper()
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.value", IndexGroup: 1000, IndexOffset: 1,
		Size: uint32(len(value)), DataType: ads.DtInt16, Type: "INT",
		Value: value,
	})
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 1,
		rwPayload(uint32(ads.IndexGroupSymbolHandleByName), 0, 4, symReq("MAIN.value"))))
	return binary.LittleEndian.Uint32(body[8:12])
}

func TestSymbolicServerAttachedValueRead(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	// No read/write callbacks at all: the attached value serves the read.
	h := attachedValueSymbol(t, ss, []byte{42, 0})

	_, body := handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("read result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint16(body[8:10]); got != 42 {
		t.Errorf("read value = %d, want 42", got)
	}
}

func TestSymbolicServerAttachedValueWrite(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	// The value aliases the caller's buffer: a write through the server is
	// visible there without any callback.
	value := []byte{0, 0}
	h := attachedValueSymbol(t, ss, value)

	_, body := handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, []byte{0x34, 0x12})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("write result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint16(value); got != 0x1234 {
		t.Errorf("caller buffer = 0x%04X, want 0x1234 (write must land in place)", got)
	}
}

func TestSymbolicServerAttachedValuePartialWrite(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	value := []byte{1, 2, 3, 4}
	h := attachedValueSymbol(t, ss, value)

	// A short write updates the leading bytes and leaves the rest.
	_, body := handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, []byte{9, 8})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("write result = 0x%04X, want NoError", got)
	}
	if want := []byte{9, 8, 3, 4}; string(value) != string(want) {
		t.Errorf("value = % X, want % X", value, want)
	}
}

func TestSymbolicServerAttachedValueOversizedWrite(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	h := attachedValueSymbol(t, ss, []byte{1, 2})

	// A write larger than the attached value has nowhere to go.
	_, body := handleSym(t, ss, buildReq(ads.CmdWrite, 2,
		wPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, []byte{1, 2, 3, 4})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.DeviceInvalidData) {
		t.Errorf("write result = 0x%04X, want DeviceInvalidData", got)
	}
}

func TestSymbolicServerAttachedValueReadPadding(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	h := attachedValueSymbol(t, ss, []byte{7, 0})

	// A read longer than the value is zero-padded after the value.
	_, body := handleSym(t, ss, buildReq(ads.CmdRead, 2,
		rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 4)))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("read result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint32(body[8:12]); got != 7 {
		t.Errorf("read data = 0x%08X, want 0x00000007 (value zero-padded)", got)
	}
}

func TestSymbolicServerAttachedValueReadWrite(t *testing.T) {
	ss := newTestSymbolicServer(t, "Test")
	value := []byte{0, 0}
	h := attachedValueSymbol(t, ss, value)

	// Read/Write on the handle: the write lands in place, the read returns
	// the fresh value.
	_, body := handleSym(t, ss, buildReq(ads.CmdReadWrite, 2,
		rwPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2, []byte{0x99, 0x55})))
	if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
		t.Fatalf("read/write result = 0x%04X, want NoError", got)
	}
	if got := binary.LittleEndian.Uint16(body[8:10]); got != 0x5599 {
		t.Errorf("read-back value = 0x%04X, want 0x5599", got)
	}
	if got := binary.LittleEndian.Uint16(value); got != 0x5599 {
		t.Errorf("caller buffer = 0x%04X, want 0x5599", got)
	}
}

func TestSymbolicServerAttachedValuePrecedence(t *testing.T) {
	t.Run("SymbolCallbackBeatsAttachedValue", func(t *testing.T) {
		ss := newTestSymbolicServer(t, "Test")
		ss.OnReadSymbol = func(sym server.Symbol, buf []byte) ads.ErrorCode {
			binary.LittleEndian.PutUint16(buf, 1)
			return ads.NoError
		}
		h := attachedValueSymbol(t, ss, []byte{2, 0})

		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 2,
			rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
		if got := binary.LittleEndian.Uint16(body[8:10]); got != 1 {
			t.Errorf("read value = %d, want 1 (OnReadSymbol wins)", got)
		}
	})

	t.Run("AttachedValueBeatsAddressCallback", func(t *testing.T) {
		ss := newTestSymbolicServer(t, "Test")
		ss.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
			binary.LittleEndian.PutUint16(buf, 1)
			return ads.NoError
		}
		h := attachedValueSymbol(t, ss, []byte{2, 0})

		_, body := handleSym(t, ss, buildReq(ads.CmdRead, 2,
			rPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, 2)))
		if got := binary.LittleEndian.Uint16(body[8:10]); got != 2 {
			t.Errorf("read value = %d, want 2 (attached value wins over OnRead)", got)
		}
	})

	t.Run("WriteCallbackBeatsAttachedValue", func(t *testing.T) {
		ss := newTestSymbolicServer(t, "Test")
		var wrote []byte
		ss.OnWriteSymbol = func(sym server.Symbol, data []byte) ads.ErrorCode {
			wrote = append([]byte(nil), data...)
			return ads.NoError
		}
		value := []byte{0, 0}
		h := attachedValueSymbol(t, ss, value)

		_, body := handleSym(t, ss, buildReq(ads.CmdWrite, 2,
			wPayload(uint32(ads.IndexGroupSymbolValueByHandle), h, []byte{9, 9})))
		if got := binary.LittleEndian.Uint32(body[0:4]); got != uint32(ads.NoError) {
			t.Fatalf("write result = 0x%04X, want NoError", got)
		}
		if len(wrote) != 2 || wrote[0] != 9 {
			t.Errorf("OnWriteSymbol data = % X, want 09 09 (callback wins)", wrote)
		}
		if got := binary.LittleEndian.Uint16(value); got != 0 {
			t.Errorf("caller buffer = 0x%04X, want 0 (callback wins, value untouched)", got)
		}
	})
}

func TestSymbolicServerAttachedValueNoValueFallsBack(t *testing.T) {
	// A symbol without an attached value keeps the old behaviour: without
	// any callback the handle-based access fails with DeviceInvalidOffset.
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
}
