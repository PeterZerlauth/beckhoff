package symbol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// This file implements the typed-value codec over the data-type codec in
// datatypes.go: Decode turns raw symbol bytes into dynamic Go values
// (structs as map[string]any, arrays as nested []any, enums as their base
// integer, primitives as in DecodeValue), Encode turns Go values back into
// raw bytes, and ConvertTo reshapes a decoded value into a caller-provided
// Go type (the ReadValueAs[T] path) by field name.
//
// The type model follows the official stack: an entry's TypeName field
// references its inner type by name (an array's element type, an enum's
// base type, a struct member's declared type), and BaseTypeID carries the
// primitive fallback. Member layout is (Offset, Size) — in bytes, or in
// bits for members carrying the BitValues flag, matching the official
// Member.Offset rule.

// maxTypeRefDepth bounds the TypeName reference-following chain; a deeper
// chain (a cycle, or an absurdly deep alias) is an error rather than a
// stack overflow.
const maxTypeRefDepth = 64

// Decode marshals raw symbol bytes into a dynamic Go value according to the
// data type entry e: structs become map[string]any keyed by member name,
// arrays become nested []any (one slice per dimension, the last dimension
// fastest), enums decode to their base-type integer, and primitives decode
// exactly like DecodeValue. registry resolves the TypeName references
// (array elements, enum bases, member types that name a top-level type);
// it may be nil, in which case only BaseTypeID primitives resolve.
//
// buf must hold at least e.Size bytes; a short buffer is an error.
func Decode(registry *TypeRegistry, e *DataTypeEntry, buf []byte) (any, error) {
	if e == nil {
		return nil, errors.New("ads decode: nil data type entry")
	}
	if int(e.Size) > len(buf) {
		return nil, fmt.Errorf("ads decode: type %q needs %d bytes, buffer holds %d",
			e.EntryName, e.Size, len(buf))
	}
	return decodeValue(registry, e, buf[:e.Size], 0)
}

// Encode marshals value into raw bytes of e.Size width according to the
// data type entry e — the inverse of Decode. Structs accept a
// map[string]any or a Go struct (fields matched by name, case-insensitive);
// arrays accept slices, arrays and nested forms; enums accept their base
// integer or an enumerator name; primitives accept the Go values Decode
// produces (plus string for STRING/WSTRING and integer kinds for the
// numeric types, with range checking).
func Encode(registry *TypeRegistry, e *DataTypeEntry, value any) ([]byte, error) {
	if e == nil {
		return nil, errors.New("ads encode: nil data type entry")
	}
	if e.Size == 0 {
		return nil, errors.New("ads encode: type " + e.EntryName + " has size 0")
	}
	buf := make([]byte, e.Size)
	if err := encodeValue(registry, e, reflect.ValueOf(value), buf, 0); err != nil {
		return nil, err
	}
	return buf, nil
}

/* ===================== DECODE ===================== */

// decodeValue decodes span (already limited to the value's own size) for
// the type described by e, following TypeName references up to depth
// levels deep.
func decodeValue(registry *TypeRegistry, e *DataTypeEntry, span []byte, depth int) (any, error) {
	if depth > maxTypeRefDepth {
		return nil, fmt.Errorf("ads decode: type %q: reference chain deeper than %d", e.EntryName, maxTypeRefDepth)
	}
	switch {
	case e.ArrayDim > 0:
		return decodeArray(registry, e, span, depth)
	case len(e.SubItems) > 0:
		return decodeStruct(registry, e, span, depth)
	case e.Flags&DataTypeFlagEnumInfos != 0 && len(e.Enums) > 0:
		return decodeEnum(e, span)
	}
	// No structure of its own: the TypeName may still name a top-level
	// type (an alias or a member declared with a named type), otherwise
	// fall back to the primitive BaseTypeID.
	if registry != nil && e.TypeName != "" {
		if ref, ok := registry.Lookup(e.TypeName); ok && ref != e {
			return decodeValue(registry, ref, span, depth+1)
		}
	}
	return DecodeValue(e.BaseTypeID, span), nil
}

