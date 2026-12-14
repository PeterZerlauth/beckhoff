package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// SymbolInfo is the metadata of a named symbol, resolved from the server
// with ADSIGRP_SYM_INFOBYNAMEEX. It mirrors the AdsSymbolEntry structure and
// the C# VariableInfo, and is the shared symbol record of the symbol
// package.
type SymbolInfo = symbol.Symbol

/* ===================== NAME-BASED ACCESS ===================== */

// SymbolInfoByName resolves a symbol name to its metadata using
// ADSIGRP_SYM_INFOBYNAMEEX, mirroring the C# CreateVariableInfo(name). The
// returned IndexGroup/IndexOffset can be used with the regular
// Read/Write/ReadWrite methods.
func (c *Client) SymbolInfoByName(name string) (*SymbolInfo, error) {
	const op = "symbolinfobynameex"

	nameBytes := symbol.TerminatedName(name)

	// Read strategy mirroring the official client
	// (TwinCAT.Ads RepeatedExtendingBufferReadWrite): start with a 4 KiB
	// read buffer; on DeviceInvalidSize (0x0705) grow it ×15 and retry,
	// three attempts at most (4096 → 61440 → 921600). Official servers
	// reject a zero read length with 0x0705; the Go server ignores the
	// field and always returns the full entry.
	readLen := uint32(4096)
	for attempt := 0; ; attempt++ {
		payload := make([]byte, 16+len(nameBytes))
		binary.LittleEndian.PutUint32(payload[0:4], ads.IgrpSymInfoByNameEx)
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
// ReleaseSymbolHandle when done. The by-name operations (ReadByName,
// WriteByName, ...) manage their own cached handles and do not use this
// resolution path's results.
func (c *Client) SymbolHandleByName(name string) (uint32, error) {
	const op = "symbolhandlebyname"

	nameBytes := symbol.TerminatedName(name)

	payload := make([]byte, 16+len(nameBytes))
	binary.LittleEndian.PutUint32(payload[0:4], ads.IgrpSymHandleByName)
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
	// The handle is exactly 4 data bytes: a response whose length field
	// lies (e.g. zero with no data) must not index past the body.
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
// SymbolHandleByName using ADSIGRP_SYM_RELEASEHND. Releasing an unknown or
// already-released handle is a no-op.
func (c *Client) ReleaseSymbolHandle(handle uint32) error {
	var data [4]byte
	binary.LittleEndian.PutUint32(data[:], handle)
	return c.Write(ads.IgrpSymReleaseHandle, 0, data[:])
}

// ReadByHandle reads size bytes of the symbol referenced by handle into buf,
// using ADSIGRP_SYM_VALBYHND.
func (c *Client) ReadByHandle(handle uint32, buf []byte) error {
	return c.Read(ads.IgrpSymValueByHandle, handle, buf)
}

// WriteByHandle writes data to the symbol referenced by handle using
// ADSIGRP_SYM_VALBYHND.
func (c *Client) WriteByHandle(handle uint32, data []byte) error {
	return c.Write(ads.IgrpSymValueByHandle, handle, data)
}

// ReadWriteByHandle writes data to the symbol referenced by handle and reads
// the response back into readBuf, mirroring the C#
// TcAdsClient.ReadWrite(variableHandle, ...) overload. It sends the official
// Read/Write command on ADSIGRP_SYM_VALBYHND (indexOffset = handle), the same
// command PLC method calls (TcRpcEnable) use.
func (c *Client) ReadWriteByHandle(handle uint32, readBuf, writeData []byte) error {
	return c.ReadWrite(ads.IgrpSymValueByHandle, handle, readBuf, writeData)
}

// staleHandleErr reports whether err marks a cached symbol handle as no
// longer resolving — the codes official clients treat as stale-handle
// conditions and retry after re-acquiring the handle: DeviceInvalidOffset
// (an unknown handle, which the servers in this module return), and
// DeviceSymbolNotFound / DeviceSymbolVersionInvalid (what the official
// runtime reports after symbol-table changes).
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

// cachedSymbolHandle resolves name to a symbol handle, serving the call from
// symCache on a hit and caching the result of an ADSIGRP_SYM_HNDBYNAME
// resolution otherwise. The cache is per client; the server assigns a fresh
// handle per resolution request, so cached handles never collide with handles
// other callers hold (SymbolHandleByName, Symbol, by-name subscriptions).
func (c *Client) cachedSymbolHandle(name string) (uint32, error) {
	c.symCacheMu.Lock()
	h, ok := c.symCache[name]
	c.symCacheMu.Unlock()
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
	c.symCacheMu.Lock()
	c.symCache[name] = handle
	c.symCacheMu.Unlock()
}

func (c *Client) evictSymbolHandle(name string) {
	c.symCacheMu.Lock()
	delete(c.symCache, name)
	c.symCacheMu.Unlock()
}

// byName runs op against the symbol handle cached for name, turning the
// name-based access into the single ADSIGRP_SYM_VALBYHND request a held
// handle needs. When the server rejects a cached handle (the symbol table
// changed underneath), the entry is dropped, the name re-resolved and the
// operation retried once — the official HandleCache semantics. A second
// stale-handle rejection drops the entry again, so the next call starts
// over instead of reusing a handle the server keeps refusing.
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

// ReadByName reads a symbol's value by name. The first call for a name
// resolves it to a symbol handle (ADSIGRP_SYM_HNDBYNAME) and caches it;
// later calls read through the cached handle with a single
// ADSIGRP_SYM_VALBYHND request. When the server rejects a cached handle
// (its symbol table changed), the entry is dropped, the name re-resolved
// and the read retried once. Cached handles live until the client is
// discarded or the server reports them stale; release handles obtained
// explicitly via SymbolHandleByName with ReleaseSymbolHandle.
func (c *Client) ReadByName(name string, buf []byte) error {
	return c.byName(name, func(h uint32) error { return c.ReadByHandle(h, buf) })
}

// WriteByName writes data to a symbol's value by name, using the same
// cached-handle flow as ReadByName.
func (c *Client) WriteByName(name string, data []byte) error {
	return c.byName(name, func(h uint32) error { return c.WriteByHandle(h, data) })
}

// ReadWriteByName writes data to a symbol's value and reads the response back
// into readBuf, using the same cached-handle flow as ReadByName/WriteByName.
func (c *Client) ReadWriteByName(name string, readBuf, writeData []byte) error {
	return c.byName(name, func(h uint32) error { return c.ReadWriteByHandle(h, readBuf, writeData) })
}

// InvokeRpcMethod invokes an RPC method (a PLC method call, the Go
// counterpart of the C# AdsClient.InvokeRpcMethod). The method is addressed
// by the official RPC access path "<symbolPath>#<methodName>" — the name a
// TcRpcEnable method carries in the symbol table. The path is resolved to a
// variable handle through the cached-handle flow of ReadByName/WriteByName,
// and the call itself is a Read/Write command on ADSIGRP_SYM_VALBYHND — the
// same wire command the official client sends.
//
// writeData carries the marshalled in-parameters; readBuf is filled with the
// marshalled out-parameters + return value. This module has no type system,
// so the parameter layout is application-defined on both ends: size readBuf
// for the method's signature and marshal the bytes accordingly — a method
// with a struct input (e.g. METHOD M_ADD : LREAL VAR_INPUT Param :
// T_Pair) simply takes the marshalled struct bytes (two LREALs: 16 in, 8
// out). On the server side, server.SymbolicServer.AddRpcMethod registers
// the matching "instance#method" entry.
//
// Properties follow the official RpcInvokeParser convention: a method name
// prefixed with "__get" or "__set" (case-insensitive) addresses the property
// symbol "<symbolPath>#<Name>" — the prefix is stripped from the access
// path. Both accessors share that one path; get and set are told apart by
// the write data: a get call passes none and reads the value from readBuf,
// a set call passes the marshalled value (and may read back the new value).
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

// rpcAccessName applies the official RpcInvokeParser convention to a method
// name: a "__get"/"__set" prefix (case-insensitive, 5 characters) marks a
// property accessor and is stripped from the access path, so
// InvokeRpcMethod("fb", "__getSetpoint") addresses the symbol "fb#Setpoint".
// Plain method names pass through unchanged.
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

// ReadValue reads the value of the given symbol and marshals it to an
// appropriate Go value according to the symbol's data type — the Go
// counterpart of the C# AdsClient.ReadValue(ISymbol), which returns the value
// as a boxed object marshalled to the matching .NET type.
//
// An info resolved with SymbolInfoByName carries the symbol's address, so the
// value is read with a single Read at that address (one round trip). Without
// an address (a hand-built info), the official handle-based flow is used
// (ADSIGRP_SYM_HNDBYNAME → ADSIGRP_SYM_VALBYHND → ADSIGRP_SYM_RELEASEHND).
// Its Size determines how many bytes are read (a size of 0, as reported for
// bit symbols, reads one byte). Marshalling follows the symbol's DataType:
//
//   - ADST_INT8 / INT16 / INT32 / INT64     → int8 / int16 / int32 / int64
//   - ADST_UINT8 / UINT16 / UINT32 / UINT64 → uint8 / uint16 / uint32 / uint64
//   - ADST_REAL32 / ADST_REAL64            → float32 / float64
//   - ADST_BIT                             → bool (first byte, non-zero = true)
//   - ADST_STRING / ADST_WSTRING           → string (terminated at the first NUL)
//   - anything else, or a value too short for the declared type → raw []byte
//
// Servers that expose symbol data only through a symbol callback (not at the
// raw address) must be accessed via the name-based helpers instead.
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
	return symbol.DecodeValue(info.DataType, buf), nil
}

// ReadValueByName resolves the symbol name with SymbolInfoByName and reads
// its value marshalled to an appropriate Go value — the one-step counterpart
// of the C# AdsClient.ReadValue(instancePath) overload. Symbol names are
// resolved against the names the server exposes, which in TwinCAT are
// typically fully-qualified instance paths (e.g. "MAIN.prog.var" or
// "GVL.counter"), so instance-path-style names work directly.
func (c *Client) ReadValueByName(name string) (any, error) {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return nil, err
	}
	return c.ReadValue(info)
}

// ReadValueAs reads the value of the given symbol and returns it as T — the
// Go counterpart of the C# AdsClient.ReadValue<T>(ISymbol) generic overload.
// It is a package-level function because Go only allows type parameters on
// functions (methods became generic-capable in Go 1.27), so the client is
// passed explicitly: ReadValueAs[uint32](c, info).
//
// T must be the Go type the symbol's data type decodes to (int16 for an INT
// symbol, uint32 for a UDINT, float32 for a REAL, bool for a BOOL, string
// for a STRING, ...); a mismatch between the decoded type and T is reported
// as an error rather than a panic.
func ReadValueAs[T any](c *Client, info *SymbolInfo) (T, error) {
	v, err := c.ReadValue(info)
	if err != nil {
		var zero T
		return zero, err
	}
	out, ok := v.(T)
	if !ok {
		var zero T
		return zero, fmt.Errorf("ads readvalue: symbol %q decodes to %T, want %T", info.Name, v, zero)
	}
	return out, nil
}

// ReadValueByNameAs resolves the symbol name with SymbolInfoByName and reads
// its value as T — the Go counterpart of the C# AdsClient.ReadValue<T>(String
// instancePath) overload. As with ReadValueByName, symbol names are resolved
// against the names the server exposes (TwinCAT uses fully-qualified instance
// paths such as "MAIN.prog.var"); T must be the Go type the symbol's data type
// decodes to, and a mismatch is reported as an error rather than a panic.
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
// its DataType — the write-side counterpart of ReadValue: ADST_STRING becomes
// the raw bytes plus a NUL terminator, ADST_WSTRING becomes UTF-16LE plus a
// NUL code unit (see symbol.EncodeString). The string is truncated to fit the
// symbol's size; the terminator always fits. Like ReadValue, a resolved info
// with an address is written in a single round trip; without one the
// handle-based name flow is used.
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

// WriteStringByName resolves the symbol name with SymbolInfoByName and writes
// a Go string to it, encoded and truncated like Client.WriteString.
func (c *Client) WriteStringByName(name, s string) error {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return err
	}
	return c.WriteString(info, s)
}

