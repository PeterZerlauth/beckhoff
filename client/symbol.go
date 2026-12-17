package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// SymbolInfo is the metadata of a named symbol, resolved with
// ADSIGRP_SYM_INFOBYNAMEEX; it is the shared symbol record of the symbol
// package.
type SymbolInfo = symbol.Symbol

/* ===================== NAME-BASED ACCESS ===================== */

// SymbolInfoByName resolves a symbol name to its metadata using
// ADSIGRP_SYM_INFOBYNAMEEX. The returned IndexGroup/IndexOffset can be used
// with the regular Read/Write/ReadWrite methods.
func (c *Client) SymbolInfoByName(name string) (*SymbolInfo, error) {
	const op = "symbolinfobynameex"

	nameBytes := symbol.TerminatedName(name)

	// Official read-size strategy (specifications/undocumented_specs.md §7.4): start at 4 KiB,
	// grow on DeviceInvalidSize, capped at three attempts.
	readLen := uint32(4096)
	for attempt := 0; ; attempt++ {
		payload := make([]byte, 16+len(nameBytes))
		binary.LittleEndian.PutUint32(payload[0:4], uint32(ads.IndexGroupSymbolInfoByNameEx))
		binary.LittleEndian.PutUint32(payload[4:8], 0)
		binary.LittleEndian.PutUint32(payload[8:12], readLen)
		binary.LittleEndian.PutUint32(payload[12:16], uint32(len(nameBytes)))
		copy(payload[16:], nameBytes)

		resp, err := c.do(op, ads.CmdReadWrite, payload)
		if err != nil {
			return nil, err
		}
		if err := statusFrom(op, resp); err != nil {
			var se *StatusError
			if attempt < 2 && errors.As(err, &se) && se.Code == ads.DeviceInvalidSize {
				readLen *= 15
				continue
			}
			return nil, err
		}

		if len(resp) < 8 {
			return nil, fmt.Errorf("ads %s: short response (%d bytes)", op, len(resp))
		}
		n := int(binary.LittleEndian.Uint32(resp[4:8]))
		if n < ads.SymbolEntryHeaderSize || 8+n > len(resp) {
			return nil, fmt.Errorf("ads %s: invalid symbol entry length %d", op, n)
		}
		return symbol.ParseEntry(resp[8 : 8+n])
	}
}

// SymbolHandleByName resolves a symbol name to a symbol handle using
// ADSIGRP_SYM_HNDBYNAME. Each call assigns a fresh handle; release it with
// ReleaseSymbolHandle when done.
func (c *Client) SymbolHandleByName(name string) (uint32, error) {
	const op = "symbolhandlebyname"

	nameBytes := symbol.TerminatedName(name)

	payload := make([]byte, 16+len(nameBytes))
	binary.LittleEndian.PutUint32(payload[0:4], uint32(ads.IndexGroupSymbolHandleByName))
	binary.LittleEndian.PutUint32(payload[4:8], 0)
	binary.LittleEndian.PutUint32(payload[8:12], 4) // read length: the handle
	binary.LittleEndian.PutUint32(payload[12:16], uint32(len(nameBytes)))
	copy(payload[16:], nameBytes)

	resp, err := c.do(op, ads.CmdReadWrite, payload)
	if err != nil {
		return 0, err
	}
	if err := statusFrom(op, resp); err != nil {
		return 0, err
	}
	// The handle is exactly 4 data bytes: a lying length field must not
	// index past the body.
	n, err := dataFrom(op, resp, 4)
	if err != nil {
		return 0, err
	}
	if n < 4 {
		return 0, fmt.Errorf("ads %s: short response (%d bytes)", op, len(resp))
	}
	return binary.LittleEndian.Uint32(resp[8:12]), nil
}

// ReleaseSymbolHandle releases a symbol handle obtained from
// SymbolHandleByName. Releasing an unknown or already-released handle is a
// no-op.
func (c *Client) ReleaseSymbolHandle(handle uint32) error {
	var data [4]byte
	binary.LittleEndian.PutUint32(data[:], handle)
	return c.Write(uint32(ads.IndexGroupSymbolReleaseHandle), 0, data[:])
}

// ReadByHandle reads size bytes of the symbol referenced by handle into buf,
// using ADSIGRP_SYM_VALBYHND.
func (c *Client) ReadByHandle(handle uint32, buf []byte) error {
	return c.Read(uint32(ads.IndexGroupSymbolValueByHandle), handle, buf)
}

