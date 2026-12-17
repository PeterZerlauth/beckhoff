package symbol

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/PeterZerlauth/beckhoff/ads"
)

/* ===================== PRIMITIVE TYPE TABLE ===================== */

// primitiveType is a table entry: the DataType ID of a primitive TwinCAT
// type plus its fixed size (0 for the variable-length strings).
type primitiveType struct {
	dataType ads.DataType
	size     uint32
}

// primitiveTypes maps the canonical TwinCAT primitive type names, in
// canonical order, to their DataType ID and size. Several names share one
// ID (BYTE and USINT are both ADST_UINT8).
var primitiveTypes = []struct {
	name string
	t    primitiveType
}{
	{"BOOL", primitiveType{ads.DtBit, 1}},
	{"SINT", primitiveType{ads.DtInt8, 1}},
	{"USINT", primitiveType{ads.DtUInt8, 1}},
	{"INT", primitiveType{ads.DtInt16, 2}},
	{"UINT", primitiveType{ads.DtUInt16, 2}},
	{"DINT", primitiveType{ads.DtInt32, 4}},
	{"UDINT", primitiveType{ads.DtUInt32, 4}},
	{"LINT", primitiveType{ads.DtInt64, 8}},
	{"ULINT", primitiveType{ads.DtUInt64, 8}},
	{"REAL", primitiveType{ads.DtReal32, 4}},
	{"LREAL", primitiveType{ads.DtReal64, 8}},
	{"BYTE", primitiveType{ads.DtUInt8, 1}},
	{"WORD", primitiveType{ads.DtUInt16, 2}},
	{"DWORD", primitiveType{ads.DtUInt32, 4}},
	{"LWORD", primitiveType{ads.DtUInt64, 8}},
	{"STRING", primitiveType{ads.DtString, 0}},
	{"WSTRING", primitiveType{ads.DtWString, 0}},
}

// LookupDataType resolves a primitive TwinCAT type name (case-insensitive)
// to its DataType ID and fixed size; the size is 0 for the variable-length
// strings. User-defined names ("ST_POINT", "ARRAY[0..2] OF INT") are not
// resolved — they describe types the symbol table only names.
func LookupDataType(name string) (ads.DataType, uint32, bool) {
	upper := strings.ToUpper(name)
	for _, p := range primitiveTypes {
		if p.name == upper {
			return p.t.dataType, p.t.size, true
		}
	}
	return 0, 0, false
}

// DataTypeName returns the canonical TwinCAT name of a primitive DataType —
// the first name in canonical order (a UDINT symbol reads back as "UDINT",
// a BYTE symbol as "USINT"). It reports false for IDs outside the primitive
// table.
func DataTypeName(dataType ads.DataType) (string, bool) {
	for _, p := range primitiveTypes {
		if p.t.dataType == dataType {
			return p.name, true
		}
	}
	return "", false
}

/* ===================== TYPE UPLOAD CODEC (0xF00E) ===================== */

// DataTypeFlags mirrors the official AdsDataTypeFlags: the bits that shape
// a data type entry — which optional sections it carries and what kind of
// type it is. The flags the codec acts on or exposes are named; the
// remaining official bits pass through Flags untouched.
type DataTypeFlags uint32

