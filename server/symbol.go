package server

import (
	"encoding/binary"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// Symbol describes a named symbol exposed by a SymbolicServer: it maps a
// name to an index group and index offset. Data access is delegated to the
// wrapped server's OnRead/OnWrite callbacks at that address — symbols are a
// naming layer over the raw address space, not a separate data store.
type Symbol = symbol.Symbol

// SymbolicServer is an ADS server with named symbol support. It wraps a
// normal *Server and adds the symbol index groups (ADSIGRP_SYM_HNDBYNAME,
// ADSIGRP_SYM_VALBYHND incl. Read/Write, ADSIGRP_SYM_RELEASEHND,
// ADSIGRP_SYM_INFOBYNAMEEX).
//
// Symbol data access is served by the OnReadSymbol/OnWriteSymbol/
// OnReadWriteSymbol callbacks when set; otherwise the wrapped server's
// OnRead/OnWrite serve it at the symbol's address. Non-symbol commands are
// delegated to the wrapped server. Use it exactly like a Server:
//
//	srv := server.NewSymbolicServer(25000, "My ADS Server")
//	srv.OnRead = func(...) { ... }
//	srv.AddSymbol(server.Symbol{Name: "MAIN.value", IndexGroup: 1000, ...})
//	srv.Start()
type SymbolicServer struct {
	*Server

	// OnReadSymbol, when set, serves reads of symbols accessed by handle
	// (ADSIGRP_SYM_VALBYHND). When nil, the wrapped server's OnRead serves
	// the symbol's address. It runs under the server lock, like OnRead.
	OnReadSymbol func(sym Symbol, buf []byte) ads.ErrorCode

	// OnWriteSymbol, when set, serves writes of symbols accessed by handle.
	// When nil, the wrapped server's OnWrite serves the symbol's address. It
	// runs under the server lock, like OnWrite.
	OnWriteSymbol func(sym Symbol, data []byte) ads.ErrorCode

	// OnReadWriteSymbol, when set, serves the Read/Write command on
	// ADSIGRP_SYM_VALBYHND — the command the C# TcAdsClient.ReadWrite
	// sends and PLC method calls (TcRpcEnable) use. When nil, the server
	// falls back to writing then reading. It runs under the server lock,
	// like OnWrite.
	OnReadWriteSymbol func(sym Symbol, readBuf, writeData []byte) ads.ErrorCode

	// OnStart, when set, is called by Start once the router connection is
	// up (the C# TcAdsService.OnInit counterpart). The symbol table is
	// global server state; prefer registering symbols before Start.
	OnStart func()

	// Symbol table and handle map, guarded by symMu.
	symMu            sync.Mutex
	symbols          map[string]*Symbol
	symHandles       map[uint32]*Symbol
	nextSymbolHandle uint32

	// dataTypes is the data type table served by
	// ADSIGRP_SYM_DT_UPLOAD (0xF00E); guarded by symMu.
	dataTypes []*symbol.DataTypeEntry

	// rpcHandlers maps an RPC-method symbol to its handler, registered by
	// AddRpcMethod under the "instance#method" name. rpcMu is a leaf lock:
	// writers take it under symMu; dispatch looks it up before taking the
	// server lock.
	rpcMu       sync.Mutex
	rpcHandlers map[*Symbol]RpcMethodHandler

	// handleNotifs maps a symbol handle to the device-notification handles
	// registered on it (AddDeviceNotification on ADSIGRP_SYM_VALBYHND, how
	// the official client subscribes to a symbol path). Guarded by symMu.
	// Releasing the handle tears those notifications down.
	handleNotifs map[uint32][]uint32

	// symVersion counts symbol-table changes; it backs the
	// ADSIGRP_SYM_VERSION (0xF008) read and the on-change watch official
	// clients register at connect. Accessed atomically: the notification
	// read path consults it under the server lock, where taking symMu could
	// deadlock against a concurrent table change.
	symVersion atomic.Uint32
}

// NewSymbolicServer creates a SymbolicServer on the given AMS port.
func NewSymbolicServer(port uint16, name string) *SymbolicServer {
	inner := NewServer(port, name)
	ss := &SymbolicServer{
		Server:       inner,
		symbols:      make(map[string]*Symbol),
		symHandles:   make(map[uint32]*Symbol),
		handleNotifs: make(map[uint32][]uint32),
		rpcHandlers:  make(map[*Symbol]RpcMethodHandler),
	}

	// Serve the synthetic symbol-version index group for the notification
	// sample read path, which packet-level interception cannot reach.
	inner.symRead = ss.handleSymbolVersionRead

	// Serve symbol-handle notification samples through OnReadSymbol, so a
	// server that only provides symbol callbacks still pushes; the attached
	// value serves the sample when no callback is set; without either the
	// raw OnRead serves the sample.
	inner.symNotifRead = func(sym Symbol, buf []byte) (ads.ErrorCode, bool) {
		if ss.OnReadSymbol != nil {
			return ss.OnReadSymbol(sym, buf), true
		}
		if sym.Value != nil {
			copy(buf, sym.Value)
			return ads.NoError, true
		}
		return ads.DeviceInvalidOffset, false
	}

	// Re-point the AMS connection's handler at the SymbolicServer, so
	// symbol commands are intercepted before reaching the plain server.
	inner.conn = ams.NewConnection(port, ss, inner.log)
	return ss
}

// Start starts the wrapped server, then invokes OnStart if set.
func (ss *SymbolicServer) Start() error {
	if err := ss.Server.Start(); err != nil {
		return err
	}
	if ss.OnStart != nil {
		ss.OnStart()
	}
	return nil
}

// HandlePacket intercepts symbol index groups and delegates everything else
// to the wrapped server.
func (ss *SymbolicServer) HandlePacket(amsPackage []byte) ([]byte, error) {
	if len(amsPackage) >= ams.HeaderSize {
		// Stack header: read-only during the synchronous dispatch.
		var header ams.Header
		if err := ams.DecodeInto(amsPackage, &header); err == nil {
			if resp, handled := ss.handleSymbolCommand(&header, amsPackage[ams.HeaderSize:]); handled {
				return resp, nil
			}
		}
	}
	return ss.Server.HandlePacket(amsPackage)
}

// handleSymbolCommand serves symbol index group commands and reports whether
// it handled the command; otherwise the caller delegates to the wrapped
// server.
func (ss *SymbolicServer) handleSymbolCommand(header *ams.Header, req []byte) ([]byte, bool) {
	switch header.CommandID {

	case ads.CmdRead:
		if len(req) >= 12 {
			switch binary.LittleEndian.Uint32(req[0:4]) {
			case uint32(ads.IndexGroupSymbolValueByHandle):
				// ADSIGRP_SYM_VALBYHND: indexOffset = handle, length = size.
				return ss.handleSymbolValueByRead(header,
					binary.LittleEndian.Uint32(req[4:8]),
					binary.LittleEndian.Uint32(req[8:12])), true
			case uint32(ads.IndexGroupSymbolUploadInfo):
				// ADSIGRP_SYM_UPLOADINFO: symbol-table summary.
				return ss.handleSymbolUploadInfo(header), true
			case uint32(ads.IndexGroupSymbolUploadInfo2):
				// ADSIGRP_SYM_UPLOADINFO2: the version-3 symbol/data
				// type upload summary.
				return ss.handleSymbolUploadInfo2(header), true
			case uint32(ads.IndexGroupSymbolDataTypeUpload):
				// ADSIGRP_SYM_DT_UPLOAD: the data type blob;
				// indexOffset is a byte offset into it, and the
				// 0x80000000 bit switches to entry resume (the
				// chunked upload path).
				return ss.handleSymbolDataTypeUpload(header,
					binary.LittleEndian.Uint32(req[4:8]),
					binary.LittleEndian.Uint32(req[8:12])), true
			case uint32(ads.IndexGroupSymbolUpload):
				// ADSIGRP_SYM_UPLOAD: symbol-table blob; indexOffset is a
				// byte offset into it, so clients may read in chunks.
				return ss.handleSymbolUpload(header,
					binary.LittleEndian.Uint32(req[4:8]),
					binary.LittleEndian.Uint32(req[8:12])), true
			case uint32(ads.IndexGroupSymbolVersion):
				// ADSIGRP_SYM_VERSION: the symbol-version counter (1 byte).
				return ss.handleSymbolVersion(header,
					binary.LittleEndian.Uint32(req[8:12])), true
			}
		}

	case ads.CmdWrite:
		if len(req) >= 12 {
			group := binary.LittleEndian.Uint32(req[0:4])
			length := binary.LittleEndian.Uint32(req[8:12])
			if uint64(length) <= uint64(len(req)-12) {
				switch group {
				case uint32(ads.IndexGroupSymbolReleaseHandle):
					// ADSIGRP_SYM_RELEASEHND: write data = handle.
					return ss.handleSymbolRelease(header, req[12:12+length]), true
				case uint32(ads.IndexGroupSymbolValueByHandle):
					// ADSIGRP_SYM_VALBYHND: indexOffset = handle.
					return ss.handleSymbolValueByWrite(header,
						binary.LittleEndian.Uint32(req[4:8]),
						req[12:12+length]), true
				case uint32(ads.IndexGroupSymbolDownload):
					// ADSIGRP_SYM_DOWNLOAD: write data = symbol-table
					// payload (see handleSymbolDownload).
					return ss.handleSymbolDownload(header, req[12:12+length], false), true
				}
			}
		}

	case ads.CmdReadWrite:
		if len(req) >= 16 {
			group := binary.LittleEndian.Uint32(req[0:4])
			writeLen := binary.LittleEndian.Uint32(req[12:16])
			if uint64(writeLen) <= uint64(len(req)-16) {
				writeData := req[16 : 16+writeLen]
				switch group {
				case uint32(ads.IndexGroupSymbolHandleByName):
					// ADSIGRP_SYM_HNDBYNAME: write data = NUL-terminated name.
					return ss.handleSymbolHandleByName(header, writeData), true
				case uint32(ads.IndexGroupSymbolInfoByNameEx):
					// ADSIGRP_SYM_INFOBYNAMEEX: write data = name.
					return ss.handleSymbolInfoByNameEx(header, writeData), true
				case uint32(ads.IndexGroupSymbolValueByHandle):
					// ADSIGRP_SYM_VALBYHND via Read/Write (indexOffset =
					// handle, req[8:12] = read length): the command the C#
					// ReadWrite and PLC method calls send.
					return ss.handleSymbolValueByReadWrite(header,
						binary.LittleEndian.Uint32(req[4:8]),
						binary.LittleEndian.Uint32(req[8:12]),
						writeData), true
				case uint32(ads.IndexGroupSymbolVersion):
					// ADSIGRP_SYM_VERSION via Read/Write: read-only group,
					// any write data is rejected.
					if writeLen > 0 {
						return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil), true
					}
					return ss.handleSymbolVersion(header,
						binary.LittleEndian.Uint32(req[8:12])), true
				case uint32(ads.IndexGroupSymbolDownload):
					// ADSIGRP_SYM_DOWNLOAD via Read/Write: the write data
					// carries the payload; the read response is empty.
					return ss.handleSymbolDownload(header, writeData, true), true
				case ads.IgrpSumRead:
					// ADSIGRP_SUMUP_READ: batch read, indexOffset = entry
					// count, write data = the entry header list.
					return ss.handleSumRead(header, binary.LittleEndian.Uint32(req[4:8]), writeData), true
				case ads.IgrpSumWrite:
					// ADSIGRP_SUMUP_WRITE: batch write, indexOffset =
					// entry count, write data = entry headers followed by
					// the concatenated entry data blocks.
					return ss.handleSumWrite(header, binary.LittleEndian.Uint32(req[4:8]), writeData), true
				case ads.IgrpSumReadWrite, ads.IgrpSumReadEx, ads.IgrpSumReadEx2,
					ads.IgrpSumAddNotification, ads.IgrpSumDelNotification:
					// Sum groups the Go stack does not implement (read/write
					// batches, extended reads, notification batches):
					// answering 0x0701 makes official clients fall back to
					// discrete sub-commands.
					return buildReadWriteResponse(header, ads.DeviceServiceNotSupported, nil), true
				}
			}
		}

	case ads.CmdAddNotification:
		// AddDeviceNotification on ADSIGRP_SYM_VALBYHND: the official
		// client subscribes to a symbol path via a variable handle; translate
		// the handle to the symbol's raw address.
		if len(req) >= 24 && binary.LittleEndian.Uint32(req[0:4]) == uint32(ads.IndexGroupSymbolValueByHandle) {
			return ss.handleNotificationBySymbolHandle(header, req), true
		}
	}

	return nil, false
}