// decodeStruct decodes a struct instance: every member occupies
// (member.Offset, member.Size) within the instance — bytes normally, bits
// for BitValues members. Members whose own structure is empty but whose
// TypeName names a top-level type decode through that entry.
func decodeStruct(registry *TypeRegistry, e *DataTypeEntry, span []byte, depth int) (any, error) {
	out := make(map[string]any, len(e.SubItems))
	for _, m := range e.SubItems {
		if m == nil {
			continue
		}
		val, err := decodeMember(registry, m, span, depth)
		if err != nil {
			return nil, err
		}
		out[m.EntryName] = val
	}
	return out, nil
}

// decodeMember decodes one struct member within the parent instance span.
func decodeMember(registry *TypeRegistry, m *DataTypeEntry, parent []byte, depth int) (any, error) {
	if m.Flags&DataTypeFlagBitValues != 0 {
		// BitValues member: Offset and Size are in bits.
		bitOff, bitSize := int(m.Offset), int(m.Size)
		bits, err := extractBits(parent, bitOff, bitSize)
		if err != nil {
			return nil, fmt.Errorf("ads decode: member %q: %w", m.EntryName, err)
		}
		if m.BaseTypeID == ads.DtBit {
			return bits&1 != 0, nil
		}
		val, err := bitsToUint(m.BaseTypeID, bits)
		if err != nil {
			return nil, fmt.Errorf("ads decode: member %q: %w", m.EntryName, err)
		}
		return val, nil
	}

	off, size := int(m.Offset), int(m.Size)
	if off+size > len(parent) {
		return nil, fmt.Errorf("ads decode: member %q: offset %d + size %d exceed %d bytes",
			m.EntryName, off, size, len(parent))
	}
	memberSpan := parent[off : off+size]

	switch {
	case m.ArrayDim > 0:
		return decodeArray(registry, m, memberSpan, depth)
	case len(m.SubItems) > 0:
		return decodeStruct(registry, m, memberSpan, depth)
	case m.Flags&DataTypeFlagEnumInfos != 0 && len(m.Enums) > 0:
		return decodeEnum(m, memberSpan)
	}
	if registry != nil && m.TypeName != "" {
		if ref, ok := registry.Lookup(m.TypeName); ok && ref != m {
			return decodeValue(registry, ref, memberSpan, depth+1)
		}
	}
	return DecodeValue(m.BaseTypeID, memberSpan), nil
}

// decodeArray decodes a multi-dimensional array instance. Dimensions run
// outermost-first (ArrayInfos[0] is the first declared dimension, the last
// one varies fastest); the element size is the entry size divided by the
// element count. The element structure resolves through the entry's
// TypeName reference, falling back to the primitive BaseTypeID.
func decodeArray(registry *TypeRegistry, e *DataTypeEntry, span []byte, depth int) (any, error) {
	if int(e.ArrayDim) != len(e.ArrayInfos) {
		return nil, fmt.Errorf("ads decode: array %q declares %d dimensions, carries %d infos",
			e.EntryName, e.ArrayDim, len(e.ArrayInfos))
	}
	total := int64(1)
	for _, ai := range e.ArrayInfos {
		if ai.Elements <= 0 {
			return nil, fmt.Errorf("ads decode: array %q: dimension with %d elements", e.EntryName, ai.Elements)
		}
		total *= int64(ai.Elements)
	}
	if e.Size == 0 || e.Size%uint32(total) != 0 {
		return nil, fmt.Errorf("ads decode: array %q: size %d does not divide by %d elements",
			e.EntryName, e.Size, total)
	}
	elemSize := int(e.Size) / int(total)

	// The element type: a named reference when it resolves, otherwise the
	// primitive base of the array entry itself.
	elem := e
	if registry != nil && e.TypeName != "" {
		if ref, ok := registry.Lookup(e.TypeName); ok && ref != e {
			elem = ref
		}
	}

	return decodeArrayDim(registry, e, elem, span, 0, elemSize, total, depth)
}

