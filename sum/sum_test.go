package sum_test

import (
	"bytes"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/sum"
)

// TestMarshalReadHeadersOfficialLayout pins the entry header layout against
// hand-computed bytes: [indexGroup u32][indexOffset u32][length i32], all
// little-endian.
func TestMarshalReadHeadersOfficialLayout(t *testing.T) {
	entries := []sum.ReadEntry{
		{IndexGroup: 0xF005, IndexOffset: 7, Length: 4},
		{IndexGroup: 1000, IndexOffset: 2000, Length: 2},
	}
	want := []byte{
		0x05, 0xF0, 0x00, 0x00, // index group 0xF005 (SYM_VALBYHND)
		0x07, 0x00, 0x00, 0x00, // index offset 7 (the symbol handle)
		0x04, 0x00, 0x00, 0x00, // length 4
		0xE8, 0x03, 0x00, 0x00, // index group 1000
		0xD0, 0x07, 0x00, 0x00, // index offset 2000
		0x02, 0x00, 0x00, 0x00, // length 2
	}
	if got := sum.MarshalReadHeaders(entries); !bytes.Equal(got, want) {
		t.Errorf("MarshalReadHeaders = % X, want % X", got, want)
	}
}

// TestBuildWritePayloadOfficialLayout pins the write payload layout: all
// entry headers first, then the concatenated data blocks in entry order.
func TestBuildWritePayloadOfficialLayout(t *testing.T) {
	entries := []sum.WriteEntry{
		{IndexGroup: 0xF005, IndexOffset: 3, Data: []byte{1, 2}},
		{IndexGroup: 0xF005, IndexOffset: 4, Data: []byte{9}},
	}
	want := []byte{
		0x05, 0xF0, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
		0x05, 0xF0, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x02, 0x09,
	}
	if got := sum.BuildWritePayload(entries); !bytes.Equal(got, want) {
		t.Errorf("BuildWritePayload = % X, want % X", got, want)
	}
}

func TestParseReadHeaders(t *testing.T) {
	payload := []byte{
		0x05, 0xF0, 0x00, 0x00, 0x07, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00,
		0xE8, 0x03, 0x00, 0x00, 0xD0, 0x07, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
	}
	entries, ok := sum.ParseReadHeaders(payload, 2)
	if !ok {
		t.Fatal("ParseReadHeaders rejected a well-formed payload")
	}
	if len(entries) != 2 ||
		entries[0].IndexGroup != 0xF005 || entries[0].IndexOffset != 7 || entries[0].Length != 4 ||
		entries[1].IndexGroup != 1000 || entries[1].IndexOffset != 2000 || entries[1].Length != 2 {
		t.Errorf("entries = %+v", entries)
	}
}

func TestParseReadHeadersMalformed(t *testing.T) {
	short := []byte{0x05, 0xF0, 0x00, 0x00}
	if _, ok := sum.ParseReadHeaders(short, 1); ok {
		t.Error("ParseReadHeaders accepted a payload with too few headers")
	}

	// A negative length field (0xFFFFFFFF as i32) is malformed.
	negative := []byte{0x05, 0xF0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xFF, 0xFF, 0xFF, 0xFF}
	if _, ok := sum.ParseReadHeaders(negative, 1); ok {
		t.Error("ParseReadHeaders accepted a negative length field")
	}

	if _, ok := sum.ParseReadHeaders(nil, -1); ok {
		t.Error("ParseReadHeaders accepted a negative count")
	}
}

func TestParseWriteHeaders(t *testing.T) {
	// Two entries (2 + 1 data bytes) followed by the data blocks.
	payload := []byte{
		0x05, 0xF0, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
		0x05, 0xF0, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
		0xAA, 0xBB, 0xCC,
	}
	entries, ok := sum.ParseWriteHeaders(payload, 2)
	if !ok {
		t.Fatal("ParseWriteHeaders rejected a well-formed payload")
	}
	if !bytes.Equal(entries[0].Data, []byte{0xAA, 0xBB}) || !bytes.Equal(entries[1].Data, []byte{0xCC}) {
		t.Errorf("entry data = % X / % X, want AA BB / CC", entries[0].Data, entries[1].Data)
	}
}

func TestParseWriteHeadersDataTooShort(t *testing.T) {
	// The second entry promises 5 data bytes but only 1 remain.
	payload := []byte{
		0x05, 0xF0, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
		0x05, 0xF0, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00, 0x05, 0x00, 0x00, 0x00,
		0xAA, 0xBB,
	}
	if _, ok := sum.ParseWriteHeaders(payload, 2); ok {
		t.Error("ParseWriteHeaders accepted a payload with too little data")
	}
}

func TestParseReadResponse(t *testing.T) {
	// Result codes 0 and DeviceSymbolNotFound, then a 4-byte and a 2-byte
	// data block (the failed entry keeps its slot).
	payload := []byte{
		0x00, 0x00, 0x00, 0x00,
		0x10, 0x07, 0x00, 0x00,
		0x01, 0x02, 0x03, 0x04,
		0x05, 0x06,
	}
	codes, data, err := sum.ParseReadResponse(payload, 2, []int{4, 2})
	if err != nil {
		t.Fatalf("ParseReadResponse: %v", err)
	}
	if codes[0] != ads.NoError || codes[1] != ads.DeviceSymbolNotFound {
		t.Errorf("codes = %v / %v", codes[0], codes[1])
	}
	if !bytes.Equal(data[0], []byte{1, 2, 3, 4}) || !bytes.Equal(data[1], []byte{5, 6}) {
		t.Errorf("data = % X / % X", data[0], data[1])
	}
}

func TestParseReadResponseMalformed(t *testing.T) {
	if _, _, err := sum.ParseReadResponse([]byte{0, 0}, 1, []int{4}); err == nil {
		t.Error("ParseReadResponse accepted a payload without result codes")
	}
	if _, _, err := sum.ParseReadResponse([]byte{0, 0, 0, 0}, 1, []int{4}); err == nil {
		t.Error("ParseReadResponse accepted a payload without the data block")
	}
	if _, _, err := sum.ParseReadResponse(make([]byte, 8), 2, []int{4}); err == nil {
		t.Error("ParseReadResponse accepted a size/count mismatch")
	}
}

func TestParseWriteResults(t *testing.T) {
	payload := []byte{0x00, 0x00, 0x00, 0x00, 0x0B, 0x00, 0x00, 0x00}
	codes, err := sum.ParseWriteResults(payload, 2)
	if err != nil {
		t.Fatalf("ParseWriteResults: %v", err)
	}
	if codes[0] != ads.NoError || codes[1] != ads.UnknownAmsCommand {
		t.Errorf("codes = %v / %v", codes[0], codes[1])
	}

	if _, err := sum.ParseWriteResults([]byte{0}, 1); err == nil {
		t.Error("ParseWriteResults accepted a short payload")
	}
}