/* ===================== SYMBOL UPLOAD ===================== */

// UploadInfo is the symbol-table summary returned by ADSIGRP_SYM_UPLOADINFO
// (the official AdsSymbolUploadInfo record): how many symbols the server
// exposes, how many bytes their entries occupy in the upload blob.
type UploadInfo struct {
	SymbolCount uint32
	SymbolSize  uint32
}

// uploadChunkSize bounds a single ADSIGRP_SYM_UPLOAD read; tables larger
// than one chunk are downloaded in several offset-based reads. It is a
// variable (not a constant) so tests can exercise the chunked path.
var uploadChunkSize = uint32(ams.MaxPacketSize)

// SymbolUploadInfo queries the server's symbol-table summary with
// ADSIGRP_SYM_UPLOADINFO (0xF00C) — the first step of the official
// symbol-discovery flow that TwinCAT XAE and the TcXaeMgmt PowerShell module
// use to browse a server's symbols. The response is the version-1 record
// (symbol count + blob size, 8 bytes); official clients detect the record
// version from the response length, so servers must not append extra fields.
func (c *Client) SymbolUploadInfo() (*UploadInfo, error) {
	buf := make([]byte, 8)
	if err := c.Read(ads.IgrpSymUploadInfo, 0, buf); err != nil {
		return nil, err
	}
	return &UploadInfo{
		SymbolCount: binary.LittleEndian.Uint32(buf[0:4]),
		SymbolSize:  binary.LittleEndian.Uint32(buf[4:8]),
	}, nil
}