// decodeArrayDim decodes the dimensions from dim onward; span holds
// exactly elemsLeft*elemSize bytes. depth carries the reference-following
// depth so an element's own reference chain stays bounded.
func decodeArrayDim(registry *TypeRegistry, e, elem *DataTypeEntry, span []byte, dim, elemSize int, elemsLeft int64, depth int) (any, error) {
	n := int(e.ArrayInfos[dim].Elements)
	out := make([]any, n)

	if dim == int(e.ArrayDim)-1 {
		for i := 0; i < n; i++ {
			off := i * elemSize
			if off+elemSize > len(span) {
				return nil, fmt.Errorf("ads decode: array %q: element %d exceeds the buffer", e.EntryName, i)
			}
			elemBuf := span[off : off+elemSize]
			var val any
			var err error
			if elem == e {
				// Unresolved element type: the array's own BaseTypeID
				// (an array of primitives). Decoding through e again
				// would recurse into the array branch forever.
				val = DecodeValue(e.BaseTypeID, elemBuf)
			} else {
				val, err = decodeValue(registry, elem, elemBuf, depth)
				if err != nil {
					return nil, err
				}
			}
			out[i] = val
		}
		return out, nil
	}

	// One element at this dimension spans all inner dimensions.
	inner := elemsLeft / int64(n)
	unit := int(inner) * elemSize
	for i := 0; i < n; i++ {
		off := i * unit
		if off+unit > len(span) {
			return nil, fmt.Errorf("ads decode: array %q: element %d exceeds the buffer", e.EntryName, i)
		}
		val, err := decodeArrayDim(registry, e, elem, span[off:off+unit], dim+1, elemSize, inner, depth)
		if err != nil {
			return nil, err
		}
		out[i] = val
	}
	return out, nil
}

// decodeEnum decodes an enum instance to its base-type integer (the
// official wire form; enumerator names stay available in the registry).
func decodeEnum(e *DataTypeEntry, span []byte) (any, error) {
	size := typeSizeOfBase(e.BaseTypeID)
	if size <= 0 || size > len(span) {
		return nil, fmt.Errorf("ads decode: enum %q: base type %d needs %d bytes",
			e.EntryName, e.BaseTypeID, size)
	}
	return decodeBaseInt(e.BaseTypeID, span[:size])
}

/* ===================== ENCODE ===================== */

// encodeValue encodes value into buf (already sized to the value's own
// width) following TypeName references up to depth levels deep.
func encodeValue(registry *TypeRegistry, e *DataTypeEntry, value reflect.Value, buf []byte, depth int) error {
	if depth > maxTypeRefDepth {
		return fmt.Errorf("ads encode: type %q: reference chain deeper than %d", e.EntryName, maxTypeRefDepth)
	}
	if !value.IsValid() {
		return fmt.Errorf("ads encode: type %q: nil value", e.EntryName)
	}
	switch {
	case e.ArrayDim > 0:
		return encodeArray(registry, e, value, buf, depth)
	case len(e.SubItems) > 0:
		return encodeStruct(registry, e, value, buf, depth)
	case e.Flags&DataTypeFlagEnumInfos != 0 && len(e.Enums) > 0:
		return encodeEnum(e, value, buf)
	}
	if registry != nil && e.TypeName != "" {
		if ref, ok := registry.Lookup(e.TypeName); ok && ref != e {
			return encodeValue(registry, ref, value, buf, depth+1)
		}
	}
	return encodePrimitive(e.BaseTypeID, value, buf)
}

