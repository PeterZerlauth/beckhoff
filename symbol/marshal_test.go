package symbol

import (
	"encoding/binary"
	"math"
	"reflect"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// The typed-value codec tests build data type entries the way a TwinCAT
// server uploads them (struct members with byte offsets, arrays with a
// TypeName element reference, enums with their base type) and verify the
// dynamic decode/encode round trip, the wire round trip through
// BuildDataTypeEntries/ParseDataTypeEntries, and the error paths.

// stPoint models the uploaded entry of a STRUCT ST_POINT { X : REAL; Y :
// REAL } END_STRUCT: two REAL members at byte offsets 0 and 4.
func stPointEntry() *DataTypeEntry {
	return &DataTypeEntry{
		EntryName: "ST_POINT", TypeName: "ST_POINT",
		Size: 8, BaseTypeID: ads.DtBigType, Flags: DataTypeFlagDataType,
		SubItems: []*DataTypeEntry{
			{EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 0},
			{EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 4},
		},
	}
}

func realBytes(f float32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, math.Float32bits(f))
	return b
}

// concatBytes joins the byte slices into one buffer.
func concatBytes(parts ...[]byte) []byte {
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	out := make([]byte, 0, size)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestTypeRegistryLookup(t *testing.T) {
	reg := NewTypeRegistry([]*DataTypeEntry{
		{EntryName: "ST_POINT"},
		{EntryName: "ARRAY[0..2] OF ST_POINT"},
		{EntryName: "E_COLOR"},
	})

	cases := []struct {
		name string
		want string
		ok   bool
	}{
		{"ST_POINT", "ST_POINT", true},
		{"st_point", "ST_POINT", true},
		{"  ST_POINT  ", "ST_POINT", true},
		{"ARRAY[0..2] OF ST_POINT", "ARRAY[0..2] OF ST_POINT", true},
		{"ARRAY [0..2] OF ST_POINT", "ARRAY[0..2] OF ST_POINT", true}, // spacing varies
		{"array[0..2] of st_point", "ARRAY[0..2] OF ST_POINT", true},
		{"E_COLOR", "E_COLOR", true},
		{"INT", "", false},        // primitives are not data type entries
		{"", "", false},           // empty name
		{"ST_UNKNOWN", "", false}, // unknown type
	}
	for _, tc := range cases {
		e, ok := reg.Lookup(tc.name)
		if ok != tc.ok {
			t.Errorf("Lookup(%q) ok = %v, want %v", tc.name, ok, tc.ok)
			continue
		}
		if ok && e.EntryName != tc.want {
			t.Errorf("Lookup(%q) = %q, want %q", tc.name, e.EntryName, tc.want)
		}
	}

	// The zero registry resolves nothing; a nil registry is safe.
	var zero TypeRegistry
	if _, ok := zero.Lookup("ST_POINT"); ok {
		t.Error("zero registry resolved a name")
	}
	var nilReg *TypeRegistry
	if _, ok := nilReg.Lookup("ST_POINT"); ok {
		t.Error("nil registry resolved a name")
	}
}

func TestDecodeEncodeStructRoundTrip(t *testing.T) {
	// ST_MIX { n : DINT; f : REAL; s : STRING[4]; flag : BOOL; sub : ST_SUB }
	// with a nested struct member declared through the registry (its own
	// sub items live on the top-level ST_SUB entry): DINT at 0, REAL at 4,
	// STRING at 8, BOOL at 12, ST_SUB at 14 (2-byte aligned), size 20.
	sub := &DataTypeEntry{
		EntryName: "ST_SUB", BaseTypeID: ads.DtBigType, Size: 4,
		SubItems: []*DataTypeEntry{
			{EntryName: "V", TypeName: "UINT", BaseTypeID: ads.DtUInt16, Size: 2, Offset: 0},
			{EntryName: "W", TypeName: "UINT", BaseTypeID: ads.DtUInt16, Size: 2, Offset: 2},
		},
	}
	mixed := &DataTypeEntry{
		EntryName: "ST_MIX", BaseTypeID: ads.DtBigType, Size: 20,
		Flags: DataTypeFlagDataType,
		SubItems: []*DataTypeEntry{
			{EntryName: "N", TypeName: "DINT", BaseTypeID: ads.DtInt32, Size: 4, Offset: 0},
			{EntryName: "F", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 4},
			{EntryName: "S", TypeName: "STRING", BaseTypeID: ads.DtString, Size: 4, Offset: 8},
			{EntryName: "Flag", TypeName: "BOOL", BaseTypeID: ads.DtBit, Size: 1, Offset: 12},
			{EntryName: "Sub", TypeName: "ST_SUB", BaseTypeID: ads.DtBigType, Size: 4, Offset: 14},
		},
	}
	reg := NewTypeRegistry([]*DataTypeEntry{mixed, sub})

	// The raw instance: DINT 7, REAL 1.5, "abc\0", flag 1, sub {3, 5}.
	raw := make([]byte, 20)
	binary.LittleEndian.PutUint32(raw[0:], 7)
	copy(raw[4:], realBytes(1.5))
	copy(raw[8:], "abc\x00")
	raw[12] = 1
	binary.LittleEndian.PutUint16(raw[14:], 3)
	binary.LittleEndian.PutUint16(raw[16:], 5)

	got, err := Decode(reg, mixed, raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := map[string]any{
		"N":    int32(7),
		"F":    float32(1.5),
		"S":    "abc",
		"Flag": true,
		"Sub":  map[string]any{"V": uint16(3), "W": uint16(5)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decode =\n%#v\nwant\n%#v", got, want)
	}

	// Encode from the dynamic map and from a Go struct, both matching the
	// raw instance.
	encMap, err := Encode(reg, mixed, got)
	if err != nil {
		t.Fatalf("encode map: %v", err)
	}
	if !reflect.DeepEqual(encMap, raw) {
		t.Errorf("encode map = %x, want %x", encMap, raw)
	}

	type subGo struct {
		V uint16
		W uint16
	}
	type mixGo struct {
		N    int32
		F    float32
		S    string
		Flag bool
		Sub  subGo
	}
	encStruct, err := Encode(reg, mixed, mixGo{N: 7, F: 1.5, S: "abc", Flag: true, Sub: subGo{V: 3, W: 5}})
	if err != nil {
		t.Fatalf("encode struct: %v", err)
	}
	if !reflect.DeepEqual(encStruct, raw) {
		t.Errorf("encode struct = %x, want %x", encStruct, raw)
	}

	// The struct tag renames a field.
	type tagged struct {
		N    int32 `ads:"n"`
		F    float32
		S    string
		Flag bool
		Sub  subGo
	}
	encTagged, err := Encode(reg, mixed, tagged{N: 7, F: 1.5, S: "abc", Flag: true, Sub: subGo{V: 3, W: 5}})
	if err != nil {
		t.Fatalf("encode tagged struct: %v", err)
	}
	if !reflect.DeepEqual(encTagged, raw) {
		t.Errorf("encode tagged = %x, want %x", encTagged, raw)
	}
}

func TestDecodeEncodeStructWireRoundTrip(t *testing.T) {
	// The entries survive the 0xF00E wire codec, so a registry built from
	// an uploaded stream decodes identically.
	entries := []*DataTypeEntry{stPointEntry()}
	parsed := ParseDataTypeEntries(BuildDataTypeEntries(entries))
	if len(parsed) != 1 {
		t.Fatalf("wire round trip parsed %d entries, want 1", len(parsed))
	}
	reg := NewTypeRegistry(parsed)

	raw := append(realBytes(2.5), realBytes(-3.0)...)
	got, err := Decode(reg, parsed[0], raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := map[string]any{"X": float32(2.5), "Y": float32(-3.0)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decode = %#v, want %#v", got, want)
	}
	back, err := Encode(reg, parsed[0], got)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !reflect.DeepEqual(back, raw) {
		t.Errorf("encode = %x, want %x", back, raw)
	}
}

func TestDecodeStructBitValues(t *testing.T) {
	// A BitValues struct: four BOOL members packed into byte 0 (bit offsets
	// 0..3) and a 3-bit field at bit offset 4.
	flags := &DataTypeEntry{
		EntryName: "ST_FLAGS", BaseTypeID: ads.DtBigType, Size: 2,
		Flags: DataTypeFlagDataType | DataTypeFlagBitValues,
		SubItems: []*DataTypeEntry{
			{EntryName: "A", TypeName: "BOOL", BaseTypeID: ads.DtBit, Size: 1, Offset: 0, Flags: DataTypeFlagBitValues},
			{EntryName: "B", TypeName: "BOOL", BaseTypeID: ads.DtBit, Size: 1, Offset: 1, Flags: DataTypeFlagBitValues},
			{EntryName: "C", TypeName: "BOOL", BaseTypeID: ads.DtBit, Size: 1, Offset: 2, Flags: DataTypeFlagBitValues},
			{EntryName: "D", TypeName: "BOOL", BaseTypeID: ads.DtBit, Size: 1, Offset: 3, Flags: DataTypeFlagBitValues},
			{EntryName: "Nibble", TypeName: "BYTE", BaseTypeID: ads.DtUInt8, Size: 3, Offset: 4, Flags: DataTypeFlagBitValues},
		},
	}
	reg := NewTypeRegistry([]*DataTypeEntry{flags})

	// Bits: A=1 B=0 C=1 D=1 (0b1101 = 0x0D) and Nibble=5 in bits 4..6.
	raw := []byte{0x0D | (5 << 4), 0}
	got, err := Decode(reg, flags, raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := map[string]any{"A": true, "B": false, "C": true, "D": true, "Nibble": uint8(5)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decode = %#v, want %#v", got, want)
	}

	back, err := Encode(reg, flags, want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !reflect.DeepEqual(back, raw) {
		t.Errorf("encode = %x, want %x", back, raw)
	}

	// Encoding a single BOOL flips only its bit: A=false, B/C/D=true gives
	// bits 0..3 = 0b1110 and Nibble=5 stays in bits 4..6.
	back, err = Encode(reg, flags, map[string]any{"A": false, "B": true, "C": true, "D": true, "Nibble": uint8(5)})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if back[0] != 0x0E|(5<<4) {
		t.Errorf("encode = %08b, want %08b", back[0], 0x0E|(5<<4))
	}
}

func TestDecodeEncodeArray(t *testing.T) {
	// ARRAY[0..2] OF INT — the element type stays primitive (the TypeName
	// "INT" resolves nowhere), so the entries' own BaseTypeID drives it.
	ints := &DataTypeEntry{
		EntryName: "ARRAY[0..2] OF INT", TypeName: "INT",
		BaseTypeID: ads.DtInt16, Size: 6, Flags: DataTypeFlagDataType,
		ArrayDim:   1,
		ArrayInfos: []ArrayInfo{{LowerBound: 0, Elements: 3}},
	}
	reg := NewTypeRegistry([]*DataTypeEntry{ints})

	raw := make([]byte, 6)
	binary.LittleEndian.PutUint16(raw[0:], 1)
	negTwo := int16(-2)
	binary.LittleEndian.PutUint16(raw[2:], uint16(negTwo))
	binary.LittleEndian.PutUint16(raw[4:], 3)
	got, err := Decode(reg, ints, raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []any{int16(1), int16(-2), int16(3)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decode = %#v, want %#v", got, want)
	}
	back, err := Encode(reg, ints, want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !reflect.DeepEqual(back, raw) {
		t.Errorf("encode = %x, want %x", back, raw)
	}
}

func TestDecodeEncodeArrayOfStruct(t *testing.T) {
	// ARRAY[0..1] OF ST_POINT: the array entry references ST_POINT by
	// TypeName; the element decodes through the registry.
	arr := &DataTypeEntry{
		EntryName: "ARRAY[0..1] OF ST_POINT", TypeName: "ST_POINT",
		BaseTypeID: ads.DtBigType, Size: 16, Flags: DataTypeFlagDataType,
		ArrayDim:   1,
		ArrayInfos: []ArrayInfo{{LowerBound: 0, Elements: 2}},
	}
	reg := NewTypeRegistry([]*DataTypeEntry{arr, stPointEntry()})

	raw := concatBytes(realBytes(1.0), realBytes(2.0), realBytes(3.5), realBytes(-4.5))
	got, err := Decode(reg, arr, raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []any{
		map[string]any{"X": float32(1.0), "Y": float32(2.0)},
		map[string]any{"X": float32(3.5), "Y": float32(-4.5)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decode =\n%#v\nwant\n%#v", got, want)
	}
	back, err := Encode(reg, arr, want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !reflect.DeepEqual(back, raw) {
		t.Errorf("encode = %x, want %x", back, raw)
	}
}

func TestDecodeArrayTwoDimensions(t *testing.T) {
	// ARRAY[0..1, 0..2] OF DINT: 2 rows of 3, the last dimension fastest.
	mat := &DataTypeEntry{
		EntryName: "ARRAY[0..1,0..2] OF DINT", TypeName: "DINT",
		BaseTypeID: ads.DtInt32, Size: 24, Flags: DataTypeFlagDataType,
		ArrayDim: 2,
		ArrayInfos: []ArrayInfo{
			{LowerBound: 0, Elements: 2},
			{LowerBound: 0, Elements: 3},
		},
	}
	reg := NewTypeRegistry([]*DataTypeEntry{mat})

	raw := make([]byte, 24)
	val := int32(0)
	for i := 0; i < 6; i++ {
		val++
		binary.LittleEndian.PutUint32(raw[i*4:], uint32(val))
	}
	got, err := Decode(reg, mat, raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []any{
		[]any{int32(1), int32(2), int32(3)},
		[]any{int32(4), int32(5), int32(6)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decode =\n%#v\nwant\n%#v", got, want)
	}
	back, err := Encode(reg, mat, want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !reflect.DeepEqual(back, raw) {
		t.Errorf("encode = %x, want %x", back, raw)
	}
}

func TestDecodeEncodeEnum(t *testing.T) {
	// E_LEVEL : INT (Off=0, On=1, Boost=2) — decodes to the base integer,
	// encodes from the integer or an enumerator name.
	enum := &DataTypeEntry{
		EntryName: "E_LEVEL", TypeName: "INT", BaseTypeID: ads.DtInt16,
		Size: 2, Flags: DataTypeFlagDataType | DataTypeFlagEnumInfos,
		Enums: []EnumInfo{
			{Name: "Off", Value: []byte{0, 0}},
			{Name: "On", Value: []byte{1, 0}},
			{Name: "Boost", Value: []byte{2, 0}},
		},
	}
	reg := NewTypeRegistry([]*DataTypeEntry{enum})

	got, err := Decode(reg, enum, []byte{2, 0})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got != int16(2) {
		t.Errorf("decode = %#v, want int16(2)", got)
	}

	for _, tc := range []struct {
		value any
		want  []byte
	}{
		{int16(1), []byte{1, 0}},
		{uint8(2), []byte{2, 0}},
		{"On", []byte{1, 0}},
		{"boost", []byte{2, 0}}, // names are case-insensitive
	} {
		back, err := Encode(reg, enum, tc.value)
		if err != nil {
			t.Fatalf("encode %#v: %v", tc.value, err)
		}
		if !reflect.DeepEqual(back, tc.want) {
			t.Errorf("encode %#v = %x, want %x", tc.value, back, tc.want)
		}
	}

	// An unknown enumerator name is an error.
	if _, err := Encode(reg, enum, "Nope"); err == nil {
		t.Error("encode of unknown enumerator name succeeded")
	}
	// An out-of-range integer is an error.
	if _, err := Encode(reg, enum, int32(300000)); err == nil {
		t.Error("encode of out-of-range value succeeded")
	}
}

func TestDecodePrimitiveFallback(t *testing.T) {
	// An entry without structure decodes through its BaseTypeID, exactly
	// like DecodeValue.
	for _, tc := range []struct {
		entry *DataTypeEntry
		raw   []byte
		want  any
	}{
		{&DataTypeEntry{EntryName: "INT", BaseTypeID: ads.DtInt16, Size: 2}, []byte{0xFF, 0x7F}, int16(32767)},
		{&DataTypeEntry{EntryName: "REAL", BaseTypeID: ads.DtReal32, Size: 4}, realBytes(0.5), float32(0.5)},
		{&DataTypeEntry{EntryName: "STRING", BaseTypeID: ads.DtString, Size: 4}, []byte("ab\x00\x00"), "ab"},
		{&DataTypeEntry{EntryName: "BOOL", BaseTypeID: ads.DtBit, Size: 1}, []byte{2}, true},
	} {
		got, err := Decode(nil, tc.entry, tc.raw)
		if err != nil {
			t.Fatalf("decode %s: %v", tc.entry.EntryName, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("decode %s = %#v, want %#v", tc.entry.EntryName, got, tc.want)
		}
	}
}

func TestDecodeErrors(t *testing.T) {
	t.Run("nil entry", func(t *testing.T) {
		if _, err := Decode(nil, nil, nil); err == nil {
			t.Error("nil entry decoded")
		}
	})
	t.Run("short buffer", func(t *testing.T) {
		_, err := Decode(nil, stPointEntry(), []byte{1, 2, 3})
		if err == nil {
			t.Fatal("short buffer decoded")
		}
	})
	t.Run("member overflows parent", func(t *testing.T) {
		bad := &DataTypeEntry{
			EntryName: "ST_BAD", BaseTypeID: ads.DtBigType, Size: 4,
			SubItems: []*DataTypeEntry{
				{EntryName: "V", BaseTypeID: ads.DtInt32, Size: 4, Offset: 2},
			},
		}
		if _, err := Decode(nil, bad, make([]byte, 4)); err == nil {
			t.Error("overflowing member decoded")
		}
	})
	t.Run("array size does not divide", func(t *testing.T) {
		arr := &DataTypeEntry{
			EntryName: "BAD_ARR", BaseTypeID: ads.DtInt16, Size: 7,
			ArrayDim:   1,
			ArrayInfos: []ArrayInfo{{Elements: 3}},
		}
		if _, err := Decode(nil, arr, make([]byte, 7)); err == nil {
			t.Error("non-dividing array decoded")
		}
	})
	t.Run("reference cycle is bounded", func(t *testing.T) {
		// X references Y and Y references X: the chain must end in an
		// error, not a stack overflow.
		x := &DataTypeEntry{EntryName: "X", TypeName: "Y", BaseTypeID: ads.DtBigType, Size: 2}
		y := &DataTypeEntry{EntryName: "Y", TypeName: "X", BaseTypeID: ads.DtBigType, Size: 2}
		reg := NewTypeRegistry([]*DataTypeEntry{x, y})
		if _, err := Decode(reg, x, make([]byte, 2)); err == nil {
			t.Error("reference cycle decoded")
		}
	})
	t.Run("nil value", func(t *testing.T) {
		if _, err := Encode(nil, stPointEntry(), nil); err == nil {
			t.Error("nil value encoded")
		}
	})
	t.Run("missing member", func(t *testing.T) {
		_, err := Encode(nil, stPointEntry(), map[string]any{"X": float32(1)})
		if err == nil {
			t.Error("struct with a missing member encoded")
		}
	})
	t.Run("wrong value kind", func(t *testing.T) {
		if _, err := Encode(nil, stPointEntry(), 42); err == nil {
			t.Error("struct encoded from an integer")
		}
	})
}

func TestConvertTo(t *testing.T) {
	type subGo struct {
		V uint16
		W uint16
	}
	type pointGo struct {
		X float32
		Y float32 `ads:"y"`
	}
	type mixedGo struct {
		N    int64 // widening from the decoded int32
		F    float64
		S    string
		Flag bool
		Sub  subGo
	}

	decoded := map[string]any{
		"X":     float32(1.5),
		"y":     float32(-2.5), // case-insensitive match against the tag
		"N":     int32(7),
		"F":     float32(0.25),
		"S":     "hi",
		"Flag":  true,
		"Sub":   map[string]any{"V": uint16(3), "W": uint16(5)},
		"Extra": "dropped", // no matching field
	}

	got, err := ConvertTo(decoded, reflect.TypeOf(pointGo{}))
	if err != nil {
		t.Fatalf("convert point: %v", err)
	}
	if !reflect.DeepEqual(got, pointGo{X: 1.5, Y: -2.5}) {
		t.Errorf("convert point = %#v", got)
	}

	got, err = ConvertTo(decoded, reflect.TypeOf(mixedGo{}))
	if err != nil {
		t.Fatalf("convert mixed: %v", err)
	}
	want := mixedGo{N: 7, F: 0.25, S: "hi", Flag: true, Sub: subGo{V: 3, W: 5}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("convert mixed = %#v, want %#v", got, want)
	}

	// Slice of structs.
	list := []any{decoded, decoded}
	got, err = ConvertTo(list, reflect.TypeOf([]pointGo{}))
	if err != nil {
		t.Fatalf("convert slice: %v", err)
	}
	if !reflect.DeepEqual(got, []pointGo{{X: 1.5, Y: -2.5}, {X: 1.5, Y: -2.5}}) {
		t.Errorf("convert slice = %#v", got)
	}

	// Primitive conversions: widening, narrowing, int->float, string, bool.
	convCases := []struct {
		v      any
		target any
		want   any
	}{
		{int32(7), int64(0), int64(7)},
		{int64(300), int16(0), int16(300)},
		{uint32(9), int32(0), int32(9)},
		{int32(4), float64(0), float64(4)},
		{float32(1.5), float64(0), float64(1.5)},
		{"str", "", "str"},
		{true, false, true},
		{int16(5), uint16(0), uint16(5)},
	}
	for _, tc := range convCases {
		got, err := ConvertTo(tc.v, reflect.TypeOf(tc.target))
		if err != nil {
			t.Errorf("convert %v -> %T: %v", tc.v, tc.target, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("convert %v -> %T = %#v, want %#v", tc.v, tc.target, got, tc.want)
		}
	}

	// Overflow and mismatch errors.
	if _, err := ConvertTo(int64(1<<20), reflect.TypeOf(int16(0))); err == nil {
		t.Error("int64(1<<20) converted to int16")
	}
	if _, err := ConvertTo(int32(-1), reflect.TypeOf(uint16(0))); err == nil {
		t.Error("negative int32 converted to uint16")
	}
	if _, err := ConvertTo("str", reflect.TypeOf(int32(0))); err == nil {
		t.Error("string converted to int32")
	}
	if _, err := ConvertTo(decoded, reflect.TypeOf(int32(0))); err == nil {
		t.Error("map converted to int32")
	}
}

func TestEncodePrimitiveValue(t *testing.T) {
	cases := []struct {
		dt    ads.DataType
		value any
		size  int
		want  []byte
	}{
		{ads.DtInt16, int16(-2), 2, []byte{0xFE, 0xFF}},
		{ads.DtUInt32, uint32(7), 4, []byte{7, 0, 0, 0}},
		{ads.DtReal32, 1.5, 4, realBytes(1.5)},
		{ads.DtReal64, 2.5, 8, func() []byte {
			b := make([]byte, 8)
			binary.LittleEndian.PutUint64(b, math.Float64bits(2.5))
			return b
		}()},
		{ads.DtString, "ab", 4, []byte("ab\x00\x00")},
		{ads.DtBit, true, 1, []byte{1}},
	}
	for _, tc := range cases {
		got, err := EncodePrimitiveValue(tc.dt, tc.value, tc.size)
		if err != nil {
			t.Errorf("encode %d: %v", tc.dt, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("encode %d = %x, want %x", tc.dt, got, tc.want)
		}
	}

	// Range checks and unsupported types.
	if _, err := EncodePrimitiveValue(ads.DtInt16, int32(1<<20), 2); err == nil {
		t.Error("out-of-range int16 encoded")
	}
	if _, err := EncodePrimitiveValue(ads.DtUInt8, int32(-1), 1); err == nil {
		t.Error("negative uint8 encoded")
	}
	if _, err := EncodePrimitiveValue(ads.DtBigType, "x", 4); err == nil {
		t.Error("bigtype encoded as primitive")
	}
	if _, err := EncodePrimitiveValue(ads.DtInt16, int16(1), 0); err == nil {
		t.Error("zero-size buffer encoded")
	}
}