// WriteByHandle writes data to the symbol referenced by handle using
// ADSIGRP_SYM_VALBYHND.
func (c *Client) WriteByHandle(handle uint32, data []byte) error {
	return c.Write(uint32(ads.IndexGroupSymbolValueByHandle), handle, data)
}

// ReadWriteByHandle writes data to the symbol referenced by handle and reads
// the response back into readBuf, using the official Read/Write command on
// ADSIGRP_SYM_VALBYHND.
func (c *Client) ReadWriteByHandle(handle uint32, readBuf, writeData []byte) error {
	return c.ReadWrite(uint32(ads.IndexGroupSymbolValueByHandle), handle, readBuf, writeData)
}

// staleHandleErr reports whether err marks a cached symbol handle as stale:
// DeviceInvalidOffset (unknown handle, this module's servers), and
// DeviceSymbolNotFound / DeviceSymbolVersionInvalid (the official runtime
// after symbol-table changes).
func staleHandleErr(err error) bool {
	var se *StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code {
	case ads.DeviceInvalidOffset, ads.DeviceSymbolNotFound, ads.DeviceSymbolVersionInvalid:
		return true
	}
	return false
}

// cachedSymbolHandle resolves name to a symbol handle, serving from symbolCache
// on a hit and caching the HNDBYNAME resolution otherwise.
func (c *Client) cachedSymbolHandle(name string) (uint32, error) {
	c.symbolCacheMu.Lock()
	h, ok := c.symbolCache[name]
	c.symbolCacheMu.Unlock()
	if ok {
		return h, nil
	}
	h, err := c.SymbolHandleByName(name)
	if err != nil {
		return 0, err
	}
	c.cacheSymbolHandle(name, h)
	return h, nil
}

func (c *Client) cacheSymbolHandle(name string, handle uint32) {
	c.symbolCacheMu.Lock()
	c.symbolCache[name] = handle
	c.symbolCacheMu.Unlock()
}

func (c *Client) evictSymbolHandle(name string) {
	c.symbolCacheMu.Lock()
	delete(c.symbolCache, name)
	c.symbolCacheMu.Unlock()
}

// byName runs op against the symbol handle cached for name. When the server
// rejects a cached handle (the symbol table changed), the entry is dropped,
// the name re-resolved and the operation retried once. A second stale-handle
// rejection drops the entry again.
func (c *Client) byName(name string, op func(handle uint32) error) error {
	h, err := c.cachedSymbolHandle(name)
	if err != nil {
		return err
	}
	err = op(h)
	if err == nil || !staleHandleErr(err) {
		return err
	}
	c.evictSymbolHandle(name)
	if h, err = c.SymbolHandleByName(name); err != nil {
		return err
	}
	c.cacheSymbolHandle(name, h)
	if err = op(h); err != nil && staleHandleErr(err) {
		c.evictSymbolHandle(name)
	}
	return err
}

// ReadByName reads a symbol's value by name, through a cached symbol handle
// (see byName).
func (c *Client) ReadByName(name string, buf []byte) error {
	return c.byName(name, func(h uint32) error { return c.ReadByHandle(h, buf) })
}

// WriteByName writes data to a symbol's value by name, through a cached
// symbol handle.
func (c *Client) WriteByName(name string, data []byte) error {
	return c.byName(name, func(h uint32) error { return c.WriteByHandle(h, data) })
}

// ReadWriteByName writes data to a symbol's value and reads the response
// back into readBuf, through a cached symbol handle.
func (c *Client) ReadWriteByName(name string, readBuf, writeData []byte) error {
	return c.byName(name, func(h uint32) error { return c.ReadWriteByHandle(h, readBuf, writeData) })
}

// InvokeRpcMethod invokes an RPC method (a PLC method call). The method is
// addressed by the access path "<symbolPath>#<methodName>" and called with a
// Read/Write command on the method's value handle.
//
// writeData carries the marshalled in-parameters; readBuf is filled with the
// marshalled out-parameters + return value. This module has no type system,
// so the parameter layout is application-defined on both ends: size readBuf
// for the method's signature and marshal the bytes accordingly. On the
// server side, server.SymbolicServer.AddRpcMethod registers the matching
// "instance#method" entry.
//
// Properties follow the official "__get"/"__set" convention: a method name
// prefixed with either (case-insensitive) addresses the property symbol
// "<symbolPath>#<Name>", the prefix stripped. Get and set share that path
// and are told apart by the write data: empty is a get, non-empty is a set.
func (c *Client) InvokeRpcMethod(symbolPath, methodName string, readBuf, writeData []byte) error {
	if symbolPath == "" {
		return errors.New("ads client: InvokeRpcMethod: empty symbol path")
	}
	if methodName == "" {
		return errors.New("ads client: InvokeRpcMethod: empty method name")
	}
	accessName := rpcAccessName(methodName)
	if accessName == "" {
		return errors.New("ads client: InvokeRpcMethod: empty method name")
	}
	return c.ReadWriteByName(symbolPath+"#"+accessName, readBuf, writeData)
}