// encodeStruct encodes a struct instance from a map[string]any or a Go
// struct: every member is matched by name (case-insensitive) and encoded
// into its (Offset, Size) slot — bytes normally, bits for BitValues members.
func encodeStruct(registry *TypeRegistry, e *DataTypeEntry, value reflect.Value, buf []byte, depth int) error {
	value = indirect(value)
	if value.Kind() == reflect.Map {
		return encodeStructFromMap(registry, e, value, buf, depth)
	}
	if value.Kind() != reflect.Struct {
		return fmt.Errorf("ads encode: struct %q wants a map or struct, got %s", e.EntryName, value.Kind())
	}
	out := make(map[string]any, value.NumField())
	for i := 0; i < value.NumField(); i++ {
		sf := value.Type().Field(i)
		if sf.PkgPath != "" { // unexported
			continue
		}
		name := sf.Name
		if tag, ok := sf.Tag.Lookup("ads"); ok && tag != "-" && tag != "" {
			name = strings.Split(tag, ",")[0]
		}
		out[name] = value.Field(i).Interface()
	}
	return encodeStructMap(registry, e, out, buf, depth)
}

// encodeStructFromMap encodes a struct instance from a map keyed by member
// name (the dynamic Decode form).
func encodeStructFromMap(registry *TypeRegistry, e *DataTypeEntry, value reflect.Value, buf []byte, depth int) error {
	out := make(map[string]any, value.Len())
	iter := value.MapRange()
	for iter.Next() {
		k := iter.Key()
		if k.Kind() != reflect.String {
			return fmt.Errorf("ads encode: struct %q: map key of kind %s is not a string", e.EntryName, k.Kind())
		}
		out[k.String()] = iter.Value().Interface()
	}
	return encodeStructMap(registry, e, out, buf, depth)
}

// encodeStructMap lays a member-name map over the struct entry's member
// slots.
func encodeStructMap(registry *TypeRegistry, e *DataTypeEntry, members map[string]any, buf []byte, depth int) error {
	for _, m := range e.SubItems {
		if m == nil {
			continue
		}
		val, ok := lookupMember(members, m.EntryName)
		if !ok {
			return fmt.Errorf("ads encode: struct %q: no value for member %q", e.EntryName, m.EntryName)
		}
		rv := reflect.ValueOf(val)

		if m.Flags&DataTypeFlagBitValues != 0 {
			bits, err := bitFieldValue(m.BaseTypeID, rv)
			if err != nil {
				return fmt.Errorf("ads encode: member %q: %w", m.EntryName, err)
			}
			if err := setBits(buf, int(m.Offset), int(m.Size), bits); err != nil {
				return fmt.Errorf("ads encode: member %q: %w", m.EntryName, err)
			}
			continue
		}

		off, size := int(m.Offset), int(m.Size)
		if off+size > len(buf) {
			return fmt.Errorf("ads encode: struct %q: member %q at offset %d + size %d exceed %d bytes",
				e.EntryName, m.EntryName, off, size, len(buf))
		}
		memberBuf := buf[off : off+size]
		if err := encodeValue(registry, m, rv, memberBuf, depth); err != nil {
			return fmt.Errorf("ads encode: member %q: %w", m.EntryName, err)
		}
	}
	return nil
}

// encodeArray encodes a multi-dimensional array instance: slices, arrays
// and nested forms, outermost dimension first.
func encodeArray(registry *TypeRegistry, e *DataTypeEntry, value reflect.Value, buf []byte, depth int) error {
	total := int64(1)
	for _, ai := range e.ArrayInfos {
		if ai.Elements <= 0 {
			return fmt.Errorf("ads encode: array %q: dimension with %d elements", e.EntryName, ai.Elements)
		}
		total *= int64(ai.Elements)
	}
	if e.Size == 0 || e.Size%uint32(total) != 0 {
		return fmt.Errorf("ads encode: array %q: size %d does not divide by %d elements",
			e.EntryName, e.Size, total)
	}
	elemSize := int(e.Size) / int(total)

	elem := e
	if registry != nil && e.TypeName != "" {
		if ref, ok := registry.Lookup(e.TypeName); ok && ref != e {
			elem = ref
		}
	}
	return encodeArrayDim(registry, e, elem, value, buf, 0, elemSize, total, depth)
}