/* ===================== SYMBOL COMMAND RESPONSES ===================== */

func (ss *SymbolicServer) handleSymbolHandleByName(header *ams.Header, writeData []byte) []byte {
	name := symbol.NameFromRequest(writeData)

	handle, ok := ss.acquireHandle(name)
	if !ok {
		ss.log.Warn("symbol not found", "name", name)
		return buildReadWriteResponse(header, ads.DeviceSymbolNotFound, nil)
	}

	var data [4]byte
	binary.LittleEndian.PutUint32(data[:], handle)
	return buildReadWriteResponse(header, ads.NoError, data[:])
}

func (ss *SymbolicServer) handleSymbolInfoByNameEx(header *ams.Header, writeData []byte) []byte {
	name := symbol.NameFromRequest(writeData)

	ss.symMu.Lock()
	sym, ok := ss.symbols[name]
	ss.symMu.Unlock()

	if !ok {
		ss.log.Warn("symbol not found", "name", name)
		return buildReadWriteResponse(header, ads.DeviceSymbolNotFound, nil)
	}

	return buildReadWriteResponse(header, ads.NoError, symbol.BuildEntry(sym))
}

// handleSymbolUploadInfo implements ADSIGRP_SYM_UPLOADINFO (0xF00C): the
// version-1 AdsSymbolUploadInfo record — the symbol count (4 bytes) and the
// symbol blob size (4 bytes).
func (ss *SymbolicServer) handleSymbolUploadInfo(header *ams.Header) []byte {
	syms := ss.Symbols()
	blob := symbol.BuildEntries(syms)

	// Version 1 layout: symbol count (4) + blob size (4). Official clients
	// detect the version from the response length, so an unusual size makes
	// them fail instead of reading the table.
	var data [8]byte
	binary.LittleEndian.PutUint32(data[0:4], uint32(len(syms)))
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(blob)))
	return buildReadResponse(header, ads.NoError, data[:])
}