const (
	// DataTypeFlagNone clears every flag bit.
	DataTypeFlagNone DataTypeFlags = 0
	// DataTypeFlagDataType marks the entry a data type (official DataType).
	DataTypeFlagDataType DataTypeFlags = 1
	// DataTypeFlagDataItem marks the entry a data item (official DataItem).
	DataTypeFlagDataItem DataTypeFlags = 2
	// DataTypeFlagReferenceTo marks a reference type (official ReferenceTo).
	DataTypeFlagReferenceTo DataTypeFlags = 4
	// DataTypeFlagMethodDeref marks a method dereference type.
	DataTypeFlagMethodDeref DataTypeFlags = 8
	// DataTypeFlagOversample marks an oversampled type.
	DataTypeFlagOversample DataTypeFlags = 0x10
	// DataTypeFlagBitValues marks a type carrying bit values.
	DataTypeFlagBitValues DataTypeFlags = 0x20
	// DataTypeFlagPropItem marks a property item.
	DataTypeFlagPropItem DataTypeFlags = 0x40
	// DataTypeFlagTypeGuid adds the 16-byte type GUID section.
	DataTypeFlagTypeGuid DataTypeFlags = 0x80
	// DataTypeFlagPersistent marks a persistent type.
	DataTypeFlagPersistent DataTypeFlags = 0x100
	// DataTypeFlagCopyMask adds the copy-mask section (Size bytes).
	DataTypeFlagCopyMask DataTypeFlags = 0x200
	// DataTypeFlagTComInterfacePtr marks a TcCom interface pointer type.
	DataTypeFlagTComInterfacePtr DataTypeFlags = 0x400
	// DataTypeFlagMethodInfos adds the method-info section (consumed, not
	// exposed).
	DataTypeFlagMethodInfos DataTypeFlags = 0x800
	// DataTypeFlagAttributes adds the attribute section (consumed, not
	// exposed).
	DataTypeFlagAttributes DataTypeFlags = 0x1000
	// DataTypeFlagEnumInfos adds the enum-info section: the enumerator
	// values of an enum type.
	DataTypeFlagEnumInfos DataTypeFlags = 0x2000
	// DataTypeFlagAligned marks an aligned type.
	DataTypeFlagAligned DataTypeFlags = 0x10000
	// DataTypeFlagStatic marks a static member.
	DataTypeFlagStatic DataTypeFlags = 0x20000
	// DataTypeFlagSoftwareProtection adds the software-protection section
	// (consumed, not exposed).
	DataTypeFlagSoftwareProtection DataTypeFlags = 0x40000
	// DataTypeFlagIgnorePersist marks a type to ignore for persistence.
	DataTypeFlagIgnorePersist DataTypeFlags = 0x80000
	// DataTypeFlagAnySizeArray marks an any-size array.
	DataTypeFlagAnySizeArray DataTypeFlags = 0x100000
	// DataTypeFlagPersistentDatatype marks the persisted data type; the
	// official enum spells it "PersistantDatatype".
	DataTypeFlagPersistentDatatype DataTypeFlags = 0x200000
	// DataTypeFlagInitOnReset marks a type initialized on reset.
	DataTypeFlagInitOnReset DataTypeFlags = 0x400000
	// DataTypeFlagPlcPointerType marks a PLC pointer type.
	DataTypeFlagPlcPointerType DataTypeFlags = 0x800000
	// DataTypeFlagRefactorInfo adds the refactor-info chain (consumed, not
	// exposed).
	DataTypeFlagRefactorInfo DataTypeFlags = 0x1000000
	// DataTypeFlagHideSubItems hides the sub items from type browsing.
	DataTypeFlagHideSubItems DataTypeFlags = 0x2000000
	// DataTypeFlagIncomplete marks an incomplete type.
	DataTypeFlagIncomplete DataTypeFlags = 0x4000000
	// DataTypeFlagContainsOnlineChangePtrRef marks a type containing an
	// online-change pointer reference.
	DataTypeFlagContainsOnlineChangePtrRef DataTypeFlags = 0x8000000
	// DataTypeFlagDeRefTypeItem adds the DeRef entries (consumed, not
	// exposed); the official enum also names this bit Variant.
	DataTypeFlagDeRefTypeItem DataTypeFlags = 0x10000000
	// DataTypeFlagExtendedEnumInfos adds the extended enum-info section
	// (consumed, not exposed).
	DataTypeFlagExtendedEnumInfos DataTypeFlags = 0x20000000
	// DataTypeFlagVariantType marks a variant type.
	DataTypeFlagVariantType DataTypeFlags = 0x40000000
	// DataTypeFlagExtendedFlags adds the extended-flags word.
	DataTypeFlagExtendedFlags DataTypeFlags = 0x80000000
)

// ArrayInfo is one array dimension of a data type: the lower bound and the
// element count of that dimension.
type ArrayInfo struct {
	LowerBound int32
	Elements   int32
}

// EnumInfo is one enumerator of an enum type: its name and the underlying
// value bytes, Size wide (the enum's base type width).
type EnumInfo struct {
	Name  string
	Value []byte
}

