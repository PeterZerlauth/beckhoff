package server

import (
	"encoding/binary"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// Symbol describes a named symbol exposed by a SymbolicServer through the
// ADS symbol index groups (ADSIGRP_SYM_*). It is the shared symbol metadata
// record of the symbol package (symbol.Symbol); a symbol maps a name to an
// index group / index offset, and the actual data access is delegated to the
// wrapped server's OnRead / OnWrite callbacks at that address, so symbols are
// a naming and metadata layer over the raw index-group address space rather
// than a separate data store.
type Symbol = symbol.Symbol

// SymbolicServer is an ADS server with named symbol support. It wraps a
// normal *Server (composition by embedding) and adds the ADS symbol index
// groups (ADSIGRP_SYM_HNDBYNAME, ADSIGRP_SYM_VALBYHND — including its
// Read/Write variant — ADSIGRP_SYM_RELEASEHND and ADSIGRP_SYM_INFOBYNAMEEX).
//
// Data access for symbols is served by the OnReadSymbol / OnWriteSymbol /
// OnReadWriteSymbol callbacks when set, otherwise by the wrapped server's
// OnRead / OnWrite callbacks at the symbol's index group/offset. Every
// non-symbol command is delegated to the wrapped server's HandlePacket — so
// the plain server behaviour (state, device info, write control, device
// notifications) is unchanged. Use it exactly like a Server:
//
//	srv := server.NewSymbolicServer(25000, "My ADS Server")
//	srv.OnRead = func(...) { ... }
//	srv.AddSymbol(server.Symbol{Name: "MAIN.value", IndexGroup: 1000, ...})
//	srv.Start()
type SymbolicServer struct {
	*Server

	// OnReadSymbol, when set, serves reads of symbols accessed by handle
	// (ADSIGRP_SYM_VALBYHND): it receives the symbol and the buffer to fill.
	// When nil, symbol reads fall back to the wrapped server's OnRead at the
	// symbol's IndexGroup/IndexOffset. It runs under the server lock, like
	// OnRead.
	OnReadSymbol func(sym Symbol, buf []byte) ads.ErrorCode

	// OnWriteSymbol, when set, serves writes of symbols accessed by handle.
	// When nil, symbol writes fall back to the wrapped server's OnWrite at the
	// symbol's IndexGroup/IndexOffset. It runs under the server lock, like
	// OnWrite.
	OnWriteSymbol func(sym Symbol, data []byte) ads.ErrorCode

	// OnReadWriteSymbol, when set, serves read-write access to a symbol: the
	// Read/Write command on ADSIGRP_SYM_VALBYHND (indexOffset = handle) — the
	// command the C# TcAdsClient.ReadWrite(variableHandle, ...) sends and that
	// PLC method calls (TcRpcEnable) use. It receives the symbol, the buffer
	// to fill with the read result and the data to write. When nil, the server
	// falls back to writing (OnWriteSymbol/OnWrite) and then reading
	// (OnReadSymbol/OnRead). It runs under the server lock, like OnWrite.
	OnReadWriteSymbol func(sym Symbol, readBuf, writeData []byte) ads.ErrorCode

	// OnStart, when set, is called by Start once the router connection is up.
	// It mirrors the OnInit/OnConnected lifecycle hook of the C#
	// TcAdsService. Note that the symbol table is global server state, not
	// per-connection state: symbols registered here — or earlier via
	// AddSymbol — are visible to every client. Prefer registering symbols
	// with AddSymbol before Start; use OnStart only for setup that must run
	// after the server is connected.
	OnStart func()

	// Symbol table and handle map, guarded by symMu. Handles are assigned
	// incrementally by acquireHandle and freed by releaseHandle.
	symMu            sync.Mutex
	symbols          map[string]*Symbol
	symHandles       map[uint32]*Symbol
	nextSymbolHandle uint32

	// rpcHandlers maps an RPC-method symbol (registered by AddRpcMethod
	// under its "instance#method" name) to its handler. Guarded by rpcMu,
	// which is always a leaf lock: writers take it under symMu, dispatch
	// looks it up before taking the server lock.
	rpcMu       sync.Mutex
	rpcHandlers map[*Symbol]RpcMethodHandler

	// handleNotifs maps a symbol handle to the device-notification handles
	// registered on it (AddDeviceNotification on ADSIGRP_SYM_VALBYHND — how
	// the official client subscribes to a symbol path), guarded by symMu.
	// Releasing the symbol handle tears those notifications down.
	handleNotifs map[uint32][]uint32

	// symVersion counts symbol-table changes (AddSymbol, RemoveSymbol,
	// ClearSymbols). It backs the ADSIGRP_SYM_VERSION (0xF008) read and the
	// on-change watch official clients register on that group at connect
	// (the C# RegisterSymbolVersionChanged counterpart); the low byte is
	// the wire value. Accessed atomically: the notification read path
	// consults it under the server lock, and taking symMu there could
	// deadlock against a concurrent table change.
	symVersion atomic.Uint32
}

// NewSymbolicServer creates a SymbolicServer on the given AMS port. It is a
// drop-in replacement for NewServer with the addition of name-based symbol
// access.
func NewSymbolicServer(port uint16, name string) *SymbolicServer {
	inner := NewServer(port, name)
	ss := &SymbolicServer{
		Server:       inner,
		symbols:      make(map[string]*Symbol),
		symHandles:   make(map[uint32]*Symbol),
		handleNotifs: make(map[uint32][]uint32),
		rpcHandlers:  make(map[*Symbol]RpcMethodHandler),
	}

	// Serve the synthetic symbol-version index group (ADSIGRP_SYM_VERSION)
	// for the notification sample read path, which packet-level
	// interception cannot reach.
	inner.symRead = ss.handleSymbolVersionRead

	// Serve symbol-handle notification samples (AddDeviceNotification on
	// ADSIGRP_SYM_VALBYHND) through OnReadSymbol: a server that only
	// provides symbol callbacks still pushes. When OnReadSymbol is unset
	// the hook declines and the raw OnRead at the symbol's address serves
	// the sample instead (see Server.readSample).
	inner.symNotifRead = func(sym Symbol, buf []byte) (ads.ErrorCode, bool) {
		if ss.OnReadSymbol != nil {
			return ss.OnReadSymbol(sym, buf), true
		}
		return ads.DeviceInvalidOffset, false
	}

	// Re-point the AMS connection's handler at the SymbolicServer so symbol
	// commands are intercepted before reaching the plain server. The
	// connection NewServer created is inert (never started) and is dropped.
	// The router-note channel is re-wired on the new connection: the
	// disconnect notes must reach handleRouterNote (lifecycle hook +
	// notification reaping) like on a plain server.
	inner.conn = ams.NewConnection(port, ss, inner.log)
	inner.conn.SetNoteHandler(inner.handleRouterNote)
	return ss
}

// Start starts the wrapped server and, when OnStart is set, invokes it once
// the router connection is up (the Go counterpart of the C#
// TcAdsService.OnInit/OnConnected hook). If the start fails, the hook is not
// called.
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
// to the wrapped normal server.
func (ss *SymbolicServer) HandlePacket(amsPackage []byte) ([]byte, error) {
	if len(amsPackage) >= ams.HeaderSize {
		// Stack header, as in Server.HandlePacket: read-only during the
		// synchronous symbol command dispatch.
		var header ams.Header
		if err := ams.DecodeInto(amsPackage, &header); err == nil {
			if resp, handled := ss.handleSymbolCommand(&header, amsPackage[ams.HeaderSize:]); handled {
				return resp, nil
			}
		}
	}
	return ss.Server.HandlePacket(amsPackage)
}

// handleSymbolCommand checks whether the command addresses a symbol index
// group and, if so, produces the response. It reports whether the command
// was handled as a symbol command; otherwise the caller delegates to the
// wrapped server.
func (ss *SymbolicServer) handleSymbolCommand(header *ams.Header, req []byte) ([]byte, bool) {
	switch header.CommandID {

	case ads.CmdRead:
		if len(req) >= 12 {
			switch binary.LittleEndian.Uint32(req[0:4]) {
			case ads.IgrpSymValueByHandle:
				// ADSIGRP_SYM_VALBYHND: indexOffset = handle, length = size.
				return ss.handleSymbolValueByRead(header,
					binary.LittleEndian.Uint32(req[4:8]),
					binary.LittleEndian.Uint32(req[8:12])), true
			case ads.IgrpSymUploadInfo:
				// ADSIGRP_SYM_UPLOADINFO: symbol-table summary.
				return ss.handleSymbolUploadInfo(header), true
			case ads.IgrpSymUploadInfo2:
				// ADSIGRP_SYM_UPLOADINFO2 (the 2nd-version symbol upload
				// info carrying string-encoding metadata): not implemented
				// — reject with the code official clients' ReadWithFallback
				// treats as "fall back to version 1" (ADSIGRP_SYM_UPLOADINFO
				// above), which this server serves. Answering with anything
				// else (e.g. DeviceInvalidOffset from the raw read path)
				// would abort the official clients' CreateVariableHandle
				// instead of letting it fall back.
				return buildReadResponse(header, ads.DeviceServiceNotSupported, nil), true
			case ads.IgrpSymUpload:
				// ADSIGRP_SYM_UPLOAD: symbol-table blob; indexOffset is a
				// byte offset into it, so clients may read in chunks.
				return ss.handleSymbolUpload(header,
					binary.LittleEndian.Uint32(req[4:8]),
					binary.LittleEndian.Uint32(req[8:12])), true
			case ads.IgrpSymVersion:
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
				case ads.IgrpSymReleaseHandle:
					// ADSIGRP_SYM_RELEASEHND: write data = handle.
					return ss.handleSymbolRelease(header, req[12:12+length]), true
				case ads.IgrpSymValueByHandle:
					// ADSIGRP_SYM_VALBYHND: indexOffset = handle.
					return ss.handleSymbolValueByWrite(header,
						binary.LittleEndian.Uint32(req[4:8]),
						req[12:12+length]), true
				case ads.IgrpSymDownload:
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
				case ads.IgrpSymHandleByName:
					// ADSIGRP_SYM_HNDBYNAME: write data = NUL-terminated name.
					return ss.handleSymbolHandleByName(header, writeData), true
				case ads.IgrpSymInfoByNameEx:
					// ADSIGRP_SYM_INFOBYNAMEEX: write data = name.
					return ss.handleSymbolInfoByNameEx(header, writeData), true
				case ads.IgrpSymValueByHandle:
					// ADSIGRP_SYM_VALBYHND via Read/Write (indexOffset =
					// handle, req[8:12] = read length): the command the C#
					// ReadWrite(variableHandle, ...) and PLC method calls
					// (TcRpcEnable) send.
					return ss.handleSymbolValueByReadWrite(header,
						binary.LittleEndian.Uint32(req[4:8]),
						binary.LittleEndian.Uint32(req[8:12]),
						writeData), true
				case ads.IgrpSymVersion:
					// ADSIGRP_SYM_VERSION via Read/Write: read the version
					// byte; the group is read-only, so any write data is
					// rejected.
					if writeLen > 0 {
						return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil), true
					}
					return ss.handleSymbolVersion(header,
						binary.LittleEndian.Uint32(req[8:12])), true
				case ads.IgrpSymDownload:
					// ADSIGRP_SYM_DOWNLOAD via Read/Write: the write data
					// carries the symbol-table payload (the read response is
					// empty — a download returns no data).
					return ss.handleSymbolDownload(header, writeData, true), true
				}
			}
		}

	case ads.CmdAddNotification:
		// AddDeviceNotification on ADSIGRP_SYM_VALBYHND: the official
		// client subscribes to a symbol path by resolving it to a variable
		// handle and registering on IG 0xF005 with that handle as index
		// offset. Translate the handle to the symbol's raw address.
		if len(req) >= 24 && binary.LittleEndian.Uint32(req[0:4]) == ads.IgrpSymValueByHandle {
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
// response is the official AdsSymbolUploadInfo record, version 1 — the
// number of symbols (4 bytes) and the total size of the symbol blob in bytes
// (4). Clients query this first, then download the blob itself with
// ADSIGRP_SYM_UPLOAD.
func (ss *SymbolicServer) handleSymbolUploadInfo(header *ams.Header) []byte {
	syms := ss.Symbols()
	blob := symbol.BuildEntries(syms)

	// Version 1 layout, the format every official client can parse: the
	// symbol count (4 bytes) and the blob size (4 bytes). Later versions
	// (24/64 bytes) add type counts, dynamic-symbol counts, the string
	// encoding code page and flags — official clients detect the version
	// from the response length, so an unusual size (e.g. an extra hash
	// field) makes them fail instead of reading the table.
	var data [8]byte
	binary.LittleEndian.PutUint32(data[0:4], uint32(len(syms)))
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(blob)))
	return buildReadResponse(header, ads.NoError, data[:])
}