// rpcAccessName strips the official "__get"/"__set" property prefix
// (case-insensitive) from a method name: InvokeRpcMethod("fb",
// "__getSetpoint") addresses the symbol "fb#Setpoint".
func rpcAccessName(methodName string) string {
	if len(methodName) >= 5 {
		prefix := methodName[:5]
		if strings.EqualFold(prefix, "__get") || strings.EqualFold(prefix, "__set") {
			return methodName[5:]
		}
	}
	return methodName
}

// ReadByNameAny reads a symbol's value by name into a new buffer of the given
// size.
func (c *Client) ReadByNameAny(name string, size int) ([]byte, error) {
	buf := make([]byte, size)
	if err := c.ReadByName(name, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// ReadValue reads the value of the given symbol and marshals it to a Go
// value according to the symbol's DataType:
//
//   - ADST_INT8 / INT16 / INT32 / INT64     → int8 / int16 / int32 / int64
//   - ADST_UINT8 / UINT16 / UINT32 / UINT64 → uint8 / uint16 / uint32 / uint64
//   - ADST_REAL32 / ADST_REAL64            → float32 / float64
//   - ADST_BIT                             → bool (first byte, non-zero = true)
//   - ADST_STRING / ADST_WSTRING           → string (terminated at the first NUL)
//   - anything else, or a value too short for the declared type → raw []byte
//
// A resolved info carries the symbol's address, so the value is read with a
// single Read; without one (a hand-built info) the handle-based name flow is
// used. Size determines how many bytes are read (a size of 0, as reported for
// bit symbols, reads one byte). Servers that expose symbol data only through
// a symbol callback must be accessed via the name-based helpers.
func (c *Client) ReadValue(info *SymbolInfo) (any, error) {
	if info == nil {
		return nil, errors.New("ads readvalue: nil symbol")
	}

	size := int(info.Size)
	if size == 0 {
		size = 1 // bit symbols report a size of 0
	}

	var buf []byte
	var err error
	if info.IndexGroup != 0 {
		// Fast path: the resolved address allows a single Read.
		buf = make([]byte, size)
		err = c.Read(info.IndexGroup, info.IndexOffset, buf)
	} else {
		buf, err = c.ReadByNameAny(info.Name, size)
	}
	if err != nil {
		return nil, err
	}
	return c.decodeValue(info, buf)
}

// decodeValue marshals raw symbol bytes: through the uploaded data type
// table when the symbol's type resolves there (structs become
// map[string]any, arrays nested []any, enums their base integer), otherwise
// via the primitive DecodeValue — the raw fallback for symbols whose type
// is not described by the table.
func (c *Client) decodeValue(info *SymbolInfo, buf []byte) (any, error) {
	c.mu.Lock()
	registry := c.typeRegistry
	c.mu.Unlock()
	if registry != nil && info.Type != "" {
		if entry, ok := registry.Lookup(info.Type); ok {
			return symbol.Decode(registry, entry, buf)
		}
	}
	return symbol.DecodeValue(info.DataType, buf), nil
}

// ReadValueByName resolves the symbol name with SymbolInfoByName and reads
// its value marshalled to a Go value (see ReadValue).
func (c *Client) ReadValueByName(name string) (any, error) {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return nil, err
	}
	return c.ReadValue(info)
}

// ReadValueAs reads the value of the given symbol and returns it as T. It is
// a package-level function because Go only allows type parameters on
// functions: ReadValueAs[uint32](c, info).
//
// T is the Go type the symbol's value marshals to: the Go type the symbol's
// DataType decodes to for primitives (int16 for an INT symbol, uint32 for a
// UDINT, ...) — a primitive target must match the decoded type exactly, a
// mismatch is reported as an error. For struct and slice/array targets the
// dynamic map[string]any / []any decode form is reshaped into T by member
// and element name (case-insensitive, `ads:"name"` tag honored).
func ReadValueAs[T any](c *Client, info *SymbolInfo) (T, error) {
	var zero T
	v, err := c.ReadValue(info)
	if err != nil {
		return zero, err
	}
	out, ok := v.(T)
	if ok {
		return out, nil
	}

	// Only complex targets reshape: primitive reads keep their strict
	// exact-match contract, so a UDINT symbol read as int32 reports the
	// mismatch instead of silently converting.
	target := reflect.TypeOf((*T)(nil)).Elem()
	switch target.Kind() {
	case reflect.Struct, reflect.Slice, reflect.Array:
		converted, cerr := symbol.ConvertTo(v, target)
		if cerr != nil {
			return zero, fmt.Errorf("ads readvalue: symbol %q: %w", info.Name, cerr)
		}
		out, ok = converted.(T)
		if !ok {
			return zero, fmt.Errorf("ads readvalue: symbol %q decodes to %T, want %T", info.Name, v, zero)
		}
		return out, nil
	}
	return zero, fmt.Errorf("ads readvalue: symbol %q decodes to %T, want %T", info.Name, v, zero)
}

// ReadValueByNameAs resolves the symbol name with SymbolInfoByName and reads
// its value as T (see ReadValueAs).
func ReadValueByNameAs[T any](c *Client, name string) (T, error) {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		var zero T
		return zero, err
	}
	return ReadValueAs[T](c, info)
}