// handleSymbolUpload implements ADSIGRP_SYM_UPLOAD (0xF00B): the symbol
// table as a blob of AdsSymbolEntry records, sorted by name. indexOffset is a
// byte offset into the blob; a read past the end returns the remaining bytes
// (short read).
func (ss *SymbolicServer) handleSymbolUpload(header *ams.Header, offset, length uint32) []byte {
	if length > ams.MaxPacketSize {
		return buildReadResponse(header, ads.DeviceInvalidSize, nil)
	}

	blob := symbol.BuildEntries(ss.Symbols())
	if uint64(offset) > uint64(len(blob)) {
		return buildReadResponse(header, ads.DeviceInvalidOffset, nil)
	}

	end := uint64(offset) + uint64(length)
	if end > uint64(len(blob)) {
		end = uint64(len(blob))
	}
	return buildReadResponse(header, ads.NoError, blob[int(offset):int(end)])
}

// handleSymbolUploadInfo2 implements ADSIGRP_SYM_UPLOADINFO2 (0xF00F): the
// version-3 AdsSymbolUploadInfo record — the symbol and data type counts with
// their blob sizes, the dynamic-symbol counters (all zero: this server has
// none), the string encoding and the upload flags. Official clients detect
// the record version from the response length (64 bytes = version 3) and
// read the data type blob it advertises.
func (ss *SymbolicServer) handleSymbolUploadInfo2(header *ams.Header) []byte {
	syms := ss.Symbols()
	symBlob := symbol.BuildEntries(syms)
	dataTypes := ss.DataTypes()
	dtBlob := symbol.BuildDataTypeEntries(dataTypes)

	var data [64]byte
	binary.LittleEndian.PutUint32(data[0:4], uint32(len(syms)))
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(symBlob)))
	binary.LittleEndian.PutUint32(data[8:12], uint32(len(dataTypes)))
	binary.LittleEndian.PutUint32(data[12:16], uint32(len(dtBlob)))
	// Offsets 16..28 stay zero: no dynamic symbols.
	// Offset 28: the encoding code page — 0, the symbol names are UTF-8
	// (advertised in the flags below).
	// Offset 32: the upload flags.
	flags := uint32(ads.UploadInfoFlagUtf8StringData)
	if strconv.IntSize == 64 {
		flags |= ads.UploadInfoFlagIs64BitPlatform
	}
	binary.LittleEndian.PutUint32(data[32:36], flags)
	// Offsets 36..64: the reserved words stay zero.
	return buildReadResponse(header, ads.NoError, data[:])
}

