package symbol

import (
	"encoding/binary"
	"reflect"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
)

func TestLookupDataType(t *testing.T) {
	tests := []struct {
		name string
		dt   ads.DataType
		size uint32
	}{
		{"BOOL", ads.DtBit, 1},
		{"SINT", ads.DtInt8, 1},
		{"USINT", ads.DtUInt8, 1},
		{"INT", ads.DtInt16, 2},
		{"UINT", ads.DtUInt16, 2},
		{"DINT", ads.DtInt32, 4},
		{"UDINT", ads.DtUInt32, 4},
		{"LINT", ads.DtInt64, 8},
		{"ULINT", ads.DtUInt64, 8},
		{"REAL", ads.DtReal32, 4},
		{"LREAL", ads.DtReal64, 8},
		{"BYTE", ads.DtUInt8, 1},
		{"WORD", ads.DtUInt16, 2},
		{"DWORD", ads.DtUInt32, 4},
		{"LWORD", ads.DtUInt64, 8},
		{"STRING", ads.DtString, 0},
		{"WSTRING", ads.DtWString, 0},
	}
	for _, tt := range tests {
		dt, size, ok := LookupDataType(tt.name)
		if !ok || dt != tt.dt || size != tt.size {
			t.Errorf("LookupDataType(%s) = (%d, %d, %v), want (%d, %d, true)",
				tt.name, dt, size, ok, tt.dt, tt.size)
		}
	}

	// The lookup is case-insensitive.
	if dt, size, ok := LookupDataType("int"); !ok || dt != ads.DtInt16 || size != 2 {
		t.Errorf("LookupDataType(int) = (%d, %d, %v), want (2, 2, true)", dt, size, ok)
	}

	// Unknown and user-defined names do not resolve.
	for _, name := range []string{"ST_POINT", "ARRAY[0..2] OF INT", "", "NOCH"} {
		if _, _, ok := LookupDataType(name); ok {
			t.Errorf("LookupDataType(%q) resolved, want false", name)
		}
	}
}

func TestDataTypeName(t *testing.T) {
	if name, ok := DataTypeName(ads.DtInt16); !ok || name != "INT" {
		t.Errorf("DataTypeName(DtInt16) = (%q, %v), want (INT, true)", name, ok)
	}
	// Shared IDs report the first canonical name (USINT comes before BYTE).
	if name, ok := DataTypeName(ads.DtUInt8); !ok || name != "USINT" {
		t.Errorf("DataTypeName(DtUInt8) = (%q, %v), want (USINT, true)", name, ok)
	}
	if _, ok := DataTypeName(ads.DtBigType); ok {
		t.Error("DataTypeName(DtBigType) resolved, want false")
	}
}

// primitiveDataTypeEntry builds a minimal data type entry of the given
// primitive type.
func primitiveDataTypeEntry(name string, dt ads.DataType, size uint32) *DataTypeEntry {
	return &DataTypeEntry{
		EntryName: name, TypeName: name, BaseTypeID: dt, Size: size,
		Flags: DataTypeFlagDataType, Version: 1,
	}
}