// DataTypeEntry is one data type description of the ADSIGRP_SYM_DT_UPLOAD (0xF00E)
// stream: the struct/array/enum type information TwinCAT servers expose
// next to the symbol table. The codec models what typed access needs —
// the type header, the array dimensions, the sub items (struct members),
// the type GUID, the copy mask and the enum values; the remaining optional
// sections (method, attribute, refactor-info, DeRef and extended-enum info)
// are consumed but not exposed.
type DataTypeEntry struct {
	// EntryName is the data type's name, e.g. "ST_POINT" or "INT".
	EntryName string

	// TypeName is the declared type, e.g. "ARRAY[0..2] OF ST_POINT".
	TypeName string

	// Comment is an optional comment.
	Comment string

	// Version, HashValue and TypeHashValue are the server's type
	// bookkeeping: the type's version counter and its hash values.
	Version       uint32
	HashValue     uint32
	TypeHashValue uint32

	// Size is the type's size in bytes; Offset its offset within a
	// containing instance (sub-item entries carry the member layout). Both
	// are in bytes, except for members carrying the BitValues flag, whose
	// Offset and Size are in bits (the official Member.Offset rule: "in
	// bits or bytes dependent on IsBitType").
	Size   uint32
	Offset uint32

	// BaseTypeID is the ADS data type of the type's base (ads.DtInt16,
	// ads.DtBigType, ...).
	BaseTypeID ads.DataType

	// Flags carries the official DataTypeFlags bits.
	Flags DataTypeFlags

	// ArrayDim is the number of dimensions; ArrayInfos holds them.
	ArrayDim   uint16
	ArrayInfos []ArrayInfo

	// SubItems are the type's sub entries — struct members — each a full
	// DataTypeEntry of its own, carrying name, size, offset and base type.
	SubItems []*DataTypeEntry

	// TypeGuid is the 16-byte type GUID (DataTypeFlagTypeGuid); nil
	// without the flag.
	TypeGuid []byte

	// CopyMask is the copy mask (DataTypeFlagCopyMask); nil without the
	// flag.
	CopyMask []byte

	// Enums are the enumerator values (DataTypeFlagEnumInfos); nil for
	// non-enum types.
	Enums []EnumInfo

	// ExtendedFlags is the official extended-flags word
	// (DataTypeFlagExtendedFlags).
	ExtendedFlags uint32
}

// dataTypeEntryHeaderSize is the fixed part of a data type entry: eight
// u32 fields plus five u16 fields.
const dataTypeEntryHeaderSize = 42

// dataTypeEntryMinSize is the smallest entry length the official stack
// accepts; an entry below it invalidates the rest of the stream.
const dataTypeEntryMinSize = 45

// maxSubItemDepth bounds the sub-item nesting like the official marshal
// context (100 levels); a deeper entry loses its sub items.
const maxSubItemDepth = 100

// maxRefactorInfoChain bounds the refactor-info chain like the official
// stack (1024 links).
const maxRefactorInfoChain = 1024

// refactorInfoNextBit links the entries of a refactor-info chain.
const refactorInfoNextBit uint32 = 0x1000000

// ParseDataTypeEntries decodes a data type stream — the blob ADSIGRP_SYM_DT_UPLOAD
// (0xF00E) returns — into data type entries. The stream is a sequence of
// self-length entries: a malformed entry is skipped and the next one read,
// mirroring the official stack, which resyncs on the declared entry length;
// an entry declaring more bytes than the stream holds ends the stream. The
// records own their data (strings and byte sections are copies), so the
// blob may be recycled.
func ParseDataTypeEntries(blob []byte) []*DataTypeEntry {
	entries, _ := ParseDataTypeEntriesPrefix(blob)
	return entries
}

// ParseDataTypeEntriesPrefix parses as many complete entries as the blob holds and
// returns them with the number of bytes consumed; a trailing partial entry
// stays unconsumed. The chunked type upload uses it to count the entries a
// read delivered without losing an entry split across reads.
func ParseDataTypeEntriesPrefix(blob []byte) (entries []*DataTypeEntry, consumed int) {
	off := 0
	for off < len(blob) {
		e, n, end := parseEntry(blob[off:], 0)
		if end {
			// A trailing partial (or over-declared) entry stays
			// unconsumed for the next read.
			break
		}
		if e != nil {
			entries = append(entries, e)
		}
		off += n
	}
	return entries, off
}