// handleSymbolDataTypeUpload implements ADSIGRP_SYM_DT_UPLOAD (0xF00E): the
// data type stream — the encoded entries of the registered data types.
// indexOffset is a byte offset into the blob; a read past the end returns the
// remaining bytes (short read). The 0x80000000 bit switches the offset to an
// entry count — the resume point of the chunked upload: the read starts after
// that many entries, how official clients walk a blob too large for one
// packet.
func (ss *SymbolicServer) handleSymbolDataTypeUpload(header *ams.Header, offset, length uint32) []byte {
	if length > ams.MaxPacketSize {
		return buildReadResponse(header, ads.DeviceInvalidSize, nil)
	}

	blob := symbol.BuildDataTypeEntries(ss.DataTypes())

	var start int
	if offset&0x80000000 != 0 {
		// Entry resume: skip the entries already delivered.
		off, ok := symbol.StreamOffsetAfterEntries(blob, offset&0x7FFFFFFF)
		if !ok {
			return buildReadResponse(header, ads.DeviceInvalidOffset, nil)
		}
		start = off
	} else if uint64(offset) > uint64(len(blob)) {
		return buildReadResponse(header, ads.DeviceInvalidOffset, nil)
	} else {
		start = int(offset)
	}

	end := start + int(length)
	if end > len(blob) || end < start {
		end = len(blob)
	}
	return buildReadResponse(header, ads.NoError, blob[start:end])
}