func TestParseDataTypePrimitiveEntry(t *testing.T) {
	blob := BuildDataTypeEntries([]*DataTypeEntry{primitiveDataTypeEntry("INT", ads.DtInt16, 2)})

	entries := ParseDataTypeEntries(blob)
	if len(entries) != 1 {
		t.Fatalf("parsed %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.EntryName != "INT" || e.TypeName != "INT" || e.Comment != "" {
		t.Errorf("names = (%q, %q, %q), want (INT, INT, \"\")", e.EntryName, e.TypeName, e.Comment)
	}
	if e.BaseTypeID != ads.DtInt16 || e.Size != 2 || e.Flags != DataTypeFlagDataType {
		t.Errorf("header = (%d, %d, %#04X), want (2, 2, 0x1)", e.BaseTypeID, e.Size, e.Flags)
	}
	if e.Version != 1 || e.HashValue != 0 || e.TypeHashValue != 0 {
		t.Errorf("bookkeeping = (%d, %d, %d), want (1, 0, 0)", e.Version, e.HashValue, e.TypeHashValue)
	}
	if e.ArrayDim != 0 || len(e.ArrayInfos) != 0 || len(e.SubItems) != 0 || len(e.Enums) != 0 {
		t.Errorf("unexpected sections: dim=%d arrays=%d subs=%d enums=%d",
			e.ArrayDim, len(e.ArrayInfos), len(e.SubItems), len(e.Enums))
	}
}

func TestParseDataTypeStructEntry(t *testing.T) {
	structEntry := &DataTypeEntry{
		EntryName: "ST_POINT", TypeName: "ST_POINT", BaseTypeID: ads.DtBigType,
		Size: 8, Flags: DataTypeFlagDataType,
		SubItems: []*DataTypeEntry{
			{
				EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32,
				Size: 4, Offset: 0, Flags: DataTypeFlagDataItem,
			},
			{
				EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32,
				Size: 4, Offset: 32, Flags: DataTypeFlagDataItem,
			},
		},
	}
	blob := BuildDataTypeEntries([]*DataTypeEntry{structEntry})

	entries := ParseDataTypeEntries(blob)
	if len(entries) != 1 {
		t.Fatalf("parsed %d entries, want 1", len(entries))
	}
	e := entries[0]
	if len(e.SubItems) != 2 {
		t.Fatalf("sub items = %d, want 2", len(e.SubItems))
	}
	if e.SubItems[0].EntryName != "X" || e.SubItems[0].BaseTypeID != ads.DtReal32 ||
		e.SubItems[0].Offset != 0 || e.SubItems[0].Flags != DataTypeFlagDataItem {
		t.Errorf("sub item 0 = %+v", e.SubItems[0])
	}
	if e.SubItems[1].EntryName != "Y" || e.SubItems[1].Offset != 32 {
		t.Errorf("sub item 1 = %+v", e.SubItems[1])
	}
}

func TestParseDataTypeArrayEntry(t *testing.T) {
	e := primitiveDataTypeEntry("ARRAY [0..1] OF INT", ads.DtInt16, 4)
	e.ArrayDim = 2
	e.ArrayInfos = []ArrayInfo{{LowerBound: 0, Elements: 2}, {LowerBound: 0, Elements: 3}}

	blob := BuildDataTypeEntries([]*DataTypeEntry{e})
	entries := ParseDataTypeEntries(blob)
	if len(entries) != 1 {
		t.Fatalf("parsed %d entries, want 1", len(entries))
	}
	got := entries[0]
	if got.ArrayDim != 2 || len(got.ArrayInfos) != 2 {
		t.Fatalf("array = (dim %d, %d infos), want (2, 2)", got.ArrayDim, len(got.ArrayInfos))
	}
	if got.ArrayInfos[0] != (ArrayInfo{LowerBound: 0, Elements: 2}) ||
		got.ArrayInfos[1] != (ArrayInfo{LowerBound: 0, Elements: 3}) {
		t.Errorf("array infos = %+v", got.ArrayInfos)
	}
}

func TestParseDataTypeEnumEntry(t *testing.T) {
	e := primitiveDataTypeEntry("E_COLOR", ads.DtInt16, 2)
	e.Flags |= DataTypeFlagEnumInfos
	e.Enums = []EnumInfo{
		{Name: "Red", Value: []byte{0, 0}},
		{Name: "Green", Value: []byte{1, 0}},
	}

	blob := BuildDataTypeEntries([]*DataTypeEntry{e})
	entries := ParseDataTypeEntries(blob)
	if len(entries) != 1 {
		t.Fatalf("parsed %d entries, want 1", len(entries))
	}
	got := entries[0]
	if len(got.Enums) != 2 {
		t.Fatalf("enums = %d, want 2", len(got.Enums))
	}
	if got.Enums[0].Name != "Red" || got.Enums[0].Value[0] != 0 {
		t.Errorf("enum 0 = %+v", got.Enums[0])
	}
	if got.Enums[1].Name != "Green" || got.Enums[1].Value[0] != 1 {
		t.Errorf("enum 1 = %+v", got.Enums[1])
	}
}

func TestParseDataTypeOptionalSections(t *testing.T) {
	e := primitiveDataTypeEntry("ST_GUID", ads.DtBigType, 3)
	e.Flags |= DataTypeFlagTypeGuid | DataTypeFlagCopyMask | DataTypeFlagExtendedFlags
	e.TypeGuid = []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	e.CopyMask = []byte{0xAA, 0xBB, 0xCC}
	e.ExtendedFlags = 0xDEADBEEF

	blob := BuildDataTypeEntries([]*DataTypeEntry{e})
	entries := ParseDataTypeEntries(blob)
	if len(entries) != 1 {
		t.Fatalf("parsed %d entries, want 1", len(entries))
	}
	got := entries[0]
	if len(got.TypeGuid) != 16 || got.TypeGuid[15] != 16 {
		t.Errorf("type guid = % X", got.TypeGuid)
	}
	if !reflect.DeepEqual(got.CopyMask, []byte{0xAA, 0xBB, 0xCC}) {
		t.Errorf("copy mask = % X", got.CopyMask)
	}
	if got.ExtendedFlags != 0xDEADBEEF {
		t.Errorf("extended flags = 0x%08X", got.ExtendedFlags)
	}
}

// buildWithSections builds an entry with the given flags, appends raw
// section bytes (the codec does not model them) and patches the declared
// entry length.
func buildWithSections(e *DataTypeEntry, sections ...[]byte) []byte {
	buf := BuildDataTypeEntry(e)
	for _, s := range sections {
		buf = append(buf, s...)
	}
	binary.LittleEndian.PutUint32(buf[0:4], uint32(len(buf)))
	return buf
}

func methodInfosSection() []byte {
	// One method entry: a u32 length (8, including the field) plus 4 bytes.
	return []byte{
		1, 0, // count
		8, 0, 0, 0, // entry length
		0, 0, 0, 0, // entry payload
	}
}

func attributesSection() []byte {
	// One attribute: name "ok", value "1".
	return []byte{
		1, 0, // count
		2, 'o', 'k', 0, // name
		1, '1', 0, // value
	}
}

func refactorInfoSection() []byte {
	// One chain link without the next bit: word 1 (count), name "a".
	return []byte{
		1, 0, 0, 0, // count/next word, chain ends
		1, 0, // name length
		'a', 0, // name
	}
}

func deRefsSection() []byte {
	// One 16-byte DeRef entry.
	return append([]byte{1, 0}, make([]byte, 16)...)
}

func extendedEnumInfosSection() []byte {
	// One size-prefixed entry: total size 4, 2 payload bytes.
	return []byte{1, 0, 4, 0, 0, 0}
}

func softwareProtectionSection() []byte {
	// One level, no reserved word.
	return []byte{1, 0, 0, 0, 2, 0}
}

func TestParseDataTypeSkippedSections(t *testing.T) {
	// An entry carrying every unmodeled section still parses, and a second
	// entry behind it stays aligned — the skipped sections consume exactly
	// their declared bytes.
	e := primitiveDataTypeEntry("ST_SKIPPED", ads.DtBigType, 1)
	e.Flags |= DataTypeFlagMethodInfos | DataTypeFlagAttributes |
		DataTypeFlagRefactorInfo | DataTypeFlagDeRefTypeItem |
		DataTypeFlagExtendedEnumInfos | DataTypeFlagSoftwareProtection

	blob := buildWithSections(e,
		methodInfosSection(), attributesSection(), refactorInfoSection(),
		deRefsSection(), extendedEnumInfosSection(), softwareProtectionSection())

	// A valid entry follows in the same stream.
	blob = append(blob, BuildDataTypeEntries([]*DataTypeEntry{
		primitiveDataTypeEntry("AFTER", ads.DtInt16, 2),
	})...)

	entries := ParseDataTypeEntries(blob)
	if len(entries) != 2 {
		t.Fatalf("parsed %d entries, want 2", len(entries))
	}
	if entries[0].EntryName != "ST_SKIPPED" || entries[1].EntryName != "AFTER" {
		t.Errorf("names = (%q, %q)", entries[0].EntryName, entries[1].EntryName)
	}
}

func TestParseDataTypeEntriesResync(t *testing.T) {
	good := BuildDataTypeEntries([]*DataTypeEntry{primitiveDataTypeEntry("INT", ads.DtInt16, 2)})

	t.Run("MalformedEntrySkipped", func(t *testing.T) {
		// A truncated string length: the entry declares more string bytes
		// than it holds — it is skipped on its declared length and the
		// next entry parses.
		bad := make([]byte, dataTypeEntryMinSize+10)
		binary.LittleEndian.PutUint32(bad[0:4], uint32(len(bad)))
		binary.LittleEndian.PutUint16(bad[32:34], 500) // impossible entry name length

		blob := append(append([]byte(nil), bad...), good...)
		entries := ParseDataTypeEntries(blob)
		if len(entries) != 1 || entries[0].EntryName != "INT" {
			t.Fatalf("entries = %+v, want the good entry after the skip", entries)
		}
	})

	t.Run("OverDeclaredEntryEndsStream", func(t *testing.T) {
		// An entry declaring more bytes than the stream holds ends the
		// stream like in the official stack.
		over := make([]byte, dataTypeEntryMinSize)
		binary.LittleEndian.PutUint32(over[0:4], uint32(len(over)+100))
		blob := append(append([]byte(nil), over...), good...)
		if entries := ParseDataTypeEntries(blob); len(entries) != 0 {
			t.Errorf("entries = %+v, want none (the stream ended)", entries)
		}
	})

	t.Run("EmptyBlob", func(t *testing.T) {
		if entries := ParseDataTypeEntries(nil); len(entries) != 0 {
			t.Errorf("entries = %+v, want none", entries)
		}
		if entries := ParseDataTypeEntries([]byte{1, 2, 3}); len(entries) != 0 {
			t.Errorf("entries = %+v, want none", entries)
		}
	})
}

func TestParseDataTypeEntriesPrefix(t *testing.T) {
	first := BuildDataTypeEntry(primitiveDataTypeEntry("INT", ads.DtInt16, 2))
	second := BuildDataTypeEntry(primitiveDataTypeEntry("DINT", ads.DtInt32, 4))
	split := len(second) / 2

	// The first entry parses whole; the split second stays unconsumed.
	entries, consumed := ParseDataTypeEntriesPrefix(append(append([]byte(nil), first...), second[:split]...))
	if len(entries) != 1 || entries[0].EntryName != "INT" {
		t.Fatalf("entries = %+v, want the INT entry", entries)
	}
	if consumed != len(first) {
		t.Errorf("consumed = %d, want %d", consumed, len(first))
	}

	// The completed stream parses whole.
	entries, consumed = ParseDataTypeEntriesPrefix(append(append([]byte(nil), first...), second...))
	if len(entries) != 2 || consumed != len(first)+len(second) {
		t.Errorf("entries = %d, consumed = %d, want 2 / %d", len(entries), consumed, len(first)+len(second))
	}
}

func TestBuildDataTypeRoundTrip(t *testing.T) {
	want := &DataTypeEntry{
		EntryName: "ST_FULL", TypeName: "ST_FULL", Comment: "all sections",
		Version: 3, HashValue: 0x1111, TypeHashValue: 0x2222,
		Size: 12, Offset: 64, BaseTypeID: ads.DtBigType,
		Flags: DataTypeFlagDataType | DataTypeFlagTypeGuid | DataTypeFlagCopyMask |
			DataTypeFlagExtendedFlags,
		ArrayDim:   1,
		ArrayInfos: []ArrayInfo{{LowerBound: 0, Elements: 3}},
		SubItems: []*DataTypeEntry{
			{EntryName: "A", TypeName: "INT", BaseTypeID: ads.DtInt16, Size: 2, Offset: 0},
			{EntryName: "B", TypeName: "DINT", BaseTypeID: ads.DtInt32, Size: 4, Offset: 16},
		},
		TypeGuid:      []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 15, 14, 13, 12, 11, 10},
		CopyMask:      []byte{0xFF, 0x0F, 0xAA, 0x55, 0x12, 0x34, 0x56, 0x78, 0x9A, 0xBC, 0xDE, 0xF0},
		ExtendedFlags: 0xABCD,
	}
	// The enum section goes on a separate entry: its values are the enum's
	// Size bytes wide, which a 12-byte struct would not carry.
	enumEntry := &DataTypeEntry{
		EntryName: "E_FULL", TypeName: "E_FULL", BaseTypeID: ads.DtInt16,
		Size: 2, Flags: DataTypeFlagDataType | DataTypeFlagEnumInfos,
		Enums: []EnumInfo{{Name: "One", Value: []byte{1, 0}}, {Name: "Two", Value: []byte{2, 0}}},
	}

	got := ParseDataTypeEntries(BuildDataTypeEntries([]*DataTypeEntry{want, enumEntry}))
	if len(got) != 2 {
		t.Fatalf("parsed %d entries, want 2", len(got))
	}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("round trip =\n%+v\nwant\n%+v", got[0], want)
	}
	if !reflect.DeepEqual(got[1], enumEntry) {
		t.Errorf("enum round trip =\n%+v\nwant\n%+v", got[1], enumEntry)
	}
}