// StreamOffsetAfterEntries walks the entry lengths of a data type stream and
// returns the byte offset after the first count entries; it reports false
// when the stream holds fewer (malformed or truncated) entries than counted.
// The chunked type upload resumes at this offset — ADSIGRP_SYM_DT_UPLOAD with
// the 0x80000000 offset bit set.
func StreamOffsetAfterEntries(blob []byte, count uint32) (int, bool) {
	off := 0
	for i := uint32(0); i < count; i++ {
		if off+4 > len(blob) {
			return 0, false
		}
		entryLen := int(binary.LittleEndian.Uint32(blob[off : off+4]))
		if entryLen < dataTypeEntryMinSize || off+entryLen > len(blob) {
			return 0, false
		}
		off += entryLen
	}
	return off, true
}

// parseEntry parses one entry from buf and returns it with the number of
// bytes consumed. A nil entry with a consumed length skips a malformed
// entry to the next one; end reports that the stream ends — buf holds
// fewer bytes than the minimum entry size, or the entry declares more
// bytes than remain, which the official stack treats as the end of the
// data type block.
func parseEntry(buf []byte, depth int) (e *DataTypeEntry, consumed int, end bool) {
	if len(buf) < dataTypeEntryMinSize {
		return nil, len(buf), true
	}
	entryLength := int(binary.LittleEndian.Uint32(buf[0:4]))
	if entryLength < dataTypeEntryMinSize || entryLength > len(buf) {
		return nil, len(buf), true
	}
	span := buf[:entryLength]

	e, ok := parseEntryBody(span, depth)
	if !ok {
		// A malformed entry is skipped on its declared length, like the
		// official resync.
		return nil, entryLength, false
	}
	return e, entryLength, false
}

