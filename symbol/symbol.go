// Package symbol contains the shared building blocks of ADS named-symbol
// access: the symbol metadata record, the AdsSymbolEntry wire codec and the
// symbol-name wire encoding. The ADS client (name-based access and value
// marshalling, see the client package) and the ADS server (symbol table and
// symbol entry responses, see the server package) are both built on it.
package symbol

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"unicode/utf16"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// Symbol is the metadata record of a named symbol, shared by client and
// server. On the client it is the record resolved by SymbolInfoByName (the
// Go counterpart of the C# VariableInfo); on the server it is one entry of
// the symbol table.
type Symbol struct {
	// Name is the symbol name as registered on the server.
	Name string

	// IndexGroup and IndexOffset are the raw addresses of the symbol in the
	// server's data space; they can be passed to Read/Write/ReadWrite
	// directly as an alternative to name-based access.
	IndexGroup  uint32
	IndexOffset uint32

	// Size is the symbol size in bytes (0 = bit).
	Size uint32

	// DataType is the ADS data type identifier (ads.DtInt16, ...).
	DataType ads.DataType

	// Type is the human-readable type name, e.g. "INT" or "STRING".
	Type string

	// Comment is an optional comment reported by the server.
	Comment string

	// Flags holds ADSSYMBOLFLAG_* bits (ads.SymbolFlag*).
	Flags uint32
}

/* ===================== ENTRY CODEC ===================== */

// BuildEntry encodes a Symbol as an AdsSymbolEntry: the fixed
// ads.SymbolEntryHeaderSize-byte header followed by the NUL-terminated name,
// type and comment strings. This is the wire format of the symbol entries
// returned by ADSIGRP_SYM_INFOBYNAMEEX.
func BuildEntry(sym *Symbol) []byte {
	name := []byte(sym.Name)
	typ := []byte(sym.Type)
	comment := []byte(sym.Comment)

	// entryLength = header + each string plus its NUL terminator.
	entryLen := ads.SymbolEntryHeaderSize + len(name) + 1 + len(typ) + 1 + len(comment) + 1

	buf := make([]byte, 0, entryLen)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(entryLen))
	buf = binary.LittleEndian.AppendUint32(buf, sym.IndexGroup)
	buf = binary.LittleEndian.AppendUint32(buf, sym.IndexOffset)
	buf = binary.LittleEndian.AppendUint32(buf, sym.Size)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(sym.DataType))
	buf = binary.LittleEndian.AppendUint32(buf, sym.Flags)
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(name)))
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(typ)))
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(comment)))

	buf = append(buf, name...)
	buf = append(buf, 0)
	buf = append(buf, typ...)
	buf = append(buf, 0)
	buf = append(buf, comment...)
	buf = append(buf, 0)

	return buf
}

// ParseEntry decodes an AdsSymbolEntry: the fixed header followed by the
// NUL-terminated name, type and comment strings. The string lengths from the
// header are authoritative, so trailing separators are skipped rather than
// relied upon.
func ParseEntry(entry []byte) (*Symbol, error) {
	if len(entry) < ads.SymbolEntryHeaderSize {
		return nil, fmt.Errorf("ads symbol entry: too short (%d bytes)", len(entry))
	}

	info := &Symbol{
		IndexGroup:  binary.LittleEndian.Uint32(entry[4:8]),
		IndexOffset: binary.LittleEndian.Uint32(entry[8:12]),
		Size:        binary.LittleEndian.Uint32(entry[12:16]),
		DataType:    ads.DataType(binary.LittleEndian.Uint32(entry[16:20])),
		Flags:       binary.LittleEndian.Uint32(entry[20:24]),
	}

	nameLen := int(binary.LittleEndian.Uint16(entry[24:26]))
	typeLen := int(binary.LittleEndian.Uint16(entry[26:28]))
	commentLen := int(binary.LittleEndian.Uint16(entry[28:30]))

	off := ads.SymbolEntryHeaderSize
	var err error
	if info.Name, off, err = readNString(entry, off, nameLen); err != nil {
		return nil, err
	}
	if info.Type, off, err = readNString(entry, off, typeLen); err != nil {
		return nil, err
	}
	if info.Comment, off, err = readNString(entry, off, commentLen); err != nil {
		return nil, err
	}
	return info, nil
}

// readNString reads a string of the given length at off, skips the following
// NUL terminator, and returns the new offset.
func readNString(entry []byte, off, length int) (string, int, error) {
	if length < 0 || off+length+1 > len(entry) {
		return "", off, fmt.Errorf("ads symbol entry: truncated string (length %d)", length)
	}
	s := string(entry[off : off+length])
	return s, off + length + 1, nil
}

/* ===================== SYMBOL UPLOAD ===================== */

