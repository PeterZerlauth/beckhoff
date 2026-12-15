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
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("round trip = %+v, want %+v", *got, want)
	}

	// Empty strings and a bit (size 0) round trip too.
	want = Symbol{Name: "MAIN.flag", DataType: ads.DtBit}
	got, err = ParseEntry(BuildEntry(&want))
	if err != nil {
		t.Fatalf("ParseEntry(BuildEntry): %v", err)
	}
	if !reflect.DeepEqual(*got, want) {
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

func TestEncodeString(t *testing.T) {
	// STRING: raw bytes plus NUL terminator.
	got, err := EncodeString(ads.DtString, "hi", 8)
	if err != nil {
		t.Fatalf("EncodeString: %v", err)
	}
	if string(got) != "hi\x00" {
		t.Errorf("EncodeString = %q, want %q", got, "hi\x00")
	}

	// Truncation keeps the terminator.
	got, err = EncodeString(ads.DtString, "hello world", 5)
	if err != nil {
		t.Fatalf("EncodeString(truncate): %v", err)
	}
	if string(got) != "hell\x00" {
		t.Errorf("EncodeString(truncate) = %q, want %q", got, "hell\x00")
	}

	// Empty string: just the terminator.
	got, err = EncodeString(ads.DtString, "", 4)
	if err != nil {
		t.Fatalf("EncodeString(empty): %v", err)
	}
	if string(got) != "\x00" {
		t.Errorf("EncodeString(empty) = %q, want %q", got, "\x00")
	}

	// Size 0 cannot hold a terminated string.
	if _, err := EncodeString(ads.DtString, "x", 0); err == nil {
		t.Error("EncodeString(size 0) err = nil, want error")
	}

	// Non-string types are rejected.
	if _, err := EncodeString(ads.DtInt16, "x", 4); err == nil {
		t.Error("EncodeString(Int16) err = nil, want error")
	}
}

func TestEncodeWString(t *testing.T) {
	// UTF-16LE plus NUL code unit; round trips through DecodeValue.
	got, err := EncodeWString("hi", 8)
	if err != nil {
		t.Fatalf("EncodeWString: %v", err)
	}
	if len(got) != 6 || binary.LittleEndian.Uint16(got) != 'h' ||
		binary.LittleEndian.Uint16(got[2:]) != 'i' ||
		binary.LittleEndian.Uint16(got[4:]) != 0 {
		t.Errorf("EncodeWString = % X, want 68 00 69 00 00 00", got)
	}
	if v := DecodeValue(ads.DtWString, got); v != "hi" {
		t.Errorf("round trip = %v, want hi", v)
	}

	// Truncation at a code unit boundary, terminator preserved.
	got, err = EncodeWString("abcdef", 6) // 2 units + NUL
	if err != nil {
		t.Fatalf("EncodeWString(truncate): %v", err)
	}
	if v := DecodeValue(ads.DtWString, got); v != "ab" {
		t.Errorf("truncated round trip = %q, want %q", v, "ab")
	}

	// A truncated string must not end on a lone high surrogate. Encode a
	// rune outside the BMP ("😀" is a surrogate pair) into a buffer that
	// fits only one unit of the pair, then check the result decodes cleanly.
	got, err = EncodeWString("\U0001F600x", 4) // 1 unit + NUL
	if err != nil {
		t.Fatalf("EncodeWString(surrogate): %v", err)
	}
	if v := DecodeValue(ads.DtWString, got); v != "" {
		t.Errorf("surrogate truncation = %q, want empty (pair dropped)", v)
	}

	// Symbols smaller than 2 bytes cannot hold a terminated string.
	if _, err := EncodeWString("x", 1); err == nil {
		t.Error("EncodeWString(size 1) err = nil, want error")
	}

	// WSTRING(0): a 2-byte symbol holds just the terminator. The
	// truncation path must not index into the emptied unit slice.
	got, err = EncodeWString("x", 2)
	if err != nil {
		t.Fatalf("EncodeWString(size 2): %v", err)
	}
	if v := DecodeValue(ads.DtWString, got); v != "" {
		t.Errorf("WSTRING(0) = %q, want empty", v)
	}
	if len(got) != 2 {
		t.Errorf("WSTRING(0) = % X, want 2 bytes of NUL", got)
	}
}

func TestBuildParseEntriesRoundTrip(t *testing.T) {
	syms := []Symbol{
		{Name: "MAIN.b", IndexGroup: 1, IndexOffset: 8, Size: 2, DataType: ads.DtInt16, Type: "INT"},
		{Name: "MAIN.a", IndexGroup: 1, IndexOffset: 0, Size: 4, DataType: ads.DtUInt32, Type: "UDINT", Comment: "a counter"},
		{Name: "MAIN.c", DataType: ads.DtBit}, // bit symbol: size 0, no type/comment
	}
	blob := BuildEntries(syms)
	got, err := ParseEntries(blob)
	if err != nil {
		t.Fatalf("ParseEntries: %v", err)
	}
	if len(got) != len(syms) {
		t.Fatalf("parsed %d symbols, want %d", len(got), len(syms))
	}
	for i := range syms {
		if !reflect.DeepEqual(got[i], syms[i]) {
			t.Errorf("symbol %d = %+v, want %+v", i, got[i], syms[i])
		}
	}
}

func TestParseEntriesTruncated(t *testing.T) {
	blob := BuildEntries([]Symbol{{Name: "MAIN.a", Type: "INT", DataType: ads.DtInt16}})

	// Truncated entry-length field.
	if _, err := ParseEntries(blob[:2]); err == nil {
		t.Error("ParseEntries(truncated length) err = nil, want error")
	}

	// Entry length beyond the blob.
	bad := append([]byte(nil), blob...)
	binary.LittleEndian.PutUint32(bad[0:4], uint32(len(blob)+10))
	if _, err := ParseEntries(bad); err == nil {
		t.Error("ParseEntries(oversized entry) err = nil, want error")
	}

	// Entry length below the header size.
	bad = append([]byte(nil), blob...)
	binary.LittleEndian.PutUint32(bad[0:4], 4)
	if _, err := ParseEntries(bad); err == nil {
		t.Error("ParseEntries(tiny entry) err = nil, want error")
	}

	// Entry length intact but the entry content fails to parse: the name
	// length inside the entry claims more than the entry holds.
	bad = append([]byte(nil), blob...)
	binary.LittleEndian.PutUint16(bad[24:26], 100)
	if _, err := ParseEntries(bad); err == nil {
		t.Error("ParseEntries(unparseable entry) err = nil, want error")
	}
}

func TestHash(t *testing.T) {
	// FNV-1a test vector for "a".
	if got := Hash([]byte("a")); got != 0xe40c292c {
		t.Errorf("Hash(\"a\") = 0x%08X, want 0xE40C292C", got)
	}
	// Deterministic, and different blobs hash differently.
	blob := []byte("hello")
	if Hash(blob) != Hash(blob) {
		t.Error("Hash is not deterministic")
	}
	if Hash(blob) == Hash([]byte("hellp")) {
		t.Error("Hash collides for different inputs")
	}
}

func TestParseEntryTruncatedStrings(t *testing.T) {
	// TestParseEntryTruncated already covers the name length. Here the type
	// and comment length fields claim more than the entry holds.
	entry := BuildEntry(&Symbol{Name: "X", Type: "Y", Comment: "Z", DataType: ads.DtInt16})

	bad := append([]byte(nil), entry...)
	binary.LittleEndian.PutUint16(bad[26:28], 100) // typeLength beyond the entry
	if _, err := ParseEntry(bad); err == nil {
		t.Error("ParseEntry(truncated type) err = nil, want error")
	}

	bad = append([]byte(nil), entry...)
	binary.LittleEndian.PutUint16(bad[28:30], 100) // commentLength beyond the entry
	if _, err := ParseEntry(bad); err == nil {
		t.Error("ParseEntry(truncated comment) err = nil, want error")
	}
}

// TestBuildParseDownloadPayload covers the ADSIGRP_SYM_DOWNLOAD payload
// codec: the version-1 upload-info header plus the AdsSymbolEntry blob, and
// the header/blob consistency checks ParseDownloadPayload applies.
func TestBuildParseDownloadPayload(t *testing.T) {
	syms := []Symbol{
		{Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 5, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"},
		{Name: "MAIN.sGreeting", IndexGroup: 1, IndexOffset: 6, Size: 16, DataType: ads.DtString, Type: "STRING", Comment: "hello"},
	}

	payload := BuildDownloadPayload(syms)

	// The header mirrors the UPLOADINFO record: count + blob size.
	if got := binary.LittleEndian.Uint32(payload[0:4]); got != 2 {
		t.Errorf("declared count = %d, want 2", got)
	}
	blob := payload[8:]
	if got := binary.LittleEndian.Uint32(payload[4:8]); uint32(len(blob)) != got {
		t.Errorf("declared blob size = %d, want %d", got, len(blob))
	}
	// The blob part is exactly the upload wire format.
	gotBlob, err := ParseEntries(blob)
	if err != nil {
		t.Fatalf("ParseEntries(blob): %v", err)
	}
	if len(gotBlob) != 2 || !reflect.DeepEqual(gotBlob[0], syms[0]) || !reflect.DeepEqual(gotBlob[1], syms[1]) {
		t.Errorf("blob entries = %+v, want %+v", gotBlob, syms)
	}

	// Full round trip through the payload codec.
	got, err := ParseDownloadPayload(payload)
	if err != nil {
		t.Fatalf("ParseDownloadPayload: %v", err)
	}
	if len(got) != len(syms) {
		t.Fatalf("parsed %d symbols, want %d", len(got), len(syms))
	}
	for i := range syms {
		if !reflect.DeepEqual(got[i], syms[i]) {
			t.Errorf("symbol %d = %+v, want %+v", i, got[i], syms[i])
		}
	}

	// An empty table yields the 8-byte header alone and parses back empty.
	empty := BuildDownloadPayload(nil)
	if len(empty) != 8 {
		t.Errorf("empty payload = %d bytes, want 8", len(empty))
	}
	got, err = ParseDownloadPayload(empty)
	if err != nil {
		t.Fatalf("ParseDownloadPayload(empty): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("empty table parsed %d symbols, want 0", len(got))
	}
}

func TestParseDownloadPayloadInvalid(t *testing.T) {
	syms := []Symbol{{Name: "MAIN.a", IndexGroup: 1, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"}}
	payload := BuildDownloadPayload(syms)

	// Payload shorter than the header.
	if _, err := ParseDownloadPayload(payload[:4]); err == nil {
		t.Error("ParseDownloadPayload(short) err = nil, want error")
	}

	// Declared blob size beyond the payload.
	bad := append([]byte(nil), payload...)
	binary.LittleEndian.PutUint32(bad[4:8], uint32(len(payload)+10))
	if _, err := ParseDownloadPayload(bad); err == nil {
		t.Error("ParseDownloadPayload(oversized blob) err = nil, want error")
	}

	// Declared count inconsistent with the blob.
	bad = append([]byte(nil), payload...)
	binary.LittleEndian.PutUint32(bad[0:4], 7)
	if _, err := ParseDownloadPayload(bad); err == nil {
		t.Error("ParseDownloadPayload(bad count) err = nil, want error")
	}

	// Blob itself truncated (header intact, entries cut).
	if _, err := ParseDownloadPayload(payload[:len(payload)-3]); err == nil {
		t.Error("ParseDownloadPayload(truncated blob) err = nil, want error")
	}
}