/* ===================== STRING WRITES ===================== */

// WriteString writes a Go string to the given symbol, encoded according to
// its DataType: ADST_STRING becomes the raw bytes plus a NUL terminator,
// ADST_WSTRING becomes UTF-16LE plus a NUL code unit. The string is
// truncated to fit the symbol's size; the terminator always fits.
func (c *Client) WriteString(info *SymbolInfo, s string) error {
	if info == nil {
		return errors.New("ads writestring: nil symbol")
	}
	data, err := symbol.EncodeString(info.DataType, s, info.Size)
	if err != nil {
		return err
	}
	if info.IndexGroup != 0 {
		return c.Write(info.IndexGroup, info.IndexOffset, data)
	}
	return c.WriteByName(info.Name, data)
}

// WriteStringByName resolves the symbol name with SymbolInfoByName and
// writes a Go string to it (see WriteString).
func (c *Client) WriteStringByName(name, s string) error {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return err
	}
	return c.WriteString(info, s)
}

/* ===================== TYPED WRITES ===================== */

// WriteValue marshals value into the symbol's raw bytes and writes them —
// the typed inverse of ReadValue. Structs accept a map[string]any (the
// dynamic decode form) or a Go struct (fields matched by member name,
// case-insensitive, `ads:"name"` tag honored); arrays accept slices and
// nested forms; enums accept their base integer or an enumerator name;
// primitives accept the Go values ReadValue produces.
//
// The symbol's type resolves through the data type table uploaded by
// UploadDataTypes; symbols whose type is not in the table fall back to
// primitive encoding by DataType (strings, numbers, BOOL). The raw-byte
// APIs (Write, WriteByName, WriteByHandle, WriteAny) are unchanged.
func (c *Client) WriteValue(info *SymbolInfo, value any) error {
	if info == nil {
		return errors.New("ads writevalue: nil symbol")
	}
	data, err := c.encodeTypedValue(info, value)
	if err != nil {
		return err
	}
	if info.IndexGroup != 0 {
		// Fast path: the resolved address allows a single Write.
		return c.Write(info.IndexGroup, info.IndexOffset, data)
	}
	return c.WriteByName(info.Name, data)
}

// WriteValueByName resolves the symbol name with SymbolInfoByName and
// writes the marshalled value to it (see WriteValue).
func (c *Client) WriteValueByName(name string, value any) error {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return err
	}
	return c.WriteValue(info, value)
}

// WriteValueAs marshals value of the static type T to the symbol and writes
// it (see WriteValue). It is a package-level function because Go only
// allows type parameters on functions: WriteValueAs[Point](c, info, p).
func WriteValueAs[T any](c *Client, info *SymbolInfo, value T) error {
	return c.WriteValue(info, value)
}

// WriteValueByNameAs resolves the symbol name with SymbolInfoByName and
// writes the marshalled value to it (see WriteValueAs).
func WriteValueByNameAs[T any](c *Client, name string, value T) error {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return err
	}
	return c.WriteValue(info, value)
}