// BuildEntries encodes the symbols as a blob of consecutive AdsSymbolEntry
// records — the wire format of ADSIGRP_SYM_UPLOAD (0xF00B). Each record is
// exactly a BuildEntry, so a reader can walk the blob entry by entry using
// the entryLength field.
func BuildEntries(syms []Symbol) []byte {
	size := 0
	for _, sym := range syms {
		size += ads.SymbolEntryHeaderSize + len(sym.Name) + 1 + len(sym.Type) + 1 + len(sym.Comment) + 1
	}

	blob := make([]byte, 0, size)
	for _, sym := range syms {
		blob = append(blob, BuildEntry(&sym)...)
	}
	return blob
}

// ParseEntries decodes a blob of consecutive AdsSymbolEntry records, as
// returned by ADSIGRP_SYM_UPLOAD. A truncated or inconsistent blob is
// reported as an error.
func ParseEntries(blob []byte) ([]Symbol, error) {
	var out []Symbol
	for off := 0; off < len(blob); {
		if off+4 > len(blob) {
			return nil, fmt.Errorf("ads symbol upload: truncated entry length at offset %d", off)
		}
		n := int(binary.LittleEndian.Uint32(blob[off : off+4]))
		if n < ads.SymbolEntryHeaderSize || off+n > len(blob) {
			return nil, fmt.Errorf("ads symbol upload: invalid entry length %d at offset %d", n, off)
		}
		sym, err := ParseEntry(blob[off : off+n])
		if err != nil {
			return nil, err
		}
		out = append(out, *sym)
		off += n
	}
	return out, nil
}

// BuildDownloadPayload encodes symbols as an ADSIGRP_SYM_DOWNLOAD (0xF00A)
// write payload: the version-1 upload-info record (symbol count + blob size,
// the 8 bytes ADSIGRP_SYM_UPLOADINFO returns) followed by the blob of
// AdsSymbolEntry records that ADSIGRP_SYM_UPLOAD returns — the download is
// the upload's wire format mirrored back into the server, which makes
// "upload a table from one server, download it into another" a two-call
// migration.
//
// The payload layout is a Go-stack convention, not an official one: the
// official stack exposes no symbol-download API (the C# client has none, the
// C# server implements none, and the download payload XAE sends is not
// publicly documented), so this format is self-consistent between the Go
// client and the Go server instead of interoperable with TwinCAT tooling.
// An empty table yields the 8-byte header alone.
func BuildDownloadPayload(syms []Symbol) []byte {
	blob := BuildEntries(syms)

	payload := make([]byte, 8, 8+len(blob))
	binary.LittleEndian.PutUint32(payload[0:4], uint32(len(syms)))
	binary.LittleEndian.PutUint32(payload[4:8], uint32(len(blob)))
	return append(payload, blob...)
}

// ParseDownloadPayload decodes an ADSIGRP_SYM_DOWNLOAD payload built by
// BuildDownloadPayload and returns its symbol records. It validates the
// upload-info header against the blob (declared count and size must match
// what the entries add up to), so a truncated or inconsistent payload is
// reported as an error.
func ParseDownloadPayload(payload []byte) ([]Symbol, error) {
	if len(payload) < 8 {
		return nil, fmt.Errorf("ads symbol download: payload too short (%d bytes)", len(payload))
	}
	count := binary.LittleEndian.Uint32(payload[0:4])
	size := binary.LittleEndian.Uint32(payload[4:8])
	if uint64(size) > uint64(len(payload)-8) {
		return nil, fmt.Errorf("ads symbol download: declared blob size %d exceeds payload (%d bytes)", size, len(payload)-8)
	}

	syms, err := ParseEntries(payload[8 : 8+size])
	if err != nil {
		return nil, err
	}
	if uint32(len(syms)) != count {
		return nil, fmt.Errorf("ads symbol download: declared %d symbols, blob holds %d", count, len(syms))
	}
	return syms, nil
}

// Hash returns the FNV-1a hash of a symbol blob, reported as the hash field
// of ADSIGRP_SYM_UPLOADINFO (0xF00C). Clients use it to detect symbol-table
// changes; the algorithm itself is not fixed by the protocol, any consistent
// hash works — this implementation just has to be stable for a given table.
func Hash(blob []byte) uint32 {
	const (
		offset32 = 2166136261
		prime32  = 16777619
	)
	h := uint32(offset32)
	for _, b := range blob {
		h ^= uint32(b)
		h *= prime32
	}
	return h
}

/* ===================== NAME WIRE FORMAT ===================== */

// TerminatedName returns name as a NUL-terminated byte slice, the wire
// format for symbol names.
func TerminatedName(name string) []byte {
	b := make([]byte, 0, len(name)+1)
	b = append(b, name...)
	return append(b, 0)
}

// NameFromRequest extracts the NUL-terminated symbol name from a symbol
// request's write data, trimming any trailing NUL padding.
func NameFromRequest(data []byte) string {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		data = data[:i]
	}
	return string(data)
}

/* ===================== VALUE MARSHALLING ===================== */