// encodeArrayDim encodes the dimensions from dim onward into buf (which
// holds elemsLeft*elemSize bytes at this level). depth carries the
// reference-following depth so an element's own reference chain stays
// bounded.
func encodeArrayDim(registry *TypeRegistry, e, elem *DataTypeEntry, value reflect.Value, buf []byte, dim, elemSize int, elemsLeft int64, depth int) error {
	n := int(e.ArrayInfos[dim].Elements)

	value = indirect(value)
	if value.Kind() != reflect.Slice && value.Kind() != reflect.Array {
		return fmt.Errorf("ads encode: array %q: dimension %d wants a slice or array, got %s", e.EntryName, dim, value.Kind())
	}
	if value.Len() < n {
		return fmt.Errorf("ads encode: array %q: dimension %d wants %d elements, got %d", e.EntryName, dim, n, value.Len())
	}

	if dim == int(e.ArrayDim)-1 {
		for i := 0; i < n; i++ {
			off := i * elemSize
			if off+elemSize > len(buf) {
				return fmt.Errorf("ads encode: array %q: element %d exceeds the buffer", e.EntryName, i)
			}
			var err error
			if elem == e {
				// Unresolved element type: the array's own BaseTypeID
				// (an array of primitives).
				err = encodePrimitive(e.BaseTypeID, value.Index(i), buf[off:off+elemSize])
			} else {
				err = encodeValue(registry, elem, value.Index(i), buf[off:off+elemSize], depth)
			}
			if err != nil {
				return fmt.Errorf("ads encode: element %d: %w", i, err)
			}
		}
		return nil
	}

	inner := elemsLeft / int64(n)
	unit := int(inner) * elemSize
	for i := 0; i < n; i++ {
		off := i * unit
		if off+unit > len(buf) {
			return fmt.Errorf("ads encode: array %q: element %d exceeds the buffer", e.EntryName, i)
		}
		if err := encodeArrayDim(registry, e, elem, value.Index(i), buf[off:off+unit], dim+1, elemSize, inner, depth); err != nil {
			return fmt.Errorf("ads encode: element %d: %w", i, err)
		}
	}
	return nil
}

// encodeEnum encodes an enum instance from its base integer or an
// enumerator name (the names come from the entry's enum infos).
func encodeEnum(e *DataTypeEntry, value reflect.Value, buf []byte) error {
	size := typeSizeOfBase(e.BaseTypeID)
	if size <= 0 || size > len(buf) {
		return fmt.Errorf("ads encode: enum %q: base type %d needs %d bytes", e.EntryName, e.BaseTypeID, size)
	}
	value = indirect(value)

	// An enumerator name selects its value bytes directly.
	if value.Kind() == reflect.String {
		name := value.String()
		for i := range e.Enums {
			if strings.EqualFold(e.Enums[i].Name, name) {
				copy(buf, e.Enums[i].Value)
				return nil
			}
		}
		return fmt.Errorf("ads encode: enum %q: no enumerator named %q", e.EntryName, name)
	}

	bits, err := valueToRangeChecked(e.BaseTypeID, value)
	if err != nil {
		return fmt.Errorf("ads encode: enum %q: %w", e.EntryName, err)
	}
	writeBaseInt(e.BaseTypeID, buf, bits)
	return nil
}