// UploadSymbols downloads the server's whole symbol table with
// ADSIGRP_SYM_UPLOAD (0xF00B) and parses it into symbol records — the
// counterpart of the official symbol enumeration (Get-TcSymbol). The blob is
// read through the read command's offset/length interface and chunked at
// uploadChunkSize, so tables larger than a single response work too. An
// empty table yields an empty (nil) slice and no error.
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
		if err := c.Read(ads.IgrpSymUpload, uint32(len(blob)), buf); err != nil {
			return nil, err
		}
		blob = append(blob, buf...)
	}

	syms, err := symbol.ParseEntries(blob)
	if err != nil {
		return nil, fmt.Errorf("ads %s: %w", op, err)
	}
	return syms, nil
}

// DownloadSymbols pushes a symbol table to the server with
// ADSIGRP_SYM_DOWNLOAD (0xF00A) — the reverse of UploadSymbols: the server
// registers every record like AddSymbol (replacing an entry of the same
// name), which is how a symbol table migrates between servers: upload it
// from one with UploadSymbols, download it into another with this method.
//
// The payload layout is a Go-stack convention, not an official one: the
// official stack exposes no symbol-download API (see symbol.BuildDownloadPayload),
// so this works between Go servers rather than with TwinCAT tooling. The
// whole table travels in one Write, so a table larger than a single ADS
// packet (ams.MaxPacketSize bytes) is rejected by the server; chunked
// downloads are not supported.
func (c *Client) DownloadSymbols(syms []SymbolInfo) error {
	return c.Write(ads.IgrpSymDownload, 0, symbol.BuildDownloadPayload(syms))
}