// handleSymbolDownload implements ADSIGRP_SYM_DOWNLOAD (0xF00A): it fills
// the symbol table from a write payload mirroring the upload wire format (see
// symbol.BuildDownloadPayload — a Go-stack convention, not an official one).
// Every record is registered like AddSymbol, replacing an entry of the same
// name, so a table can migrate between servers. The download is applied
// atomically: a rejected payload leaves the table untouched. Replacing an
// entry releases its outstanding symbol handles and tears down the device
// notifications registered on them, like RemoveSymbol.
func (ss *SymbolicServer) handleSymbolDownload(header *ams.Header, writeData []byte, readWrite bool) []byte {
	syms, err := symbol.ParseDownloadPayload(writeData)
	if err != nil {
		ss.log.Warn("symbol download rejected", "error", err)
		return downloadResponse(header, ads.DeviceInvalidData, readWrite)
	}

	ss.symMu.Lock()
	var freed []uint32
	for _, sym := range syms {
		if old, ok := ss.symbols[sym.Name]; ok {
			// A replaced entry loses its RPC handler and outstanding
			// handles. rpcMu is taken under symMu here, the writers' order.
			ss.rpcMu.Lock()
			delete(ss.rpcHandlers, old)
			ss.rpcMu.Unlock()
			for h, s := range ss.symHandles {
				if s == old {
					delete(ss.symHandles, h)
					freed = append(freed, h)
				}
			}
		}
		// Go 1.22+ loop semantics: &sym is a distinct record per entry.
		ss.symbols[sym.Name] = &sym
	}
	ss.symMu.Unlock()

	ss.bumpSymbolVersion()
	for _, h := range freed {
		ss.deleteHandleNotifications(h)
	}

	return downloadResponse(header, ads.NoError, readWrite)
}

// downloadResponse builds the empty response of a symbol download.
func downloadResponse(header *ams.Header, code ads.ErrorCode, readWrite bool) []byte {
	if readWrite {
		return buildReadWriteResponse(header, code, nil)
	}
	return buildWriteResponse(header, code)
}

func (ss *SymbolicServer) handleSymbolValueByRead(header *ams.Header, handle, length uint32) []byte {
	sym, ok := ss.lookupHandle(handle)
	if !ok {
		return buildReadResponse(header, ads.DeviceInvalidOffset, nil)
	}
	if length > ams.MaxPacketSize {
		return buildReadResponse(header, ads.DeviceInvalidSize, nil)
	}

	// The response buffer doubles as the read target.
	out := respBuffer(8 + int(length))
	p := beginFrame(out, header, ads.CmdRead, 8+int(length))
	data := p[8:]

	// An RPC method read (no write data) is a call with empty in-parameters;
	// the handler fills the response buffer with the out data.
	rpc := ss.rpcHandlerFor(sym)

	ss.mu.RLock()
	var err ads.ErrorCode
	switch {
	case rpc != nil:
		err = rpc(data, nil)
	case ss.OnReadSymbol != nil:
		err = ss.OnReadSymbol(*sym, data)
	case sym.Value != nil:
		// The attached value serves the read; a request longer than the
		// value is zero-padded (the frame builder cleared the buffer).
		copy(data, sym.Value)
		err = ads.NoError
	case ss.OnRead != nil:
		err = ss.OnRead(sym.IndexGroup, sym.IndexOffset, data)
	default:
		err = ads.DeviceInvalidOffset
	}
	ss.mu.RUnlock()

	binary.LittleEndian.PutUint32(p[0:4], uint32(err))
	binary.LittleEndian.PutUint32(p[4:8], uint32(length))

	return out
}

func (ss *SymbolicServer) handleSymbolValueByWrite(header *ams.Header, handle uint32, data []byte) []byte {
	sym, ok := ss.lookupHandle(handle)
	if !ok {
		return buildWriteResponse(header, ads.DeviceInvalidOffset)
	}

	// A plain write to an RPC method is a call with no out buffer to fill;
	// the handler sees the write data and a nil response buffer.
	rpc := ss.rpcHandlerFor(sym)

	ss.mu.Lock()
	var err ads.ErrorCode
	switch {
	case rpc != nil:
		err = rpc(nil, data)
	case ss.OnWriteSymbol != nil:
		err = ss.OnWriteSymbol(*sym, data)
	case sym.Value != nil:
		// The write lands in the attached value's backing array — visible
		// to whoever owns it. A write larger than the value has nowhere to
		// go and is rejected.
		if len(data) > len(sym.Value) {
			err = ads.DeviceInvalidData
		} else {
			copy(sym.Value, data)
			err = ads.NoError
		}
	case ss.OnWrite != nil:
		err = ss.OnWrite(sym.IndexGroup, sym.IndexOffset, data)
	default:
		err = ads.DeviceInvalidOffset
	}
	ss.mu.Unlock()

	// Fire on-change device notifications monitoring the symbol's address.
	if err == ads.NoError {
		ss.checkNotifications(sym.IndexGroup, sym.IndexOffset)
	}

	return buildWriteResponse(header, err)
}