// encodePrimitive encodes a primitive value into buf per the ADS data type
// id, with range checking for the integer widths.
func encodePrimitive(dt ads.DataType, value reflect.Value, buf []byte) error {
	value = indirect(value)

	switch dt {
	case ads.DtString, ads.DtWString:
		s, err := stringValue(value)
		if err != nil {
			return fmt.Errorf("ads encode: string: %w", err)
		}
		encoded, err := EncodeString(dt, s, uint32(len(buf)))
		if err != nil {
			return err
		}
		copy(buf, encoded)
		return nil
	case ads.DtBit:
		b, err := boolValue(value)
		if err != nil {
			return fmt.Errorf("ads encode: bit: %w", err)
		}
		if b {
			buf[0] = 1
		}
		return nil
	case ads.DtReal32:
		f, err := floatValue(value)
		if err != nil {
			return fmt.Errorf("ads encode: real32: %w", err)
		}
		binary.LittleEndian.PutUint32(buf, math.Float32bits(float32(f)))
		return nil
	case ads.DtReal64:
		f, err := floatValue(value)
		if err != nil {
			return fmt.Errorf("ads encode: real64: %w", err)
		}
		binary.LittleEndian.PutUint64(buf, math.Float64bits(f))
		return nil
	}

	size := typeSizeOfBase(dt)
	if size <= 0 {
		return fmt.Errorf("ads encode: unsupported data type %d", dt)
	}
	if size > len(buf) {
		return fmt.Errorf("ads encode: data type %d needs %d bytes, buffer holds %d", dt, size, len(buf))
	}
	bits, err := valueToRangeChecked(dt, value)
	if err != nil {
		return fmt.Errorf("ads encode: data type %d: %w", dt, err)
	}
	writeBaseInt(dt, buf, bits)
	return nil
}

/* ===================== VALUE CONVERSION (ReadValueAs) ===================== */

// ConvertTo reshapes a decoded value into the given target type: a
// map[string]any (or struct) into a Go struct by member name
// (case-insensitive, `ads:"name"` tag honored), a []any into a slice or
// array, and primitives across the numeric conversions a PLC value needs
// (integer widening/narrowing with range checks, integer-to-float,
// float-to-integer truncation, string/bool identity). It returns the
// converted value or an error naming the first field that does not fit.
func ConvertTo(v any, target reflect.Type) (any, error) {
	out, err := convertValue(reflect.ValueOf(v), target, 0)
	if err != nil {
		return nil, err
	}
	return out.Interface(), nil
}

// convertMaxDepth bounds the nested conversion recursion.
const convertMaxDepth = 64

func convertValue(v reflect.Value, target reflect.Type, depth int) (reflect.Value, error) {
	if depth > convertMaxDepth {
		return reflect.Value{}, errors.New("ads convert: value nested deeper than the conversion limit")
	}
	if !v.IsValid() {
		return reflect.Zero(target), nil
	}
	// An exact or assignable type passes through unchanged.
	if v.Type().AssignableTo(target) {
		return v, nil
	}
	v = indirect(v)
	if !v.IsValid() {
		return reflect.Zero(target), nil
	}
	if v.Type().AssignableTo(target) {
		return v, nil
	}

	switch target.Kind() {
	case reflect.Struct:
		return convertToStruct(v, target, depth)
	case reflect.Slice, reflect.Array:
		return convertToSlice(v, target, depth)
	case reflect.Map:
		if v.Kind() != reflect.Map {
			return reflect.Value{}, fmt.Errorf("ads convert: want a map, got %s", v.Kind())
		}
		out := reflect.MakeMapWithSize(target, v.Len())
		iter := v.MapRange()
		for iter.Next() {
			elem, err := convertValue(iter.Value(), target.Elem(), depth+1)
			if err != nil {
				return reflect.Value{}, err
			}
			out.SetMapIndex(iter.Key(), elem)
		}
		return out, nil
	case reflect.String:
		s, err := stringValue(v)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("ads convert: want a string, got %s", v.Kind())
		}
		return reflect.ValueOf(s).Convert(target), nil
	case reflect.Bool:
		b, err := boolValue(v)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("ads convert: want a bool, got %s", v.Kind())
		}
		return reflect.ValueOf(b).Convert(target), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return convertNumeric(v, target)
	}
	return reflect.Value{}, fmt.Errorf("ads convert: unsupported target %s", target.Kind())
}