/* ===================== CACHED SYMBOLS ===================== */

// Symbol is a name-resolved symbol with a cached value handle — the Go
// counterpart of the C# ISymbol returned by CreateVariableInfo. Resolve it
// once with Client.NewSymbol and reuse it for repeated access: the handle is
// acquired on first use and cached, so every operation after the first costs
// a single round trip (ADSIGRP_SYM_VALBYHND) instead of the three-round-trip
// handle flow. Release the symbol when done to free the server-side handle.
//
// If the server invalidates the handle in the meantime (e.g. the symbol is
// removed), operations fail with an invalid-handle error; call Release and
// resolve a fresh Symbol with NewSymbol to recover.
type Symbol struct {
	c      *Client
	info   SymbolInfo
	handle uint32 // lazily acquired value handle; 0 = not yet

	mu sync.Mutex // guards handle
}

// NewSymbol resolves name with SymbolInfoByName and returns a cached Symbol
// for it. The value handle is not acquired yet — the first Read/Write/Value
// does that (and caches it).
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
	h, err := s.cachedHandle()
	if err != nil {
		return err
	}
	return s.c.ReadByHandle(h, buf)
}

// Write writes data to the symbol using the cached handle.
func (s *Symbol) Write(data []byte) error {
	h, err := s.cachedHandle()
	if err != nil {
		return err
	}
	return s.c.WriteByHandle(h, data)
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
	h, err := s.cachedHandle()
	if err != nil {
		return err
	}
	return s.c.ReadWriteByHandle(h, readBuf, writeData)
}

