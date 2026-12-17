package symbol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// Base-type helpers shared by the typed-value codec: the wire size and
// signedness of the primitive ADS data types, integer (de)coding, and the
// bit-level accessors for BitValues members (whose Offset and Size are in
// bits, little-endian bit order within the instance).

// baseWireSize maps the primitive ADS data types to their wire size; 0
// marks types without a fixed integer width (strings, bit, unknown).
func baseWireSize(dt ads.DataType) int {
	switch dt {
	case ads.DtInt8, ads.DtUInt8:
		return 1
	case ads.DtInt16, ads.DtUInt16:
		return 2
	case ads.DtInt32, ads.DtUInt32, ads.DtReal32:
		return 4
	case ads.DtInt64, ads.DtUInt64, ads.DtReal64:
		return 8
	}
	return 0
}

// typeSizeOfBase returns the fixed wire size of the integer base of an
// enum or BitValues member; 0 when the base has no fixed width.
func typeSizeOfBase(dt ads.DataType) int { return baseWireSize(dt) }

// isUnsignedBase reports whether the ADS data type is an unsigned integer.
func isUnsignedBase(dt ads.DataType) bool {
	switch dt {
	case ads.DtUInt8, ads.DtUInt16, ads.DtUInt32, ads.DtUInt64:
		return true
	}
	return false
}

// isIntegerBase reports whether the ADS data type is a fixed-width integer.
func isIntegerBase(dt ads.DataType) bool { return typeSizeOfBase(dt) > 0 }

// decodeBaseInt decodes an integer of the given ADS data type from buf.
func decodeBaseInt(dt ads.DataType, buf []byte) (any, error) {
	size := typeSizeOfBase(dt)
	if size == 0 || size > len(buf) {
		return nil, fmt.Errorf("ads: base type %d needs %d bytes", dt, size)
	}
	switch dt {
	case ads.DtInt8:
		return int8(buf[0]), nil
	case ads.DtInt16:
		return int16(binary.LittleEndian.Uint16(buf)), nil
	case ads.DtInt32:
		return int32(binary.LittleEndian.Uint32(buf)), nil
	case ads.DtInt64:
		return int64(binary.LittleEndian.Uint64(buf)), nil
	case ads.DtUInt8:
		return buf[0], nil
	case ads.DtUInt16:
		return binary.LittleEndian.Uint16(buf), nil
	case ads.DtUInt32:
		return binary.LittleEndian.Uint32(buf), nil
	case ads.DtUInt64:
		return binary.LittleEndian.Uint64(buf), nil
	}
	return nil, fmt.Errorf("ads: base type %d is not an integer", dt)
}

// bitsToUint converts a decoded bit pattern into the Go integer type of
// the base data type.
func bitsToUint(dt ads.DataType, bits uint64) (any, error) {
	size := typeSizeOfBase(dt)
	if size == 0 {
		return nil, fmt.Errorf("ads: base type %d is not an integer", dt)
	}
	switch size {
	case 1:
		if isUnsignedBase(dt) {
			return uint8(bits), nil
		}
		return int8(bits), nil
	case 2:
		if isUnsignedBase(dt) {
			return uint16(bits), nil
		}
		return int16(bits), nil
	case 4:
		if isUnsignedBase(dt) {
			return uint32(bits), nil
		}
		return int32(bits), nil
	default:
		if isUnsignedBase(dt) {
			return bits, nil
		}
		return int64(bits), nil
	}
}

// writeBaseInt writes an integer of the given ADS data type into buf.
func writeBaseInt(dt ads.DataType, buf []byte, bits uint64) {
	switch dt {
	case ads.DtInt16, ads.DtUInt16:
		binary.LittleEndian.PutUint16(buf, uint16(bits))
	case ads.DtInt32, ads.DtUInt32, ads.DtReal32:
		binary.LittleEndian.PutUint32(buf, uint32(bits))
	case ads.DtInt64, ads.DtUInt64, ads.DtReal64:
		binary.LittleEndian.PutUint64(buf, bits)
	default:
		buf[0] = byte(bits)
	}
}