// encodeTypedValue marshals value for the symbol: through the uploaded data
// type table when its type resolves there, otherwise through the primitive
// encoder for its DataType.
func (c *Client) encodeTypedValue(info *SymbolInfo, value any) ([]byte, error) {
	c.mu.Lock()
	registry := c.typeRegistry
	c.mu.Unlock()
	if registry != nil && info.Type != "" {
		if entry, ok := registry.Lookup(info.Type); ok {
			data, err := symbol.Encode(registry, entry, value)
			if err != nil {
				return nil, fmt.Errorf("ads writevalue: symbol %q: %w", info.Name, err)
			}
			return data, nil
		}
	}

	size := int(info.Size)
	if size == 0 {
		size = 1 // bit symbols report a size of 0
	}
	data, err := symbol.EncodePrimitiveValue(info.DataType, value, size)
	if err != nil {
		return nil, fmt.Errorf("ads writevalue: symbol %q: type %q: %w", info.Name, info.Type, err)
	}
	return data, nil
}

/* ===================== SYMBOL UPLOAD ===================== */

// UploadInfo is the symbol/data type upload summary returned by
// ADSIGRP_SYM_UPLOADINFO (0xF00C, version 1) or ADSIGRP_SYM_UPLOADINFO2
// (0xF00F, versions 2 and 3): how many symbols and data types the server
// exposes and how many bytes their entries occupy in the upload blobs. The
// version-2 fields (data types and dynamic symbols) and the version-3 fields
// (invalid dynamic symbols, encoding and flags) stay zero on a version-1
// server.
type UploadInfo struct {
	SymbolCount uint32
	SymbolSize  uint32

	DataTypeCount         uint32
	DataTypesBlockSize    uint32
	MaxDynamicSymbols     uint32
	UsedDynamicSymbols    uint32
	InvalidDynamicSymbols uint32

	// EncodingCodePage is the code page of the symbol names; 0 with
	// Utf8StringData set in Flags.
	EncodingCodePage uint32

	// Flags carries the upload-info flag bits (ads.UploadInfoFlag*).
	Flags uint32
}

// uploadInfoRecordSizes maps the response lengths of the upload-info record
// to their versions: official clients detect the version from the read
// length.
var uploadInfoRecordSizes = map[int]int{8: 1, 24: 2, 64: 3}

// SymbolUploadInfo queries the server's symbol-table summary with
// ADSIGRP_SYM_UPLOADINFO2 (0xF00F), falling back to
// ADSIGRP_SYM_UPLOADINFO (0xF00C) the way official clients do: the version-2
// read fails with DeviceServiceNotSupported or DeviceSymbolNotFound on a
// version-1 server. The record version comes from the response length
// (8 = version 1, 24 = version 2, 64 = version 3).
func (c *Client) SymbolUploadInfo() (*UploadInfo, error) {
	buf := make([]byte, 64)
	n, err := c.readInto(uint32(ads.IndexGroupSymbolUploadInfo2), 0, buf)
	if err != nil {
		var se *StatusError
		if !errors.As(err, &se) ||
			(se.Code != ads.DeviceServiceNotSupported && se.Code != ads.DeviceSymbolNotFound) {
			return nil, err
		}
		// Version-1 server: the short record over the old index group.
		buf = make([]byte, 8)
		if n, err = c.readInto(uint32(ads.IndexGroupSymbolUploadInfo), 0, buf); err != nil {
			return nil, err
		}
	}
	if _, ok := uploadInfoRecordSizes[n]; !ok {
		return nil, fmt.Errorf("ads symboluploadinfo: unexpected record size %d", n)
	}

	info := &UploadInfo{
		SymbolCount: binary.LittleEndian.Uint32(buf[0:4]),
		SymbolSize:  binary.LittleEndian.Uint32(buf[4:8]),
	}
	if n >= 24 {
		info.DataTypeCount = binary.LittleEndian.Uint32(buf[8:12])
		info.DataTypesBlockSize = binary.LittleEndian.Uint32(buf[12:16])
		info.MaxDynamicSymbols = binary.LittleEndian.Uint32(buf[16:20])
		info.UsedDynamicSymbols = binary.LittleEndian.Uint32(buf[20:24])
	}
	if n >= 64 {
		info.InvalidDynamicSymbols = binary.LittleEndian.Uint32(buf[24:28])
		info.EncodingCodePage = binary.LittleEndian.Uint32(buf[28:32])
		info.Flags = binary.LittleEndian.Uint32(buf[32:36])
	}
	return info, nil
}