func BenchmarkDataTypeParse(b *testing.B) {
	// A representative struct type: a base entry with two members.
	blob := BuildDataTypeEntries([]*DataTypeEntry{{
		EntryName: "ST_BENCH", TypeName: "ST_BENCH", BaseTypeID: ads.DtBigType,
		Size: 8, Flags: DataTypeFlagDataType,
		SubItems: []*DataTypeEntry{
			{EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 0},
			{EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 32},
		},
	}})

	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		entries := ParseDataTypeEntries(blob)
		if len(entries) != 1 {
			b.Fatal("parse failed")
		}
	}
}

// TestParseDataTypeMalformedOptionalSections exercises the failure paths of
// the unmodeled optional sections: a malformed section makes the entry
// unparseable, and the parser must skip it on its declared length and keep
// the stream aligned for the next entry (the official resync behavior).
func TestParseDataTypeMalformedOptionalSections(t *testing.T) {
	// refactorChain builds n refactor-info links that all carry the next
	// bit, so the chain exceeds the official limit.
	refactorChain := func(n int) []byte {
		var buf []byte
		for i := 0; i < n; i++ {
			buf = binary.LittleEndian.AppendUint32(buf, refactorInfoNextBit|1)
			buf = binary.LittleEndian.AppendUint16(buf, 1)
			buf = append(buf, 'a', 0)
		}
		return buf
	}

	tests := []struct {
		name     string
		flag     DataTypeFlags
		sections []byte
	}{
		{"TypeGuidTruncated", DataTypeFlagTypeGuid, make([]byte, 15)},
		{"CopyMaskTruncated", DataTypeFlagCopyMask, nil},
		{"MethodInfosCountTruncated", DataTypeFlagMethodInfos, []byte{1}},
		{"MethodInfosEntryLenTruncated", DataTypeFlagMethodInfos, []byte{1, 0, 8, 0}},
		{"MethodInfosEntryLenTooSmall", DataTypeFlagMethodInfos, []byte{1, 0, 2, 0, 0, 0, 0, 0, 0, 0}},
		{"MethodInfosEntryLenOverSpan", DataTypeFlagMethodInfos, []byte{1, 0, 100, 0, 0, 0}},
		{"AttributesCountTruncated", DataTypeFlagAttributes, []byte{1}},
		{"AttributesNameMissing", DataTypeFlagAttributes, []byte{1, 0}},
		{"AttributesNameTruncated", DataTypeFlagAttributes, []byte{1, 0, 2, 'o'}},
		{"AttributesValueMissing", DataTypeFlagAttributes, []byte{1, 0, 1, 'o', 0}},
		{"AttributesValueTruncated", DataTypeFlagAttributes, []byte{1, 0, 1, 'o', 0, 1, '1'}},
		{"EnumInfosCountTruncated", DataTypeFlagEnumInfos, []byte{1}},
		{"EnumInfosNameTruncated", DataTypeFlagEnumInfos, []byte{1, 0, 2, 'A'}},
		{"EnumInfosValueTruncated", DataTypeFlagEnumInfos, []byte{1, 0, 1, 'A', 0, 1}},
		{"RefactorInfoHeaderTruncated", DataTypeFlagRefactorInfo, []byte{1, 0, 0, 1}},
		{"RefactorInfoNameTruncated", DataTypeFlagRefactorInfo, []byte{1, 0, 0, 0, 2, 0, 'a'}},
		{"RefactorInfoChainTooLong", DataTypeFlagRefactorInfo, refactorChain(maxRefactorInfoChain + 1)},
		{"DeRefsCountTruncated", DataTypeFlagDeRefTypeItem, []byte{1}},
		{"DeRefsOverSpan", DataTypeFlagDeRefTypeItem, append([]byte{2, 0}, make([]byte, 16)...)},
		{"ExtendedEnumInfosCountTruncated", DataTypeFlagExtendedEnumInfos, []byte{1}},
		{"ExtendedEnumInfosItemLenTruncated", DataTypeFlagExtendedEnumInfos, []byte{1, 0, 4}},
		{"ExtendedEnumInfosItemLenTooSmall", DataTypeFlagExtendedEnumInfos, []byte{1, 0, 1, 0}},
		{"ExtendedEnumInfosItemLenOverSpan", DataTypeFlagExtendedEnumInfos, []byte{1, 0, 100, 0}},
		{"SoftwareProtectionHeaderTruncated", DataTypeFlagSoftwareProtection, []byte{1, 0, 0}},
		{"SoftwareProtectionOverSpan", DataTypeFlagSoftwareProtection, []byte{2, 0, 0, 0, 1, 0}},
		{"ExtendedFlagsTruncated", DataTypeFlagExtendedFlags, make([]byte, 3)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Build the entry without the section flag so the encoder
			// emits nothing for it, then set the flag bit in the header
			// and append the malformed section bytes. The modeled
			// sections (type GUID, copy mask, enum infos, extended
			// flags) would otherwise be emitted valid by the encoder.
			e := primitiveDataTypeEntry("MALFORMED", ads.DtInt16, 2)
			buf := BuildDataTypeEntries([]*DataTypeEntry{e})
			flags := binary.LittleEndian.Uint32(buf[28:32])
			binary.LittleEndian.PutUint32(buf[28:32], flags|uint32(tc.flag))
			blob := append(buf, tc.sections...)
			binary.LittleEndian.PutUint32(blob[0:4], uint32(len(blob)))

			// A valid entry follows: the stream must stay aligned.
			blob = append(blob, BuildDataTypeEntries([]*DataTypeEntry{
				primitiveDataTypeEntry("AFTER", ads.DtInt16, 2),
			})...)

			entries := ParseDataTypeEntries(blob)
			if len(entries) != 1 || entries[0].EntryName != "AFTER" {
				t.Fatalf("entries = %+v, want only AFTER after skipping the malformed entry", entries)
			}
		})
	}
}