// Value reads the symbol's value and marshals it like Client.ReadValue:
// its Size bytes are read through the cached handle and decoded according
// to its DataType.
func (s *Symbol) Value() (any, error) {
	size := int(s.info.Size)
	if size == 0 {
		size = 1 // bit symbols report a size of 0
	}
	buf := make([]byte, size)
	if err := s.Read(buf); err != nil {
		return nil, err
	}
	return symbol.DecodeValue(s.info.DataType, buf), nil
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

// AddDeviceNotificationByName registers a device notification for a named
// symbol. It follows the official client flow (C#
// AddDeviceNotification(symbolPath, ...)): the name is resolved to a symbol
// handle with ADSIGRP_SYM_HNDBYNAME and the notification is registered on
// ADSIGRP_SYM_VALBYHND with that handle as index offset — official servers
// reject device notifications on a symbol's raw data area with 0x0701
// DeviceServiceNotSupported. The symbol handle is held until the returned
// notification handle is passed to DeleteDeviceNotification, which releases
// it.
func (c *Client) AddDeviceNotificationByName(name string, mode ads.AdsTransMode, maxDelay, cycleTime time.Duration, handler NotificationHandler) (uint32, error) {
	info, err := c.SymbolInfoByName(name)
	if err != nil {
		return 0, err
	}
	if info.Size == 0 {
		return 0, errors.New("ads client: add device notification: zero length")
	}
	symHandle, err := c.SymbolHandleByName(name)
	if err != nil {
		return 0, err
	}
	h, err := c.AddDeviceNotification(ads.IgrpSymValueByHandle, symHandle, info.Size, mode, maxDelay, cycleTime, handler)
	if err != nil {
		// Best-effort cleanup: the subscription did not take, so the
		// symbol handle has no use anymore.
		_ = c.ReleaseSymbolHandle(symHandle)
		return 0, err
	}

	c.notifMu.Lock()
	c.notifSyms[h] = symHandle
	c.notifMu.Unlock()
	return h, nil
}

// RegisterSymbolVersionChanged registers an on-change notification on
// ADSIGRP_SYM_VERSION (0xF008) — the watch official clients set up at connect
// — and invokes handler whenever the server's symbol table changes. The
// notification data is a single byte: the symbol-version counter (the C#
// AdsSymbolVersionChangedEventArgs.SymbolVersion counterpart). Unregister
// with DeleteDeviceNotification on the returned handle.
//
// Note: the official C# client drops the first version push after its
// instance starts (a counter guard in its notification dispatch), so
// interop checks must trigger at least two table changes for the event to
// fire. Go clients receive every push.
func (c *Client) RegisterSymbolVersionChanged(handler NotificationHandler) (uint32, error) {
	return c.AddDeviceNotification(ads.IgrpSymVersion, 0, 1,
		ads.AdsTransServerOnCha, 0, 0, handler)
}

// SubscribeAll registers a device notification for every symbol of the
// server's table — the "subscribe to everything" bulk helper: it enumerates
// the table with UploadSymbols and registers one on-change (or cyclic)
// notification per symbol, all dispatching to the same handler. It returns
// the notification handles; pass them to UnsubscribeAll to tear the whole
// set down.
//
// The registrations use the symbols' raw addresses from the upload (one round
// trip each), which the Go server serves through its read callbacks —
// official servers reject device notifications on a symbol's raw data area,
// so against those subscribe per symbol with AddDeviceNotificationByName
// (the handle-based flow). RPC method entries (the (0,0)-addressed
// ADST_BIGTYPE call entries) are skipped: notifications on them are
// unsupported. Bit symbols (size 0) register with length 1, the smallest
// meaningful sample. If any registration fails, everything registered so far
// is rolled back and the error is returned.
func (c *Client) SubscribeAll(mode ads.AdsTransMode, maxDelay, cycleTime time.Duration, handler NotificationHandler) ([]uint32, error) {
	syms, err := c.UploadSymbols()
	if err != nil {
		return nil, err
	}

	handles := make([]uint32, 0, len(syms))
	for _, sym := range syms {
		// RPC method entries: call entry points, not data locations —
		// the server does not support notifications on them.
		if sym.DataType == ads.DtBigType && sym.IndexGroup == 0 && sym.IndexOffset == 0 {
			continue
		}

		size := sym.Size
		if size == 0 {
			size = 1 // bit symbols: one byte is the smallest meaningful sample
		}
		h, err := c.AddDeviceNotification(sym.IndexGroup, sym.IndexOffset, size,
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

// UnsubscribeAll removes the notifications registered by SubscribeAll (or
// any other set of AddDeviceNotification handles). It deletes every handle
// and returns the first error encountered, having attempted all of them.
func (c *Client) UnsubscribeAll(handles []uint32) error {
	var firstErr error
	for _, h := range handles {
		if err := c.DeleteDeviceNotification(h); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