// handleSymbolValueByReadWrite serves a Read/Write command on
// ADSIGRP_SYM_VALBYHND: it writes writeData and reads the result into readLen
// bytes. This is the command the C# ReadWrite sends and PLC method calls
// use; an RPC method registered via AddRpcMethod is served here.
func (ss *SymbolicServer) handleSymbolValueByReadWrite(header *ams.Header, handle, readLen uint32, writeData []byte) []byte {
	sym, ok := ss.lookupHandle(handle)
	if !ok {
		return buildReadWriteResponse(header, ads.DeviceInvalidOffset, nil)
	}
	if readLen > ams.MaxPacketSize {
		return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
	}

	// The response buffer doubles as the read target.
	out := respBuffer(8 + int(readLen))
	p := beginFrame(out, header, ads.CmdReadWrite, 8+int(readLen))
	readBuf := p[8:]

	// Per-symbol RPC handlers take precedence over the global hooks.
	rpc := ss.rpcHandlerFor(sym)

	ss.mu.Lock()
	var err ads.ErrorCode
	switch {
	case rpc != nil:
		err = rpc(readBuf, writeData)
	case ss.OnReadWriteSymbol != nil:
		err = ss.OnReadWriteSymbol(*sym, readBuf, writeData)
	default:
		// Fallback: write first (when there is data to write), then read.
		if len(writeData) > 0 {
			switch {
			case ss.OnWriteSymbol != nil:
				err = ss.OnWriteSymbol(*sym, writeData)
			case sym.Value != nil:
				if len(writeData) > len(sym.Value) {
					err = ads.DeviceInvalidData
				} else {
					copy(sym.Value, writeData)
					err = ads.NoError
				}
			case ss.OnWrite != nil:
				err = ss.OnWrite(sym.IndexGroup, sym.IndexOffset, writeData)
			default:
				err = ads.DeviceInvalidOffset
			}
		}
		if err == ads.NoError {
			switch {
			case ss.OnReadSymbol != nil:
				err = ss.OnReadSymbol(*sym, readBuf)
			case sym.Value != nil:
				copy(readBuf, sym.Value)
				err = ads.NoError
			case ss.OnRead != nil:
				err = ss.OnRead(sym.IndexGroup, sym.IndexOffset, readBuf)
			default:
				err = ads.DeviceInvalidOffset
			}
		}
	}
	ss.mu.Unlock()

	// Fire on-change device notifications monitoring the symbol's address.
	if err == ads.NoError && len(writeData) > 0 {
		ss.checkNotifications(sym.IndexGroup, sym.IndexOffset)
	}

	binary.LittleEndian.PutUint32(p[0:4], uint32(err))
	binary.LittleEndian.PutUint32(p[4:8], uint32(readLen))

	return out
}

func (ss *SymbolicServer) handleSymbolRelease(header *ams.Header, data []byte) []byte {
	if len(data) < 4 {
		return buildWriteResponse(header, ads.DeviceInvalidSize)
	}
	symHandle := binary.LittleEndian.Uint32(data[0:4])
	ss.releaseHandle(symHandle)
	ss.deleteHandleNotifications(symHandle)
	return buildWriteResponse(header, ads.NoError)
}

// handleNotificationBySymbolHandle serves AddDeviceNotification on
// ADSIGRP_SYM_VALBYHND (specifications/undocumented_specs.md §5.2): it registers on the symbol's
// raw address and remembers the mapping so releasing the handle tears the
// notification down, like the official servers.
func (ss *SymbolicServer) handleNotificationBySymbolHandle(header *ams.Header, req []byte) []byte {
	symHandle := binary.LittleEndian.Uint32(req[4:8])

	sym, ok := ss.lookupHandle(symHandle)
	if !ok {
		ss.log.Warn("device notification on unknown symbol handle", "handle", symHandle)
		return buildAddNotificationResponse(header, ads.DeviceSymbolNotFound, 0)
	}

	// Register on the symbol's raw address with the symbol attached, so
	// sample reads go through OnReadSymbol when it is set.
	length := binary.LittleEndian.Uint32(req[8:12])
	transMode := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16]))
	cycleMS := binary.LittleEndian.Uint32(req[20:24]) / 10000

	n, code := ss.registerNotification(header, sym, sym.IndexGroup, sym.IndexOffset, length, transMode, cycleMS)
	if code != ads.NoError {
		return buildAddNotificationResponse(header, code, 0)
	}

	// Remember the mapping so releasing the handle tears the notification
	// down (deleteHandleNotifications).
	ss.symMu.Lock()
	ss.handleNotifs[symHandle] = append(ss.handleNotifs[symHandle], n.handle)
	ss.symMu.Unlock()

	return buildAddNotificationResponse(header, ads.NoError, n.handle)
}

// deleteHandleNotifications removes the device notifications registered on a
// symbol handle: official servers stop pushing once a handle is invalid.
func (ss *SymbolicServer) deleteHandleNotifications(symHandle uint32) {
	ss.symMu.Lock()
	notifHandles := ss.handleNotifs[symHandle]
	delete(ss.handleNotifs, symHandle)
	ss.symMu.Unlock()

	for _, h := range notifHandles {
		ss.Server.deleteNotification(h)
	}
}