// handleSymbolUpload implements ADSIGRP_SYM_UPLOAD (0xF00B): the symbol
// table as a blob of consecutive AdsSymbolEntry records, sorted by name.
// indexOffset is a byte offset into the blob and length bounds the response,
// so clients may read the table in chunks; a read reaching past the end of
// the blob returns the remaining bytes (a short read).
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

// handleSymbolDownload implements ADSIGRP_SYM_DOWNLOAD (0xF00A): it fills the
// symbol table from a write payload — the upload wire format mirrored back
// (the version-1 upload-info record followed by the AdsSymbolEntry blob, see
// symbol.BuildDownloadPayload). It is the Go counterpart of "download symbols
// into the device": every record is registered like AddSymbol (replacing an
// entry of the same name), so a table can migrate between servers — upload it
// from one with UploadSymbols, download it into another with
// client.DownloadSymbols.
//
// The payload layout is a Go-stack convention, not an official one: the
// official stack exposes no symbol-download API and XAE's download payload is
// not publicly documented (see symbol.BuildDownloadPayload). A truncated or
// inconsistent payload is rejected with DeviceInvalidData; the whole download
// is applied atomically — a rejected payload leaves the table untouched.
// Replacing an existing entry releases its outstanding symbol handles and
// tears down the device notifications registered on them, exactly like
// RemoveSymbol. The symbol version bumps once per download, firing the
// version-watch notifications official clients register at connect.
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
			// A replaced entry loses its RPC handler and its outstanding
			// handles (a handle must not keep serving metadata the download
			// replaced); rpcMu is taken under symMu, the writers' order.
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
		// Go 1.22+ loop semantics: sym is per-iteration, so &sym is a
		// distinct record per entry (the table keeps pointers).
		ss.symbols[sym.Name] = &sym
	}
	ss.symMu.Unlock()

	ss.bumpSymbolVersion()
	for _, h := range freed {
		ss.deleteHandleNotifications(h)
	}

	return downloadResponse(header, ads.NoError, readWrite)
}