// convertToStruct fills a Go struct from a map (the dynamic decode form)
// or another struct, matching fields by name case-insensitively; an
// `ads:"-"` field is skipped, an `ads:"name"` tag overrides the field name.
// Source members with no matching field are dropped, like the official
// binder.
func convertToStruct(v reflect.Value, target reflect.Type, depth int) (reflect.Value, error) {
	v = indirect(v)
	if v.Kind() != reflect.Map && v.Kind() != reflect.Struct {
		return reflect.Value{}, fmt.Errorf("ads convert: want a struct or map, got %s", v.Kind())
	}
	out := reflect.New(target).Elem()
	fields := structFieldIndex(target)

	emit := func(name string, val reflect.Value) error {
		idx, ok := fields[strings.ToUpper(name)]
		if !ok {
			return nil // unknown members are dropped
		}
		conv, err := convertValue(val, target.Field(idx).Type, depth+1)
		if err != nil {
			return fmt.Errorf("field %q: %w", name, err)
		}
		out.Field(idx).Set(conv)
		return nil
	}

	if v.Kind() == reflect.Map {
		iter := v.MapRange()
		for iter.Next() {
			key := iter.Key()
			if key.Kind() != reflect.String {
				continue
			}
			if err := emit(key.String(), iter.Value()); err != nil {
				return reflect.Value{}, err
			}
		}
		return out, nil
	}

	for i := 0; i < v.NumField(); i++ {
		sf := v.Type().Field(i)
		if sf.PkgPath != "" {
			continue
		}
		name := sf.Name
		if tag, ok := sf.Tag.Lookup("ads"); ok {
			if tag == "-" {
				continue
			}
			if tag != "" {
				name = strings.Split(tag, ",")[0]
			}
		}
		if err := emit(name, v.Field(i)); err != nil {
			return reflect.Value{}, err
		}
	}
	return out, nil
}

// convertToSlice fills a Go slice or array from a slice or array, element
// by element through the target's element type.
func convertToSlice(v reflect.Value, target reflect.Type, depth int) (reflect.Value, error) {
	v = indirect(v)
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return reflect.Value{}, fmt.Errorf("ads convert: want a slice or array, got %s", v.Kind())
	}
	if target.Kind() == reflect.Slice {
		out := reflect.MakeSlice(target, v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			elem, err := convertValue(v.Index(i), target.Elem(), depth+1)
			if err != nil {
				return reflect.Value{}, fmt.Errorf("element %d: %w", i, err)
			}
			out.Index(i).Set(elem)
		}
		return out, nil
	}
	// Fixed-size array target.
	if v.Len() > target.Len() {
		return reflect.Value{}, fmt.Errorf("ads convert: %d elements do not fit the %d-element target", v.Len(), target.Len())
	}
	out := reflect.New(target).Elem()
	for i := 0; i < v.Len(); i++ {
		elem, err := convertValue(v.Index(i), target.Elem(), depth+1)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("element %d: %w", i, err)
		}
		out.Index(i).Set(elem)
	}
	return out, nil
}