// parseEntryBody parses the entry body within span (already limited to the
// declared entry length). The declared entry length stays authoritative:
// whatever the sections consume, the caller advances by it.
func parseEntryBody(span []byte, depth int) (e *DataTypeEntry, ok bool) {
	e = &DataTypeEntry{
		Version:       binary.LittleEndian.Uint32(span[4:8]),
		HashValue:     binary.LittleEndian.Uint32(span[8:12]),
		TypeHashValue: binary.LittleEndian.Uint32(span[12:16]),
		Size:          binary.LittleEndian.Uint32(span[16:20]),
		Offset:        binary.LittleEndian.Uint32(span[20:24]),
		BaseTypeID:    ads.DataType(binary.LittleEndian.Uint32(span[24:28])),
		Flags:         DataTypeFlags(binary.LittleEndian.Uint32(span[28:32])),
		ArrayDim:      binary.LittleEndian.Uint16(span[38:40]),
	}
	entryNameLen := int(binary.LittleEndian.Uint16(span[32:34]))
	typeNameLen := int(binary.LittleEndian.Uint16(span[34:36]))
	commentLen := int(binary.LittleEndian.Uint16(span[36:38]))
	subItems := int(binary.LittleEndian.Uint16(span[40:42]))

	num := dataTypeEntryHeaderSize
	var err error
	if e.EntryName, num, err = readWireString(span, num, entryNameLen); err != nil {
		return nil, false
	}
	if e.TypeName, num, err = readWireString(span, num, typeNameLen); err != nil {
		return nil, false
	}
	if e.Comment, num, err = readWireString(span, num, commentLen); err != nil {
		return nil, false
	}

	// Array dimensions: a lower bound and an element count each.
	for i := 0; i < int(e.ArrayDim); i++ {
		if num+8 > len(span) {
			return nil, false
		}
		e.ArrayInfos = append(e.ArrayInfos, ArrayInfo{
			LowerBound: int32(binary.LittleEndian.Uint32(span[num : num+4])),
			Elements:   int32(binary.LittleEndian.Uint32(span[num+4 : num+8])),
		})
		num += 8
	}

	// Sub items (struct members), bounded by the entry and the nesting
	// depth; a malformed or truncated sub item drops the remaining ones,
	// like the official reader.
	if subItems > 0 {
		if depth >= maxSubItemDepth {
			num = len(span) // too deep: the sub items are ignored
		} else {
			for i := 0; i < subItems; i++ {
				sub, n, end := parseEntry(span[num:], depth+1)
				if end || n <= 0 {
					num = len(span)
					break
				}
				if sub != nil {
					e.SubItems = append(e.SubItems, sub)
				}
				num += n
			}
		}
	}

	// The optional sections follow in the official order.
	flags := e.Flags
	if flags&DataTypeFlagTypeGuid != 0 {
		if num+16 > len(span) {
			return nil, false
		}
		e.TypeGuid = append([]byte(nil), span[num:num+16]...)
		num += 16
	}
	if flags&DataTypeFlagCopyMask != 0 {
		if num+int(e.Size) > len(span) {
			return nil, false
		}
		e.CopyMask = append([]byte(nil), span[num:num+int(e.Size)]...)
		num += int(e.Size)
	}
	if flags&DataTypeFlagMethodInfos != 0 {
		if num, ok = skipMethodInfos(span, num); !ok {
			return nil, false
		}
	}
	if flags&DataTypeFlagAttributes != 0 {
		if num, ok = skipAttributes(span, num); !ok {
			return nil, false
		}
	}
	if flags&DataTypeFlagEnumInfos != 0 {
		if e.Enums, num, ok = parseEnumInfos(span, num, int(e.Size)); !ok {
			return nil, false
		}
	}
	if flags&DataTypeFlagRefactorInfo != 0 {
		if num, ok = skipRefactorInfo(span, num); !ok {
			return nil, false
		}
	}
	if flags&DataTypeFlagExtendedFlags != 0 {
		if num+4 > len(span) {
			return nil, false
		}
		e.ExtendedFlags = binary.LittleEndian.Uint32(span[num : num+4])
		num += 4
	}
	if flags&DataTypeFlagDeRefTypeItem != 0 {
		if num, ok = skipDeRefs(span, num); !ok {
			return nil, false
		}
	}
	if flags&DataTypeFlagExtendedEnumInfos != 0 {
		if num, ok = skipExtendedEnumInfos(span, num); !ok {
			return nil, false
		}
	}
	if flags&DataTypeFlagSoftwareProtection != 0 {
		if num, ok = skipSoftwareProtection(span, num); !ok {
			return nil, false
		}
	}
	return e, true
}

// readWireString reads the NUL-terminated string of the given header
// length at num and returns the new offset; the wire carries the length
// bytes plus a NUL.
func readWireString(span []byte, num, length int) (string, int, error) {
	if num+length+1 > len(span) {
		return "", num, fmt.Errorf("ads datatype: truncated string (length %d)", length)
	}
	s := string(span[num : num+length])
	return s, num + length + 1, nil
}

// parseEnumInfos parses the enum-info section: a u16 count followed by
// count enumerators — a NUL-terminated name and valueSize bytes of
// underlying value.
func parseEnumInfos(span []byte, num, valueSize int) (enums []EnumInfo, next int, ok bool) {
	if num+2 > len(span) {
		return nil, 0, false
	}
	count := int(binary.LittleEndian.Uint16(span[num : num+2]))
	num += 2
	for i := 0; i < count; i++ {
		if num+1 > len(span) {
			return nil, 0, false
		}
		nameLen := int(span[num])
		num++
		if num+nameLen+1 > len(span) {
			return nil, 0, false
		}
		name := string(span[num : num+nameLen])
		num += nameLen + 1
		if num+valueSize > len(span) {
			return nil, 0, false
		}
		value := append([]byte(nil), span[num:num+valueSize]...)
		num += valueSize
		enums = append(enums, EnumInfo{Name: name, Value: value})
	}
	return enums, num, true
}