// downloadResponse builds the empty response of a symbol download: a write
// response for the Write command, a Read/Write response (no data) for the
// Read/Write variant.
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

	// The response buffer doubles as the read target (as in Server.
	// handleRead): one pooled allocation, no intermediate buffer.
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
// ADSIGRP_SYM_VALBYHND (indexOffset = handle): it writes writeData and reads
// the result into readLen bytes. This is the wire command the C#
// TcAdsClient.ReadWrite(variableHandle, ...) sends and that PLC method calls
// (TcRpcEnable) use — an RPC method registered via AddRpcMethod is served
// here: writeData carries the marshalled in-parameters, readBuf is filled
// with the marshalled out-parameters + return value.
func (ss *SymbolicServer) handleSymbolValueByReadWrite(header *ams.Header, handle, readLen uint32, writeData []byte) []byte {
	sym, ok := ss.lookupHandle(handle)
	if !ok {
		return buildReadWriteResponse(header, ads.DeviceInvalidOffset, nil)
	}
	if readLen > ams.MaxPacketSize {
		return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
	}

	// The response buffer doubles as the read target (as in Server.
	// handleReadWrite): one pooled allocation, no intermediate buffer.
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

// handleNotificationBySymbolHandle serves AddDeviceNotification (command
// 0x0006) on ADSIGRP_SYM_VALBYHND: the official client registers symbol-path
// notifications by resolving the name to a variable handle and subscribing on
// IG 0xF005 with that handle as indexOffset — it never subscribes on the
// symbol's raw address. The handle is translated to the symbol's raw index
// group/offset and the registration is delegated to the wrapped server, so
// the notification machinery (on-change baseline, cycle ticker, change checks
// on write and NotifyChange) monitors the variable behind the handle. The
// mapping is remembered so that releasing the handle tears the notification
// down, like the official servers do when a handle becomes invalid.
func (ss *SymbolicServer) handleNotificationBySymbolHandle(header *ams.Header, req []byte) []byte {
	symHandle := binary.LittleEndian.Uint32(req[4:8])

	sym, ok := ss.lookupHandle(symHandle)
	if !ok {
		ss.log.Warn("device notification on unknown symbol handle", "handle", symHandle)
		return buildAddNotificationResponse(header, ads.DeviceSymbolNotFound, 0)
	}

	// Register on the symbol's raw address with the symbol attached: sample
	// reads go through OnReadSymbol when it is set, falling back to the raw
	// OnRead — so a server that only provides symbol callbacks still
	// pushes. The wire fields carry the same values the raw path would see.
	length := binary.LittleEndian.Uint32(req[8:12])
	transMode := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16]))
	cycleMS := binary.LittleEndian.Uint32(req[20:24]) / 10000

	n, code := ss.registerNotification(header, sym, sym.IndexGroup, sym.IndexOffset, length, transMode, cycleMS)
	if code != ads.NoError {
		return buildAddNotificationResponse(header, code, 0)
	}

	// Remember the mapping so that releasing the symbol handle tears the
	// notification down (deleteHandleNotifications).
	ss.symMu.Lock()
	ss.handleNotifs[symHandle] = append(ss.handleNotifs[symHandle], n.handle)
	ss.symMu.Unlock()

	return buildAddNotificationResponse(header, ads.NoError, n.handle)
}