// uploadChunkSize bounds a single ADSIGRP_SYM_UPLOAD read; a variable (not a
// constant) so tests can exercise the chunked path.
var uploadChunkSize = uint32(ams.MaxPacketSize)

// UploadSymbols downloads the server's whole symbol table with
// ADSIGRP_SYM_UPLOAD (0xF00B) and parses it into symbol records. The blob is
// read through the read command's offset/length interface, chunked at
// uploadChunkSize. An empty table yields a nil slice and no error.
func (c *Client) UploadSymbols() ([]SymbolInfo, error) {
	const op = "symbolupload"

	info, err := c.SymbolUploadInfo()
	if err != nil {
		return nil, err
	}

	blob := make([]byte, 0, info.SymbolSize)
	for uint32(len(blob)) < info.SymbolSize {
		want := info.SymbolSize - uint32(len(blob))
		if want > uploadChunkSize {
			want = uploadChunkSize
		}
		buf := make([]byte, want)
		if err := c.Read(uint32(ads.IndexGroupSymbolUpload), uint32(len(blob)), buf); err != nil {
			return nil, err
		}
		blob = append(blob, buf...)
	}

	symbols, err := symbol.ParseEntries(blob)
	if err != nil {
		return nil, fmt.Errorf("ads %s: %w", op, err)
	}
	c.mu.Lock()
	c.cachedSymbols = symbols
	c.mu.Unlock()
	return symbols, nil
}

// Symbols returns the cached symbol table of the last successful
// UploadSymbols call, nil until symbols are uploaded (the symbol-loader
// pattern: upload once, read the list without another round trip).
func (c *Client) Symbols() []SymbolInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cachedSymbols
}

// dataTypeUploadChunkSize bounds a single ADSIGRP_SYM_DT_UPLOAD read in the
// chunked path (the official 65536-byte chunk); a variable so tests can
// exercise the chunked path.
var dataTypeUploadChunkSize = uint32(65536)

// UploadDataTypes downloads the server's data type table with
// ADSIGRP_SYM_DT_UPLOAD (0xF00E) and parses it into data type entries. The
// blob size comes from the upload-info record: a block smaller than 65536
// bytes travels in one read; a larger one is walked chunk by chunk, resuming
// at the 0x80000000 entry offset the way official clients do. An empty table
// yields a nil slice and no error. The result is cached for DataTypes().
func (c *Client) UploadDataTypes() ([]*symbol.DataTypeEntry, error) {
	const op = "uploadDataTypes"

	info, err := c.SymbolUploadInfo()
	if err != nil {
		return nil, err
	}
	if info.DataTypeCount == 0 || info.DataTypesBlockSize == 0 {
		c.mu.Lock()
		c.cachedDataTypes = nil
		c.typeRegistry = nil
		c.mu.Unlock()
		return nil, nil
	}

	var entries []*symbol.DataTypeEntry
	if info.DataTypesBlockSize < 65536 {
		buf := make([]byte, info.DataTypesBlockSize)
		if _, err := c.readInto(uint32(ads.IndexGroupSymbolDataTypeUpload), 0, buf); err != nil {
			return nil, err
		}
		entries = symbol.ParseDataTypeEntries(buf)
	} else {
		// Chunked walk: each read resumes after the entries delivered so
		// far, so an entry split across reads never goes missing.
		for count := uint32(0); count < info.DataTypeCount; {
			buf := make([]byte, dataTypeUploadChunkSize)
			n, err := c.readInto(uint32(ads.IndexGroupSymbolDataTypeUpload), 0x80000000|count, buf)
			if err != nil {
				return nil, err
			}
			parsed, _ := symbol.ParseDataTypeEntriesPrefix(buf[:n])
			if len(parsed) == 0 {
				// The server delivered no complete entry: the walk
				// cannot advance, stop rather than spin.
				return nil, fmt.Errorf("ads %s: data type upload stalled after %d of %d types",
					op, count, info.DataTypeCount)
			}
			entries = append(entries, parsed...)
			count += uint32(len(parsed))
		}
	}

	c.mu.Lock()
	c.cachedDataTypes = entries
	c.typeRegistry = symbol.NewTypeRegistry(entries)
	c.mu.Unlock()
	return entries, nil
}