// convertNumeric converts a numeric value into the target numeric kind
// with range checking: integers keep their value (truncating toward zero
// when narrowing past the target's range is an error), floats convert from
// integers by value and truncate to integers.
func convertNumeric(v reflect.Value, target reflect.Type) (reflect.Value, error) {
	switch target.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var n int64
		switch v.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			n = v.Int()
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			n = int64(v.Uint())
		case reflect.Float32, reflect.Float64:
			f := v.Float()
			if f < math.MinInt64 || f >= math.MaxInt64+1 {
				return reflect.Value{}, fmt.Errorf("ads convert: %g overflows int64", f)
			}
			n = int64(f) // truncation toward zero, as the official binder
		default:
			return reflect.Value{}, fmt.Errorf("ads convert: want a number, got %s", v.Kind())
		}
		if width := intBitWidth(target.Kind()); width < 64 {
			shift := uint(64 - width)
			if int64(uint64(n)<<shift)>>shift != n {
				return reflect.Value{}, fmt.Errorf("ads convert: %d overflows %s", n, target)
			}
		}
		return reflect.ValueOf(n).Convert(target), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		var u uint64
		switch v.Kind() {
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			u = v.Uint()
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			n := v.Int()
			if n < 0 {
				return reflect.Value{}, fmt.Errorf("ads convert: negative %d into %s", n, target)
			}
			u = uint64(n)
		case reflect.Float32, reflect.Float64:
			f := v.Float()
			if f < 0 || f >= math.MaxUint64 {
				return reflect.Value{}, fmt.Errorf("ads convert: %g into %s", f, target)
			}
			u = uint64(f)
		default:
			return reflect.Value{}, fmt.Errorf("ads convert: want a number, got %s", v.Kind())
		}
		if width := intBitWidth(target.Kind()); width < 64 {
			if u>>uint(width) != 0 {
				return reflect.Value{}, fmt.Errorf("ads convert: %d overflows %s", u, target)
			}
		}
		return reflect.ValueOf(u).Convert(target), nil
	case reflect.Float32, reflect.Float64:
		var f float64
		switch v.Kind() {
		case reflect.Float32, reflect.Float64:
			f = v.Float()
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			f = float64(v.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			f = float64(v.Uint())
		default:
			return reflect.Value{}, fmt.Errorf("ads convert: want a number, got %s", v.Kind())
		}
		// Precision loss on conversion to float32 is expected; the
		// official binder converts the same way.
		return reflect.ValueOf(f).Convert(target), nil
	}
	return reflect.Value{}, fmt.Errorf("ads convert: unsupported numeric target %s", target.Kind())
}

/* ===================== SHARED HELPERS ===================== */

// structFieldIndex maps upper-cased field names to their struct field,
// honoring `ads:"name"` tags and skipping `ads:"-"` and unexported fields.
func structFieldIndex(t reflect.Type) map[string]int {
	out := make(map[string]int, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if sf.PkgPath != "" {
			continue
		}
		name := sf.Name
		if tag, ok := sf.Tag.Lookup("ads"); ok {
			if tag == "-" {
				continue
			}
			if tag != "" {
				name = strings.Split(tag, ",")[0]
			}
		}
		out[strings.ToUpper(name)] = i
	}
	return out
}

// lookupMember finds a member value case-insensitively.
func lookupMember(members map[string]any, name string) (any, bool) {
	if v, ok := members[name]; ok {
		return v, true
	}
	upper := strings.ToUpper(name)
	for k, v := range members {
		if strings.ToUpper(k) == upper {
			return v, true
		}
	}
	return nil, false
}

// indirect peels pointers and interfaces down to the concrete value.
func indirect(v reflect.Value) reflect.Value {
	for v.IsValid() && (v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return reflect.Value{}
		}
		v = v.Elem()
	}
	return v
}

func stringValue(v reflect.Value) (string, error) {
	v = indirect(v)
	if v.Kind() == reflect.String {
		return v.String(), nil
	}
	return "", fmt.Errorf("want a string, got %s", v.Kind())
}

func boolValue(v reflect.Value) (bool, error) {
	v = indirect(v)
	switch v.Kind() {
	case reflect.Bool:
		return v.Bool(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() != 0, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint() != 0, nil
	}
	return false, fmt.Errorf("want a bool, got %s", v.Kind())
}

func floatValue(v reflect.Value) (float64, error) {
	v = indirect(v)
	switch v.Kind() {
	case reflect.Float32, reflect.Float64:
		return v.Float(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(v.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(v.Uint()), nil
	}
	return 0, fmt.Errorf("want a float, got %s", v.Kind())
}

// intBitWidth returns the bit width of an integer kind.
func intBitWidth(k reflect.Kind) int {
	switch k {
	case reflect.Int8, reflect.Uint8:
		return 8
	case reflect.Int16, reflect.Uint16:
		return 16
	case reflect.Int32, reflect.Uint32:
		return 32
	default:
		return 64
	}
}