// deleteHandleNotifications removes the device notifications registered on a
// symbol handle (VALBYHND subscriptions). Official servers stop pushing once
// a handle is invalid; this mirrors that when the handle is released or its
// symbol is removed.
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
// serves reads of the synthetic ADSIGRP_SYM_VERSION (0xF008) index group
// from the notification sample read path, which packet-level interception
// cannot reach. Official clients register an on-change notification on the
// group at connect (length 1) — the C# RegisterSymbolVersionChanged watch —
// and the pushed sample carries the version byte.
func (ss *SymbolicServer) handleSymbolVersionRead(group, offset uint32, buf []byte) (ads.ErrorCode, bool) {
	if group != ads.IgrpSymVersion || offset != 0 || len(buf) == 0 {
		return 0, false
	}
	buf[0] = byte(ss.symVersion.Load())
	return ads.NoError, true
}

// handleSymbolVersion answers a Read (or Read/Write read side) of
// ADSIGRP_SYM_VERSION: the current symbol-version counter as a single byte,
// zero-padded for longer reads. The counter is bumped by every symbol-table
// change (AddSymbol, RemoveSymbol, ClearSymbols).
func (ss *SymbolicServer) handleSymbolVersion(header *ams.Header, length uint32) []byte {
	if length == 0 || length > ams.MaxPacketSize {
		return buildReadResponse(header, ads.DeviceInvalidSize, nil)
	}
	out := respBuffer(8 + int(length))
	p := beginFrame(out, header, ads.CmdRead, 8+int(length))
	binary.LittleEndian.PutUint32(p[0:4], uint32(ads.NoError))
	binary.LittleEndian.PutUint32(p[4:8], uint32(length))
	p[8] = byte(ss.symVersion.Load())
	// The rest of the data area stays zero — zero-padded, as before.
	return out
}