// DecodeValue marshals raw symbol bytes to an appropriate Go value according
// to the ADS data type, mirroring the C# ReadValue marshalling. Data types
// without a direct Go mapping — or values too short for the declared type —
// are returned as raw bytes.
func DecodeValue(dt ads.DataType, buf []byte) any {
	switch dt {
	case ads.DtInt8:
		if len(buf) >= 1 {
			return int8(buf[0])
		}
	case ads.DtInt16:
		if len(buf) >= 2 {
			return int16(binary.LittleEndian.Uint16(buf))
		}
	case ads.DtInt32:
		if len(buf) >= 4 {
			return int32(binary.LittleEndian.Uint32(buf))
		}
	case ads.DtInt64:
		if len(buf) >= 8 {
			return int64(binary.LittleEndian.Uint64(buf))
		}
	case ads.DtUInt8:
		if len(buf) >= 1 {
			return buf[0]
		}
	case ads.DtUInt16:
		if len(buf) >= 2 {
			return binary.LittleEndian.Uint16(buf)
		}
	case ads.DtUInt32:
		if len(buf) >= 4 {
			return binary.LittleEndian.Uint32(buf)
		}
	case ads.DtUInt64:
		if len(buf) >= 8 {
			return binary.LittleEndian.Uint64(buf)
		}
	case ads.DtReal32:
		if len(buf) >= 4 {
			return math.Float32frombits(binary.LittleEndian.Uint32(buf))
		}
	case ads.DtReal64:
		if len(buf) >= 8 {
			return math.Float64frombits(binary.LittleEndian.Uint64(buf))
		}
	case ads.DtBit:
		return len(buf) > 0 && buf[0] != 0
	case ads.DtString:
		if i := bytes.IndexByte(buf, 0); i >= 0 {
			buf = buf[:i]
		}
		return string(buf)
	case ads.DtWString:
		return DecodeWString(buf)
	}
	return buf
}

// DecodeWString decodes a UTF-16LE string terminated at the first NUL code
// unit, mirroring the C# WSTRING marshalling — the read-side counterpart of
// EncodeWString.
func DecodeWString(buf []byte) string {
	units := make([]uint16, 0, len(buf)/2)
	for i := 0; i+1 < len(buf); i += 2 {
		r := binary.LittleEndian.Uint16(buf[i:])
		if r == 0 {
			break
		}
		units = append(units, r)
	}
	return string(utf16.Decode(units))
}

/* ===================== STRING ENCODING ===================== */

// EncodeString encodes s for writing to a symbol of the given data type,
// honoring the symbol's buffer size (the write-side counterpart of
// DecodeValue): ADST_STRING becomes the raw bytes of s plus a NUL terminator,
// ADST_WSTRING becomes UTF-16LE plus a NUL code unit (see EncodeWString).
// Strings longer than the buffer are truncated so the terminator always
// fits. Any other data type is an error.
func EncodeString(dt ads.DataType, s string, sizeBytes uint32) ([]byte, error) {
	switch dt {
	case ads.DtString:
		if sizeBytes < 1 {
			return nil, fmt.Errorf("ads string: symbol size %d too small for a terminated string", sizeBytes)
		}
		payload := []byte(s)
		if uint32(len(payload)) > sizeBytes-1 {
			payload = payload[:sizeBytes-1]
		}
		return append(payload, 0), nil
	case ads.DtWString:
		return EncodeWString(s, sizeBytes)
	default:
		return nil, fmt.Errorf("ads: data type %d is not a string type", dt)
	}
}

// EncodeWString encodes s as a UTF-16LE string terminated with a NUL code
// unit, the official wire format for ADST_WSTRING (WSTRING(n) symbols carry
// 2*n+2 bytes). Strings too long for the buffer are truncated at a code unit
// boundary — never splitting a surrogate pair — so the terminator always
// fits. Symbols smaller than 2 bytes cannot hold a terminated string and are
// an error.
func EncodeWString(s string, sizeBytes uint32) ([]byte, error) {
	if sizeBytes < 2 {
		return nil, fmt.Errorf("ads wstring: symbol size %d too small for a terminated string", sizeBytes)
	}

	// Room for the payload plus the terminating NUL code unit.
	maxUnits := int(sizeBytes-2) / 2
	units := utf16.Encode([]rune(s))
	if len(units) > maxUnits {
		units = units[:maxUnits]
		// Truncation must not end on a lone high surrogate (D800–DBFF).
		// maxUnits may be 0 (WSTRING(0)): nothing is left to check then.
		if len(units) > 0 {
			if last := rune(units[len(units)-1]); last >= 0xD800 && last <= 0xDBFF {
				units = units[:len(units)-1]
			}
		}
	}

	buf := make([]byte, 0, len(units)*2+2)
	for _, r := range units {
		buf = binary.LittleEndian.AppendUint16(buf, r)
	}
	return append(buf, 0, 0), nil
}