// DataTypes returns the cached data type table of the last successful
// UploadDataTypes call, nil until data types are uploaded (the
// symbol-loader pattern).
func (c *Client) DataTypes() []*symbol.DataTypeEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cachedDataTypes
}

// DownloadSymbols pushes a symbol table to the server with
// ADSIGRP_SYM_DOWNLOAD (0xF00A) — the reverse of UploadSymbols: the server
// registers every record like AddSymbol (replacing an entry of the same
// name), so a symbol table migrates between servers with upload + download.
//
// The payload layout is a Go-stack convention, not an official one (see
// symbol.BuildDownloadPayload), so this works between Go servers rather than
// with TwinCAT tooling. The whole table travels in one Write; a table
// larger than a single ADS packet is rejected.
func (c *Client) DownloadSymbols(symbols []SymbolInfo) error {
	return c.Write(uint32(ads.IndexGroupSymbolDownload), 0, symbol.BuildDownloadPayload(symbols))
}

/* ===================== CACHED SYMBOLS ===================== */

// Symbol is a name-resolved symbol with a lazily acquired value handle.
// Resolve it once with Client.NewSymbol and reuse it for repeated access:
// the handle is acquired on first use and cached, so every operation after
// the first costs a single round trip. Release the symbol when done to free
// the server-side handle. When the server drops the cached handle (e.g. a
// link loss followed by Resurrect), the next operation re-acquires it.
type Symbol struct {
	c      *Client
	info   SymbolInfo
	handle uint32 // lazily acquired value handle; 0 = not yet

	mu sync.Mutex // guards handle
}

// NewSymbol resolves name with SymbolInfoByName and returns a cached Symbol
// for it. The value handle is not acquired yet — the first Read/Write/Value
// does that.
func (c *Client) NewSymbol(name string) (*Symbol, error) {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return nil, err
	}
	return &Symbol{c: c, info: *info}, nil
}

// Info returns the resolved symbol metadata.
func (s *Symbol) Info() SymbolInfo {
	return s.info
}

// Read reads the symbol's value into buf using the cached handle.
func (s *Symbol) Read(buf []byte) error {
	return s.doWithHandle(func(h uint32) error { return s.c.ReadByHandle(h, buf) })
}

// Write writes data to the symbol using the cached handle.
func (s *Symbol) Write(data []byte) error {
	return s.doWithHandle(func(h uint32) error { return s.c.WriteByHandle(h, data) })
}

// WriteString writes a Go string to the symbol, encoded according to its
// DataType (see symbol.EncodeString) and truncated to its size.
func (s *Symbol) WriteString(str string) error {
	data, err := symbol.EncodeString(s.info.DataType, str, s.info.Size)
	if err != nil {
		return err
	}
	return s.Write(data)
}

// ReadWrite writes data to the symbol and reads the response back into
// readBuf, using the cached handle.
func (s *Symbol) ReadWrite(readBuf, writeData []byte) error {
	return s.doWithHandle(func(h uint32) error {
		return s.c.ReadWriteByHandle(h, readBuf, writeData)
	})
}

// Value reads the symbol's value and marshals it like Client.ReadValue
// (typed through the uploaded data type table when the symbol's type
// resolves there).
func (s *Symbol) Value() (any, error) {
	size := int(s.info.Size)
	if size == 0 {
		size = 1 // bit symbols report a size of 0
	}
	buf := make([]byte, size)
	if err := s.Read(buf); err != nil {
		return nil, err
	}
	return s.c.decodeValue(&s.info, buf)
}

// Release frees the cached handle with the server. It is safe to call
// multiple times; after it, the next operation acquires a fresh handle.
func (s *Symbol) Release() error {
	s.mu.Lock()
	h := s.handle
	s.handle = 0
	s.mu.Unlock()
	if h == 0 {
		return nil
	}
	return s.c.ReleaseSymbolHandle(h)
}

// cachedHandle acquires the value handle on first use, then caches it.
func (s *Symbol) cachedHandle() (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handle != 0 {
		return s.handle, nil
	}
	h, err := s.c.SymbolHandleByName(s.info.Name)
	if err != nil {
		return 0, err
	}
	s.handle = h
	return h, nil
}

// invalidateHandle drops the cached value handle; the next operation
// re-acquires it.
func (s *Symbol) invalidateHandle() {
	s.mu.Lock()
	s.handle = 0
	s.mu.Unlock()
}