/* ===================== SYMBOL VERSION WATCH ===================== */

// handleSymbolVersionRead is the symRead hook of the wrapped server: it
// serves reads of the synthetic ADSIGRP_SYM_VERSION group from the
// notification sample read path, which packet-level interception cannot
// reach. Official clients register an on-change watch on this group at
// connect.
func (ss *SymbolicServer) handleSymbolVersionRead(group, offset uint32, buf []byte) (ads.ErrorCode, bool) {
	if group != uint32(ads.IndexGroupSymbolVersion) || offset != 0 || len(buf) == 0 {
		return 0, false
	}
	buf[0] = byte(ss.symVersion.Load())
	return ads.NoError, true
}

// handleSymbolVersion answers a Read of ADSIGRP_SYM_VERSION: the
// symbol-version counter as a single byte, zero-padded.
func (ss *SymbolicServer) handleSymbolVersion(header *ams.Header, length uint32) []byte {
	if length == 0 || length > ams.MaxPacketSize {
		return buildReadResponse(header, ads.DeviceInvalidSize, nil)
	}
	out := respBuffer(8 + int(length))
	p := beginFrame(out, header, ads.CmdRead, 8+int(length))
	binary.LittleEndian.PutUint32(p[0:4], uint32(ads.NoError))
	binary.LittleEndian.PutUint32(p[4:8], uint32(length))
	p[8] = byte(ss.symVersion.Load())
	// The rest stays zero: zero-padded.
	return out
}

// bumpSymbolVersion increments the symbol-version counter and fires the
// on-change notifications registered on it. It runs without symMu held: the
// counter is atomic, so it cannot deadlock against a concurrent table change.
func (ss *SymbolicServer) bumpSymbolVersion() {
	ss.symVersion.Add(1)
	ss.Server.checkNotifications(uint32(ads.IndexGroupSymbolVersion), 0)
}

/* ===================== SYMBOL TABLE ===================== */

