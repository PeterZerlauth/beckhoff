package symbol

import (
	"encoding/binary"
	"math"
	"reflect"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
)

func TestBuildParseRoundTrip(t *testing.T) {
	// A full record survives BuildEntry -> ParseEntry unchanged.
	want := Symbol{
		Name: "MAIN.stPoint", IndexGroup: 1000, IndexOffset: 100, Size: 20,
		DataType: ads.DtBigType, Type: "ST_POINT", Comment: "a struct",
		Flags: ads.SymbolFlagReadOnly,
	}
	got, err := ParseEntry(BuildEntry(&want))
	if err != nil {
		t.Fatalf("ParseEntry(BuildEntry): %v", err)
	}
	if *got != want {
		t.Errorf("round trip = %+v, want %+v", *got, want)
	}

	// Empty strings and a bit (size 0) round trip too.
	want = Symbol{Name: "MAIN.flag", DataType: ads.DtBit}
	got, err = ParseEntry(BuildEntry(&want))
	if err != nil {
		t.Fatalf("ParseEntry(BuildEntry): %v", err)
	}
	if *got != want {
		t.Errorf("round trip = %+v, want %+v", *got, want)
	}
}

func TestParseEntry(t *testing.T) {
	entry := BuildEntry(&Symbol{
		Name: "MAIN.arr", Type: "ARRAY [0..9] OF INT", Comment: "an array",
		IndexGroup: 1000, IndexOffset: 100, Size: 20, DataType: ads.DtInt16,
	})
	info, err := ParseEntry(entry)
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if info.Name != "MAIN.arr" || info.Type != "ARRAY [0..9] OF INT" || info.Comment != "an array" {
		t.Errorf("info = %+v, want name/type/comment mismatch", info)
	}
	if info.IndexGroup != 1000 || info.IndexOffset != 100 || info.Size != 20 || info.DataType != ads.DtInt16 {
		t.Errorf("info = %+v, want field mismatch", info)
	}
}

func TestParseEntryTruncated(t *testing.T) {
	// Too short for the header.
	if _, err := ParseEntry(make([]byte, 10)); err == nil {
		t.Error("ParseEntry(short) err = nil, want error")
	}

	// Header claims strings that do not fit.
	entry := BuildEntry(&Symbol{Name: "X", Type: "Y", Comment: "Z", DataType: ads.DtInt16})
	bad := append([]byte(nil), entry...)
	binary.LittleEndian.PutUint16(bad[24:26], 100) // nameLength far beyond the entry
	if _, err := ParseEntry(bad); err == nil {
		t.Error("ParseEntry(truncated strings) err = nil, want error")
	}
}

func TestTerminatedName(t *testing.T) {
	if got := TerminatedName("MAIN.x"); string(got) != "MAIN.x\x00" {
		t.Errorf("TerminatedName = %q, want NUL-terminated", got)
	}
	if got := TerminatedName(""); string(got) != "\x00" {
		t.Errorf("TerminatedName(empty) = %q, want just the NUL", got)
	}
}

func TestNameFromRequest(t *testing.T) {
	if got := NameFromRequest([]byte("MAIN.x\x00")); got != "MAIN.x" {
		t.Errorf("NameFromRequest = %q, want MAIN.x", got)
	}
	// Trailing NUL padding is trimmed.
	if got := NameFromRequest([]byte("MAIN.x\x00\x00\x00")); got != "MAIN.x" {
		t.Errorf("NameFromRequest(padded) = %q, want MAIN.x", got)
	}
	// No NUL at all: the whole buffer is the name.
	if got := NameFromRequest([]byte("MAIN.x")); got != "MAIN.x" {
		t.Errorf("NameFromRequest(no NUL) = %q, want MAIN.x", got)
	}
	if got := NameFromRequest(nil); got != "" {
		t.Errorf("NameFromRequest(nil) = %q, want empty", got)
	}
}

func TestDecodeValue(t *testing.T) {
	i64 := binary.LittleEndian.AppendUint64(nil, 0x0102030405060708)
	u32 := binary.LittleEndian.AppendUint32(nil, 0xDEADBEEF)
	r32 := make([]byte, 4)
	binary.LittleEndian.PutUint32(r32, math.Float32bits(3.5))
	r64 := make([]byte, 8)
	binary.LittleEndian.PutUint64(r64, math.Float64bits(2.5))
	// UTF-16LE "hi" followed by a NUL code unit.
	ws := []byte{0x68, 0x00, 0x69, 0x00, 0x00, 0x00}

	tests := []struct {
		name string
		dt   ads.DataType
		buf  []byte
		want any
	}{
		{"Int8", ads.DtInt8, []byte{0xFE}, int8(-2)},
		{"Int16", ads.DtInt16, []byte{0x34, 0x12}, int16(0x1234)},
		{"Int32", ads.DtInt32, []byte{0x78, 0x56, 0x34, 0x12}, int32(0x12345678)},
		{"Int64", ads.DtInt64, i64, int64(0x0102030405060708)},
		{"UInt8", ads.DtUInt8, []byte{0xAB}, uint8(0xAB)},
		{"UInt16", ads.DtUInt16, []byte{0x34, 0x12}, uint16(0x1234)},
		{"UInt32", ads.DtUInt32, u32, uint32(0xDEADBEEF)},
		{"UInt64", ads.DtUInt64, i64, uint64(0x0102030405060708)},
		{"Real32", ads.DtReal32, r32, float32(3.5)},
		{"Real64", ads.DtReal64, r64, float64(2.5)},
		{"BitTrue", ads.DtBit, []byte{1}, true},
		{"BitFalse", ads.DtBit, []byte{0}, false},
		{"BitEmpty", ads.DtBit, nil, false},
		{"StringNulTerminated", ads.DtString, []byte("hi\x00garbage"), "hi"},
		{"StringNoNul", ads.DtString, []byte("hi"), "hi"},
		{"WString", ads.DtWString, ws, "hi"},
		{"WStringEmpty", ads.DtWString, []byte{0x00, 0x00}, ""},
		// Too short for the declared type -> raw bytes.
		{"Int16TooShort", ads.DtInt16, []byte{0x01}, []byte{0x01}},
		// Types without a Go mapping -> raw bytes.
		{"Void", ads.DtVoid, []byte{1, 2}, []byte{1, 2}},
		{"BigType", ads.DtBigType, []byte{9}, []byte{9}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DecodeValue(tt.dt, tt.buf)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DecodeValue(%v, % X) = %v (%T), want %v (%T)",
					tt.dt, tt.buf, got, got, tt.want, tt.want)
			}
		})
	}
}