// skipMethodInfos consumes the method-info section: a u16 count followed
// by count length-prefixed entries; the entries' contents are not modeled.
func skipMethodInfos(span []byte, num int) (int, bool) {
	if num+2 > len(span) {
		return 0, false
	}
	count := int(binary.LittleEndian.Uint16(span[num : num+2]))
	num += 2
	for i := 0; i < count; i++ {
		if num+4 > len(span) {
			return 0, false
		}
		n := int(binary.LittleEndian.Uint32(span[num : num+4]))
		if n < 4 || num+n > len(span) {
			return 0, false
		}
		num += n
	}
	return num, true
}

// skipAttributes consumes the attribute section: a u16 count followed by
// count name/value string pairs; the contents are not modeled.
func skipAttributes(span []byte, num int) (int, bool) {
	if num+2 > len(span) {
		return 0, false
	}
	count := int(binary.LittleEndian.Uint16(span[num : num+2]))
	num += 2
	for i := 0; i < count; i++ {
		if num >= len(span) {
			return 0, false
		}
		nameLen := int(span[num])
		num++
		if num+nameLen+1 > len(span) {
			return 0, false
		}
		num += nameLen + 1
		if num >= len(span) {
			return 0, false
		}
		valueLen := int(span[num])
		num++
		if num+valueLen+1 > len(span) {
			return 0, false
		}
		num += valueLen + 1
	}
	return num, true
}

// skipRefactorInfo consumes the refactor-info chain: entries of a
// count/next word plus a NUL-terminated name, linked by the next bit up to
// the official chain limit; the contents are not modeled.
func skipRefactorInfo(span []byte, num int) (int, bool) {
	for i := 0; ; i++ {
		if i >= maxRefactorInfoChain {
			return 0, false
		}
		if num+6 > len(span) {
			return 0, false
		}
		word := binary.LittleEndian.Uint32(span[num : num+4])
		nameLen := int(binary.LittleEndian.Uint16(span[num+4 : num+6]))
		if num+6+nameLen+1 > len(span) {
			return 0, false
		}
		num += 6 + nameLen + 1
		if word&refactorInfoNextBit == 0 {
			return num, true // the chain ends
		}
	}
}

// skipDeRefs consumes the DeRef section: a u16 count followed by count
// 16-byte entries; the contents are not modeled.
func skipDeRefs(span []byte, num int) (int, bool) {
	if num+2 > len(span) {
		return 0, false
	}
	count := int(binary.LittleEndian.Uint16(span[num : num+2]))
	num += 2
	if count > 0 && (num+count*16 < num || num+count*16 > len(span)) {
		return 0, false
	}
	return num + count*16, true
}

// skipExtendedEnumInfos consumes the extended enum-info section: a u16
// count followed by count size-prefixed entries; the contents are not
// modeled.
func skipExtendedEnumInfos(span []byte, num int) (int, bool) {
	if num+2 > len(span) {
		return 0, false
	}
	count := int(binary.LittleEndian.Uint16(span[num : num+2]))
	num += 2
	for i := 0; i < count; i++ {
		if num+2 > len(span) {
			return 0, false
		}
		itemSize := int(binary.LittleEndian.Uint16(span[num : num+2]))
		if itemSize < 2 || num+itemSize > len(span) {
			return 0, false
		}
		num += itemSize
	}
	return num, true
}

// skipSoftwareProtection consumes the software-protection section: a u16
// count plus a reserved word followed by count u16 protection levels.
func skipSoftwareProtection(span []byte, num int) (int, bool) {
	if num+4 > len(span) {
		return 0, false
	}
	count := int(binary.LittleEndian.Uint16(span[num : num+2]))
	num += 4
	if count > 0 && (num+count*2 < num || num+count*2 > len(span)) {
		return 0, false
	}
	return num + count*2, true
}

/* ===================== ENTRY ENCODING ===================== */