// doWithHandle runs op against the symbol's cached handle, acquiring it on
// first use. A stale-handle rejection (the server dropped the handle, e.g.
// a Resurrect re-created it) drops the cache, re-acquires and retries once.
func (s *Symbol) doWithHandle(op func(handle uint32) error) error {
	h, err := s.cachedHandle()
	if err != nil {
		return err
	}
	err = op(h)
	if err == nil || !staleHandleErr(err) {
		return err
	}
	s.invalidateHandle()
	if h, err = s.cachedHandle(); err != nil {
		return err
	}
	if err = op(h); err != nil && staleHandleErr(err) {
		s.invalidateHandle()
	}
	return err
}

// AddDeviceNotificationByName registers a device notification for a named
// symbol. The name is resolved to a symbol handle and the notification is
// registered on ADSIGRP_SYM_VALBYHND with that handle — official servers
// reject notifications on a symbol's raw data area. The symbol handle is
// held until the notification handle is passed to DeleteDeviceNotification.
func (c *Client) AddDeviceNotificationByName(name string, mode ads.AdsTransMode, maxDelay, cycleTime time.Duration, handler NotificationHandler) (uint32, error) {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return 0, err
	}
	if info.Size == 0 {
		return 0, errors.New("ads client: add device notification: zero length")
	}
	symbolHandle, err := c.SymbolHandleByName(name)
	if err != nil {
		return 0, err
	}
	h, err := c.AddDeviceNotification(uint32(ads.IndexGroupSymbolValueByHandle), symbolHandle, info.Size, mode, maxDelay, cycleTime, handler)
	if err != nil {
		// The subscription did not take: release the symbol handle.
		_ = c.ReleaseSymbolHandle(symbolHandle)
		return 0, err
	}

	c.notifMu.Lock()
	c.notifSymbols[h] = symbolHandle
	if rec, ok := c.notifs[h]; ok {
		rec.symbolName = name // Resurrect re-resolves the handle by this name
	}
	c.notifMu.Unlock()
	return h, nil
}

// RegisterSymbolVersionChanged registers an on-change notification on
// ADSIGRP_SYM_VERSION (0xF008) and invokes handler whenever the server's
// symbol table changes. The notification data is a single byte: the
// symbol-version counter. Unregister with DeleteDeviceNotification.
//
// Note: the official C# client drops the first version push after its
// instance starts, so interop checks must trigger at least two table changes
// for the event to fire. Go clients receive every push.
func (c *Client) RegisterSymbolVersionChanged(handler NotificationHandler) (uint32, error) {
	return c.AddDeviceNotification(uint32(ads.IndexGroupSymbolVersion), 0, 1,
		ads.AdsTransServerOnCha, 0, 0, handler)
}

// SubscribeAll registers a device notification for every symbol of the
// server's table, all dispatching to the same handler. It returns the
// notification handles; pass them to UnsubscribeAll to tear the whole set
// down. RPC method entries are skipped; bit symbols (size 0) register with
// length 1. If any registration fails, everything registered so far is
// rolled back.
func (c *Client) SubscribeAll(mode ads.AdsTransMode, maxDelay, cycleTime time.Duration, handler NotificationHandler) ([]uint32, error) {
	symbols, err := c.UploadSymbols()
	if err != nil {
		return nil, err
	}

	handles := make([]uint32, 0, len(symbols))
	for _, symbol := range symbols {
		// RPC method entries: the server does not support notifications
		// on them.
		if symbol.DataType == ads.DtBigType && symbol.IndexGroup == 0 && symbol.IndexOffset == 0 {
			continue
		}

		size := symbol.Size
		if size == 0 {
			size = 1 // bit symbols: one byte is the smallest meaningful sample
		}
		h, err := c.AddDeviceNotification(symbol.IndexGroup, symbol.IndexOffset, size,
			mode, maxDelay, cycleTime, handler)
		if err != nil {
			// Roll back: a partial subscription set is more confusing
			// than none.
			for _, old := range handles {
				_ = c.DeleteDeviceNotification(old)
			}
			return nil, err
		}
		handles = append(handles, h)
	}
	return handles, nil
}

// UnsubscribeAll deletes every handle in handles and returns the first
// error encountered, having attempted all of them.
func (c *Client) UnsubscribeAll(handles []uint32) error {
	var firstErr error
	for _, h := range handles {
		if err := c.DeleteDeviceNotification(h); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