// valueToIntBits converts a reflect.Value of integer or bool kind into its
// uint64 value. Floats are rejected: a float bit pattern is not an integer
// value, and PLC integer symbols carry counts, not IEEE encodings.
func valueToIntBits(v reflect.Value) (uint64, error) {
	v = indirect(v)
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			return 1, nil
		}
		return 0, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := v.Int()
		if n < 0 {
			// Two's complement, as the wire carries it.
			return uint64(n), nil
		}
		return uint64(n), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint(), nil
	}
	return 0, fmt.Errorf("want an integer, got %s", v.Kind())
}

// valueToRangeChecked converts a reflect.Value into its uint64 value and
// verifies it fits the given base data type.
func valueToRangeChecked(dt ads.DataType, v reflect.Value) (uint64, error) {
	bits, err := valueToIntBits(v)
	if err != nil {
		return 0, err
	}
	size := typeSizeOfBase(dt)
	if size == 0 {
		return 0, fmt.Errorf("ads: base type %d is not an integer", dt)
	}
	if size < 8 {
		max := uint64(1) << (size * 8)
		if isUnsignedBase(dt) {
			if bits >= max {
				return 0, fmt.Errorf("value %d overflows %d unsigned bytes", bits, size)
			}
			return bits, nil
		}
		// Signed: the two's-complement pattern must round-trip through
		// the width — sign-extend the low size bits and compare.
		s := int64(bits)
		shift := uint(64 - size*8)
		if s<<shift>>shift != s {
			return 0, fmt.Errorf("value %d overflows %d signed bytes", s, size)
		}
		return bits, nil
	}
	return bits, nil
}

// bitFieldValue converts a BitValues member's value into its bit pattern:
// BOOL members contribute 0/1, integer bases go through the range check.
func bitFieldValue(dt ads.DataType, v reflect.Value) (uint64, error) {
	if dt == ads.DtBit {
		b, err := boolValue(v)
		if err != nil {
			return 0, err
		}
		if b {
			return 1, nil
		}
		return 0, nil
	}
	return valueToRangeChecked(dt, v)
}

// extractBits reads bitSize bits starting at bitOffset from buf, in
// little-endian bit order (bit 0 is the low bit of buf[0], the first bit
// of the field becomes the field's low bit).
func extractBits(buf []byte, bitOffset, bitSize int) (uint64, error) {
	if bitSize <= 0 || bitSize > 64 {
		return 0, fmt.Errorf("ads: bit field of %d bits unsupported", bitSize)
	}
	if bitOffset < 0 || bitOffset+bitSize > len(buf)*8 {
		return 0, errors.New("ads: bit field exceeds the buffer")
	}
	var bits uint64
	for i := 0; i < bitSize; i++ {
		pos := bitOffset + i
		bit := uint64((buf[pos/8] >> (pos % 8)) & 1)
		bits |= bit << i
	}
	return bits, nil
}

// setBits writes the low bitSize bits of bits into buf at bitOffset, in
// the same little-endian bit order as extractBits.
func setBits(buf []byte, bitOffset, bitSize int, bits uint64) error {
	if bitSize <= 0 || bitSize > 64 {
		return fmt.Errorf("ads: bit field of %d bits unsupported", bitSize)
	}
	if bitOffset < 0 || bitOffset+bitSize > len(buf)*8 {
		return errors.New("ads: bit field exceeds the buffer")
	}
	for i := 0; i < bitSize; i++ {
		pos := bitOffset + i
		mask := uint8(1 << (pos % 8))
		if (bits>>i)&1 != 0 {
			buf[pos/8] |= mask
		} else {
			buf[pos/8] &^= mask
		}
	}
	return nil
}

// EncodePrimitiveValue encodes a Go value into a raw buffer of sizeBytes
// for the given ADS data type — the primitive half of the typed encoder,
// used when a symbol's type is not described by an uploaded data type
// table. Strings are truncated to sizeBytes (the NUL always fits), the
// integer and float types are range-checked, and bit symbols need
// sizeBytes >= 1.
func EncodePrimitiveValue(dt ads.DataType, value any, sizeBytes int) ([]byte, error) {
	if sizeBytes <= 0 {
		return nil, errors.New("ads encode: buffer size must be positive")
	}
	buf := make([]byte, sizeBytes)
	if err := encodePrimitive(dt, reflect.ValueOf(value), buf); err != nil {
		return nil, err
	}
	return buf, nil
}