// TestStreamOffsetAfterEntriesMalformed covers the failure paths of the
// chunked-upload offset walker.
func TestStreamOffsetAfterEntriesMalformed(t *testing.T) {
	good := BuildDataTypeEntries([]*DataTypeEntry{primitiveDataTypeEntry("INT", ads.DtInt16, 2)})

	t.Run("TruncatedLengthHeader", func(t *testing.T) {
		if _, ok := StreamOffsetAfterEntries([]byte{1, 2}, 1); ok {
			t.Error("two-byte blob accepted, want false")
		}
	})

	t.Run("EntryLenTooSmall", func(t *testing.T) {
		blob := make([]byte, dataTypeEntryMinSize)
		binary.LittleEndian.PutUint32(blob[0:4], 10) // below the minimum
		if _, ok := StreamOffsetAfterEntries(blob, 1); ok {
			t.Error("undersized entry length accepted, want false")
		}
	})

	t.Run("EntryLenOverBlob", func(t *testing.T) {
		blob := make([]byte, 8)
		binary.LittleEndian.PutUint32(blob[0:4], 1000)
		if _, ok := StreamOffsetAfterEntries(blob, 1); ok {
			t.Error("over-declared entry length accepted, want false")
		}
	})

	t.Run("ValidStream", func(t *testing.T) {
		off, ok := StreamOffsetAfterEntries(good, 1)
		if !ok {
			t.Fatal("valid stream rejected")
		}
		if off != len(good) {
			t.Errorf("offset = %d, want %d", off, len(good))
		}
	})
}

func BenchmarkDataTypeBuild(b *testing.B) {
	entry := &DataTypeEntry{
		EntryName: "ST_BENCH", TypeName: "ST_BENCH", BaseTypeID: ads.DtBigType,
		Size: 8, Flags: DataTypeFlagDataType,
		SubItems: []*DataTypeEntry{
			{EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 0},
			{EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 32},
		},
	}

	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if len(BuildDataTypeEntries([]*DataTypeEntry{entry})) == 0 {
			b.Fatal("build failed")
		}
	}
}