// bumpSymbolVersion increments the symbol-version counter and fires the
// on-change notifications registered on ADSIGRP_SYM_VERSION — the watch
// official clients set up at connect. It runs without symMu held: the
// counter is atomic and checkNotifications only touches its own state, so
// it cannot deadlock against a concurrent table change.
func (ss *SymbolicServer) bumpSymbolVersion() {
	ss.symVersion.Add(1)
	ss.Server.checkNotifications(ads.IgrpSymVersion, 0)
}

/* ===================== SYMBOL TABLE ===================== */

// Symbols returns a snapshot list of all registered symbols, sorted by name
// for deterministic output. The entries are copies, so the list is safe to
// keep and iterate while the server mutates its table.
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
// symbol version (ADSIGRP_SYM_VERSION), firing the version-watch
// notifications official clients register at connect.
func (ss *SymbolicServer) AddSymbol(sym Symbol) {
	ss.symMu.Lock()
	ss.symbols[sym.Name] = &sym
	ss.symMu.Unlock()

	ss.bumpSymbolVersion()
}

// RpcMethodHandler serves an RPC (PLC method) call. The client addresses the
// method by its access path ("instance#method"); the call arrives as a
// Read/Write command on the method's value handle — exactly how the official
// C# AdsClient.InvokeRpcMethod reaches a TcRpcEnable method. readBuf must be
// filled with the response (the marshalled out-parameters + return value; it
// is nil for a plain write), writeData carries the request (the marshalled
// in-parameters; empty for a plain read). Return an ads.ErrorCode to fail
// the call. This module has no type system, so the parameter layout is
// application-defined on both ends.
//
// For a property (registered under the "__get"/"__set" convention, see
// AddRpcMethod), the call shape tells get from set: empty writeData is a get
// (fill readBuf with the property value), non-empty writeData is a set
// (consume the marshalled value; fill readBuf with the new value if the
// property reads back).
type RpcMethodHandler func(readBuf, writeData []byte) ads.ErrorCode