// BuildDataTypeEntry encodes a DataTypeEntry as a data type entry — the
// ADSIGRP_SYM_DT_UPLOAD wire format: the fixed header, the three strings,
// the array dimensions, the sub items and the modeled optional sections
// (type GUID, copy mask, enum infos, extended flags). The copy-mask section
// is Size bytes wide (a short mask is zero-padded). The sections the codec
// does not model are not emitted, so an entry built here parses back without
// them; the flag bits must match the fields they gate (a
// DataTypeFlagTypeGuid entry carries a 16-byte TypeGuid).
func BuildDataTypeEntry(e *DataTypeEntry) []byte {
	entryLen := dataTypeEntryHeaderSize
	entryLen += wireStringSize(e.EntryName)
	entryLen += wireStringSize(e.TypeName)
	entryLen += wireStringSize(e.Comment)
	entryLen += int(e.ArrayDim) * 8
	for _, sub := range e.SubItems {
		entryLen += len(BuildDataTypeEntry(sub))
	}
	flags := e.Flags
	if flags&DataTypeFlagTypeGuid != 0 {
		entryLen += 16
	}
	if flags&DataTypeFlagCopyMask != 0 {
		// The official copy-mask section is Size bytes wide; a short mask
		// is zero-padded to keep the wire layout valid.
		entryLen += int(e.Size)
	}
	if flags&DataTypeFlagEnumInfos != 0 {
		entryLen += 2
		for _, en := range e.Enums {
			entryLen += 1 + wireStringSize(en.Name) + int(e.Size)
		}
	}
	if flags&DataTypeFlagExtendedFlags != 0 {
		entryLen += 4
	}

	buf := make([]byte, 0, entryLen)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(entryLen))
	buf = binary.LittleEndian.AppendUint32(buf, e.Version)
	buf = binary.LittleEndian.AppendUint32(buf, e.HashValue)
	buf = binary.LittleEndian.AppendUint32(buf, e.TypeHashValue)
	buf = binary.LittleEndian.AppendUint32(buf, e.Size)
	buf = binary.LittleEndian.AppendUint32(buf, e.Offset)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(e.BaseTypeID))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(e.Flags))
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(e.EntryName)))
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(e.TypeName)))
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(e.Comment)))
	buf = binary.LittleEndian.AppendUint16(buf, e.ArrayDim)
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(e.SubItems)))
	buf = appendWireString(buf, e.EntryName)
	buf = appendWireString(buf, e.TypeName)
	buf = appendWireString(buf, e.Comment)

	for _, ai := range e.ArrayInfos {
		buf = binary.LittleEndian.AppendUint32(buf, uint32(ai.LowerBound))
		buf = binary.LittleEndian.AppendUint32(buf, uint32(ai.Elements))
	}
	for _, sub := range e.SubItems {
		buf = append(buf, BuildDataTypeEntry(sub)...)
	}
	if flags&DataTypeFlagTypeGuid != 0 {
		buf = append(buf, e.TypeGuid...)
	}
	if flags&DataTypeFlagCopyMask != 0 {
		buf = append(buf, e.CopyMask...)
		// Pad a short mask to the Size bytes the section declares.
		for i := len(e.CopyMask); i < int(e.Size); i++ {
			buf = append(buf, 0)
		}
	}
	if flags&DataTypeFlagEnumInfos != 0 {
		buf = binary.LittleEndian.AppendUint16(buf, uint16(len(e.Enums)))
		for _, en := range e.Enums {
			buf = append(buf, byte(len(en.Name)))
			buf = append(buf, en.Name...)
			buf = append(buf, 0)
			buf = append(buf, en.Value...)
		}
	}
	if flags&DataTypeFlagExtendedFlags != 0 {
		buf = binary.LittleEndian.AppendUint32(buf, e.ExtendedFlags)
	}
	return buf
}

// BuildDataTypeEntries encodes data type entries as a type-upload stream — the
// blob ADSIGRP_SYM_DT_UPLOAD returns — walkable entry by entry via the
// entryLength field.
func BuildDataTypeEntries(entries []*DataTypeEntry) []byte {
	size := 0
	for _, e := range entries {
		size += len(BuildDataTypeEntry(e))
	}
	blob := make([]byte, 0, size)
	for _, e := range entries {
		blob = append(blob, BuildDataTypeEntry(e)...)
	}
	return blob
}

// wireStringSize is the wire size of a header-length-prefixed string: its
// bytes plus the NUL terminator.
func wireStringSize(s string) int { return len(s) + 1 }

// appendWireString appends a string as its bytes plus a NUL terminator;
// the u16 length field lives in the entry header.
func appendWireString(buf []byte, s string) []byte {
	buf = append(buf, s...)
	return append(buf, 0)
}
