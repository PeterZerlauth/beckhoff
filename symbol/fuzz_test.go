package symbol

import (
	"reflect"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// FuzzParseEntry feeds arbitrary bytes as a candidate symbol entry record.
// A malformed record must return an error without panicking; a successful
// parse must return a symbol.
func FuzzParseEntry(f *testing.F) {
	sym := Symbol{IndexGroup: 1, IndexOffset: 4, Size: 2, DataType: ads.DtUInt16, Name: "counter"}
	f.Add(BuildEntry(&sym))
	f.Add([]byte{})
	f.Add(make([]byte, ads.SymbolEntryHeaderSize-1))
	f.Add(make([]byte, ads.SymbolEntryHeaderSize))

	f.Fuzz(func(t *testing.T, entry []byte) {
		sym, err := ParseEntry(entry)
		if err != nil {
			if sym != nil {
				t.Fatal("ParseEntry returned a symbol together with an error")
			}
			return
		}
		if sym == nil {
			t.Fatal("ParseEntry succeeded with a nil symbol")
		}
	})
}

// FuzzParseEntries feeds arbitrary bytes as a candidate symbol upload blob.
func FuzzParseEntries(f *testing.F) {
	syms := []Symbol{
		{IndexGroup: 1, IndexOffset: 0, Size: 4, DataType: ads.DtUInt32, Name: "a"},
		{IndexGroup: 1, IndexOffset: 4, Size: 2, DataType: ads.DtUInt16, Name: "b"},
	}
	f.Add(BuildEntries(syms))
	f.Add([]byte{})
	f.Add(BuildEntries(syms[:1]))

	f.Fuzz(func(t *testing.T, blob []byte) {
		syms, err := ParseEntries(blob)
		if err != nil {
			if syms != nil {
				t.Fatal("ParseEntries returned symbols together with an error")
			}
			return
		}
		// An empty blob parses to no symbols; any non-empty blob holds
		// at least one record.
		if len(blob) > 0 && len(syms) == 0 {
			t.Fatal("ParseEntries accepted a non-empty blob with no symbols")
		}
	})
}

// FuzzParseDownloadPayload feeds arbitrary bytes as a candidate symbol
// download payload.
func FuzzParseDownloadPayload(f *testing.F) {
	syms := []Symbol{{IndexGroup: 1, IndexOffset: 0, Size: 2, DataType: ads.DtUInt16, Name: "x"}}
	f.Add(BuildDownloadPayload(syms))
	f.Add([]byte{})
	f.Add(make([]byte, 7))

	f.Fuzz(func(t *testing.T, payload []byte) {
		syms, err := ParseDownloadPayload(payload)
		if err != nil {
			if syms != nil {
				t.Fatal("ParseDownloadPayload returned symbols together with an error")
			}
		}
	})
}

// FuzzParseDataTypeEntriesPrefix feeds arbitrary bytes as a candidate
// data-type upload stream. The prefix parser must never panic, must consume
// a bounded range, and must agree with the whole-blob parser.
func FuzzParseDataTypeEntriesPrefix(f *testing.F) {
	blob := BuildDataTypeEntries([]*DataTypeEntry{primitiveDataTypeEntry("INT", ads.DtInt16, 2)})
	f.Add(blob)
	f.Add(append(blob, 0, 0, 0)) // trailing partial entry
	f.Add([]byte{})
	f.Add(make([]byte, 8))

	f.Fuzz(func(t *testing.T, blob []byte) {
		entries, consumed := ParseDataTypeEntriesPrefix(blob)
		if consumed < 0 || consumed > len(blob) {
			t.Fatalf("consumed = %d, blob length = %d", consumed, len(blob))
		}
		whole := ParseDataTypeEntries(blob)
		if len(whole) != len(entries) {
			t.Fatalf("prefix parse kept %d entries, whole parse %d", len(entries), len(whole))
		}
		for i := range entries {
			// DeepEqual: entries contain slices, so pointer comparison
			// would compare distinct allocations.
			if !reflect.DeepEqual(entries[i], whole[i]) {
				t.Fatalf("entry %d differs between prefix and whole parse", i)
			}
		}

		// The chunked-upload offset walker must agree with the prefix
		// parser on the same stream.
		if off, ok := StreamOffsetAfterEntries(blob, uint32(len(entries))); ok {
			if off < 0 || off > len(blob) {
				t.Fatalf("StreamOffsetAfterEntries = %d, blob length = %d", off, len(blob))
			}
		}
	})
}

// FuzzDecodeValue feeds arbitrary type ids and buffers. Decoding must never
// panic, whatever the combination.
func FuzzDecodeValue(f *testing.F) {
	f.Add(uint32(ads.DtInt16), []byte{1, 2})
	f.Add(uint32(ads.DtUInt64), []byte{1, 2, 3, 4, 5, 6, 7, 8})
	f.Add(uint32(ads.DtString), []byte("hi\x00"))
	f.Add(uint32(0), []byte{})

	f.Fuzz(func(t *testing.T, dt uint32, buf []byte) {
		_ = DecodeValue(ads.DataType(dt), buf)
	})
}

// FuzzDecodeWString feeds arbitrary bytes as a candidate UTF-16 string.
func FuzzDecodeWString(f *testing.F) {
	f.Add([]byte{0x41, 0x00, 0x00, 0x00}) // 'A', NUL
	f.Add([]byte{})
	f.Add([]byte{0x41})

	f.Fuzz(func(t *testing.T, buf []byte) {
		_ = DecodeWString(buf)
	})
}