// AddRpcMethod registers an RPC method (a PLC method marked TcRpcEnable on a
// real controller) under the official access path "<instancePath>#<methodName>".
// It is handled exactly like a symbol call: the name resolves through
// ADSIGRP_SYM_HNDBYNAME like any other symbol, and the Read/Write command on
// ADSIGRP_SYM_VALBYHND — what client.InvokeRpcMethod and the official
// InvokeRpcMethod send — is served by handler. The method appears in symbol
// uploads with DataType ADST_BIGTYPE and no raw address (IndexGroup/
// IndexOffset 0): an RPC method is a call entry point, not a data location,
// and device notifications on it are not supported.
//
// Properties follow the official RpcInvokeParser convention: a methodName
// prefixed with "__get" or "__set" (case-insensitive) registers the property
// symbol "<instancePath>#<Name>" — the prefix is stripped, so the Go server
// exposes the same names a real PLC does. Get and set share the one path and
// are told apart by the write data: empty write data is a get (fill readBuf
// with the value), non-empty is a set (consume the marshalled value; fill
// readBuf with the new value if the property supports read-back).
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

// rpcAccessName applies the official RpcInvokeParser convention: a
// "__get"/"__set" prefix (case-insensitive) marks a property accessor and is
// stripped from the access path — "__getSetpoint" addresses "instance#Setpoint".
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
// rpcMu is a leaf lock: it is taken alone here and under symMu by the table
// writers, so it cannot deadlock against the server lock.
func (ss *SymbolicServer) rpcHandlerFor(sym *Symbol) RpcMethodHandler {
	ss.rpcMu.Lock()
	defer ss.rpcMu.Unlock()
	return ss.rpcHandlers[sym]
}

// RemoveSymbol deletes the symbol with the given name and releases any
// outstanding handles for it, tearing down the device notifications registered
// on those handles. It bumps the symbol version (ADSIGRP_SYM_VERSION) when the
// symbol existed. It reports whether the symbol existed.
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

// ClearSymbols removes all symbols and releases all outstanding handles,
// tearing down the device notifications registered on them. It bumps the
// symbol version (ADSIGRP_SYM_VERSION).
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
// call hands out a new handle (mirroring the official behaviour); the caller
// is expected to release it via ADSIGRP_SYM_RELEASEHND.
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

// releaseHandle frees a handle. Releasing an unknown handle is a no-op
// (idempotent), so a client may safely release twice.
func (ss *SymbolicServer) releaseHandle(handle uint32) {
	ss.symMu.Lock()
	defer ss.symMu.Unlock()
	delete(ss.symHandles, handle)
}