// Symbols returns a snapshot of all registered symbols, sorted by name. The
// entries are copies, safe to iterate while the table mutates.
func (ss *SymbolicServer) Symbols() []Symbol {
	ss.symMu.Lock()
	defer ss.symMu.Unlock()

	list := make([]Symbol, 0, len(ss.symbols))
	for _, sym := range ss.symbols {
		list = append(list, *sym)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// AddSymbol registers (or replaces, by name) a named symbol and bumps the
// symbol version.
func (ss *SymbolicServer) AddSymbol(sym Symbol) {
	ss.symMu.Lock()
	ss.symbols[sym.Name] = &sym
	ss.symMu.Unlock()

	ss.bumpSymbolVersion()
}

// DataTypes returns a snapshot of the registered data types, in registration
// order.
func (ss *SymbolicServer) DataTypes() []*symbol.DataTypeEntry {
	ss.symMu.Lock()
	defer ss.symMu.Unlock()

	return append([]*symbol.DataTypeEntry(nil), ss.dataTypes...)
}

// AddDataType registers a data type entry, served by
// ADSIGRP_SYM_DT_UPLOAD (0xF00E) and advertised by
// ADSIGRP_SYM_UPLOADINFO2 (0xF00F). Registering an entry replaces an earlier
// one with the same name, so re-uploading the same table stays idempotent.
func (ss *SymbolicServer) AddDataType(entry *symbol.DataTypeEntry) {
	if entry == nil {
		return
	}

	ss.symMu.Lock()
	for i, existing := range ss.dataTypes {
		if existing.EntryName == entry.EntryName {
			ss.dataTypes[i] = entry
			ss.symMu.Unlock()
			return
		}
	}
	ss.dataTypes = append(ss.dataTypes, entry)
	ss.symMu.Unlock()
}

// RpcMethodHandler serves an RPC (PLC method) call, addressed by its access
// path ("instance#method") through a Read/Write command on the method's value
// handle — how the official C# client's InvokeRpcMethod reaches a TcRpcEnable
// method. Fill readBuf with the response (marshalled out-parameters plus
// return value); it is nil for a plain write. writeData carries the request
// (marshalled in-parameters), empty for a plain read. Return an ErrorCode to
// fail the call. Both ends define the parameter layout; this module has no
// type system.
//
// For properties ("__get"/"__set", see AddRpcMethod): empty writeData is a
// get — fill readBuf with the value; non-empty writeData is a set — consume
// the value and fill readBuf with the new value if it reads back.
type RpcMethodHandler func(readBuf, writeData []byte) ads.ErrorCode

// AddRpcMethod registers an RPC method under the official access path
// "<instancePath>#<methodName>". It is handled exactly like a symbol call:
// the name resolves through ADSIGRP_SYM_HNDBYNAME, and the Read/Write command
// on ADSIGRP_SYM_VALBYHND is served by handler. The method appears in symbol
// uploads with DataType ADST_BIGTYPE and no raw address. Device notifications
// on it are not supported.
//
// Properties follow the official RpcInvokeParser convention: a "__get"/"__set"
// prefix (case-insensitive) registers "<instancePath>#<Name>" with the prefix
// stripped. Get and set share the one path and are told apart by the write
// data: empty is a get, non-empty is a set.
func (ss *SymbolicServer) AddRpcMethod(instancePath, methodName string, handler RpcMethodHandler) {
	accessName := rpcAccessName(methodName)
	sym := Symbol{
		Name:     instancePath + "#" + accessName,
		DataType: ads.DtBigType,
		Type:     "RPC",
		Comment:  "RPC method " + methodName,
	}

	ss.symMu.Lock()
	ss.symbols[sym.Name] = &sym
	ss.rpcMu.Lock()
	ss.rpcHandlers[&sym] = handler
	ss.rpcMu.Unlock()
	ss.symMu.Unlock()

	ss.bumpSymbolVersion()
}

// rpcAccessName strips the official "__get"/"__set" property prefix
// (case-insensitive) from the access path: "__getSetpoint" addresses
// "instance#Setpoint".
func rpcAccessName(methodName string) string {
	if len(methodName) >= 5 {
		prefix := methodName[:5]
		if strings.EqualFold(prefix, "__get") || strings.EqualFold(prefix, "__set") {
			return methodName[5:]
		}
	}
	return methodName
}

// rpcHandlerFor returns the RPC handler registered for a symbol, or nil.
// rpcMu is a leaf lock. This code takes it alone; the table writers take it
// under symMu. So it cannot deadlock against the server lock.
func (ss *SymbolicServer) rpcHandlerFor(sym *Symbol) RpcMethodHandler {
	ss.rpcMu.Lock()
	defer ss.rpcMu.Unlock()
	return ss.rpcHandlers[sym]
}

// RemoveSymbol deletes the symbol with the given name, releases its
// outstanding handles, and tears down the device notifications registered on
// them. It reports whether the symbol existed.
func (ss *SymbolicServer) RemoveSymbol(name string) bool {
	ss.symMu.Lock()
	sym, ok := ss.symbols[name]
	if !ok {
		ss.symMu.Unlock()
		return false
	}
	delete(ss.symbols, name)
	ss.rpcMu.Lock()
	delete(ss.rpcHandlers, sym)
	ss.rpcMu.Unlock()
	var freed []uint32
	for h, s := range ss.symHandles {
		if s == sym {
			delete(ss.symHandles, h)
			freed = append(freed, h)
		}
	}
	ss.symMu.Unlock()

	ss.bumpSymbolVersion()
	for _, h := range freed {
		ss.deleteHandleNotifications(h)
	}
	return true
}

// ClearSymbols removes all symbols, releases their handles, and tears down
// the device notifications registered on them.
func (ss *SymbolicServer) ClearSymbols() {
	ss.symMu.Lock()
	freed := make([]uint32, 0, len(ss.symHandles))
	for h := range ss.symHandles {
		freed = append(freed, h)
	}
	ss.symbols = make(map[string]*Symbol)
	ss.symHandles = make(map[uint32]*Symbol)
	ss.rpcMu.Lock()
	ss.rpcHandlers = make(map[*Symbol]RpcMethodHandler)
	ss.rpcMu.Unlock()
	ss.symMu.Unlock()

	ss.bumpSymbolVersion()
	for _, h := range freed {
		ss.deleteHandleNotifications(h)
	}
}

// acquireHandle resolves a symbol name to a freshly assigned handle. Each
// call hands out a new handle; the caller releases it via
// ADSIGRP_SYM_RELEASEHND.
func (ss *SymbolicServer) acquireHandle(name string) (uint32, bool) {
	ss.symMu.Lock()
	defer ss.symMu.Unlock()

	sym, ok := ss.symbols[name]
	if !ok {
		return 0, false
	}
	ss.nextSymbolHandle++
	h := ss.nextSymbolHandle
	ss.symHandles[h] = sym
	return h, true
}

// lookupHandle resolves a handle to its symbol.
func (ss *SymbolicServer) lookupHandle(handle uint32) (*Symbol, bool) {
	ss.symMu.Lock()
	defer ss.symMu.Unlock()
	sym, ok := ss.symHandles[handle]
	return sym, ok
}

// releaseHandle frees a handle. Releasing an unknown handle is a no-op.
func (ss *SymbolicServer) releaseHandle(handle uint32) {
	ss.symMu.Lock()
	defer ss.symMu.Unlock()
	delete(ss.symHandles, handle)
}
