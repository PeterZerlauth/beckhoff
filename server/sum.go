package server

import (
	"encoding/binary"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/sum"
)

// handleSumRead serves ADSIGRP_SUMUP_READ: indexOffset carries the entry
// count and the write data the marshalled entry list. The response carries
// the per-entry result codes followed by every entry's data block — failed
// entries keep their slot, so the layout never depends on the results.
func (ss *SymbolicServer) handleSumRead(header *ams.Header, count uint32, payload []byte) []byte {
	entries, ok := sum.ParseReadHeaders(payload, int(count))
	if !ok || len(entries) == 0 {
		return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
	}

	// Size the response: one result code per entry plus one data block per
	// entry; reject batches that can never be answered.
	respLen := 4 * len(entries)
	for _, e := range entries {
		if uint64(e.Length) > ams.MaxPacketSize {
			return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
		}
		respLen += e.Length
	}
	if respLen > ams.MaxPacketSize {
		return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
	}

	out := respBuffer(8 + respLen)
	p := beginFrame(out, header, ads.CmdReadWrite, 8+respLen)
	body := p[8:]
	data := body[4*len(entries):]

	// The sum executed as a unit: the response error field stays NoError,
	// per-entry failures travel in the result codes.
	binary.LittleEndian.PutUint32(p[0:4], uint32(ads.NoError))
	binary.LittleEndian.PutUint32(p[4:8], uint32(respLen))

	ss.mu.RLock()
	for i, e := range entries {
		err := ss.sumReadEntry(e, data[:e.Length])
		binary.LittleEndian.PutUint32(body[i*4:i*4+4], uint32(err))
		data = data[e.Length:]
	}
	ss.mu.RUnlock()

	return out
}

// handleSumWrite serves ADSIGRP_SUMUP_WRITE: indexOffset carries the entry
// count and the write data the marshalled entry list followed by the
// concatenated entry data blocks. The response carries the per-entry result
// codes only.
func (ss *SymbolicServer) handleSumWrite(header *ams.Header, count uint32, payload []byte) []byte {
	entries, ok := sum.ParseWriteHeaders(payload, int(count))
	if !ok || len(entries) == 0 {
		return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
	}

	respLen := 4 * len(entries)
	if respLen > ams.MaxPacketSize {
		return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
	}

	out := respBuffer(8 + respLen)
	p := beginFrame(out, header, ads.CmdReadWrite, 8+respLen)
	body := p[8:]

	binary.LittleEndian.PutUint32(p[0:4], uint32(ads.NoError))
	binary.LittleEndian.PutUint32(p[4:8], uint32(respLen))

	// Collect the notification addresses of the successful writes and fire
	// them after the lock, like the single-write path does.
	notify := make([][2]uint32, 0, len(entries))

	ss.mu.Lock()
	for i, e := range entries {
		err, ig, io := ss.sumWriteEntry(e, e.Data)
		binary.LittleEndian.PutUint32(body[i*4:i*4+4], uint32(err))
		if err == ads.NoError {
			notify = append(notify, [2]uint32{ig, io})
		}
	}
	ss.mu.Unlock()

	for _, addr := range notify {
		ss.checkNotifications(addr[0], addr[1])
	}

	return out
}

// sumReadEntry reads one sub-entry; it runs under the server read lock. An
// ADSIGRP_SYM_VALBYHND entry addresses a symbol by handle — served like the
// single-value read path, RPC methods included — any other entry reads the
// raw index group/offset.
func (ss *SymbolicServer) sumReadEntry(e sum.ReadEntry, buf []byte) ads.ErrorCode {
	if e.IndexGroup == uint32(ads.IndexGroupSymbolValueByHandle) {
		sym, ok := ss.lookupHandle(e.IndexOffset)
		if !ok {
			return ads.DeviceInvalidOffset
		}
		rpc := ss.rpcHandlerFor(sym)
		switch {
		case rpc != nil:
			return rpc(buf, nil)
		case ss.OnReadSymbol != nil:
			return ss.OnReadSymbol(*sym, buf)
		case ss.OnRead != nil:
			return ss.OnRead(sym.IndexGroup, sym.IndexOffset, buf)
		default:
			return ads.DeviceInvalidOffset
		}
	}
	if ss.OnRead != nil {
		return ss.OnRead(e.IndexGroup, e.IndexOffset, buf)
	}
	return ads.DeviceInvalidOffset
}

// sumWriteEntry writes one sub-entry; it runs under the server write lock.
// It reports the error code and the address of the written data (the symbol
// address for handle entries) for on-change notification monitoring.
func (ss *SymbolicServer) sumWriteEntry(e sum.WriteEntry, data []byte) (ads.ErrorCode, uint32, uint32) {
	if e.IndexGroup == uint32(ads.IndexGroupSymbolValueByHandle) {
		sym, ok := ss.lookupHandle(e.IndexOffset)
		if !ok {
			return ads.DeviceInvalidOffset, 0, 0
		}
		rpc := ss.rpcHandlerFor(sym)
		switch {
		case rpc != nil:
			return rpc(nil, data), sym.IndexGroup, sym.IndexOffset
		case ss.OnWriteSymbol != nil:
			return ss.OnWriteSymbol(*sym, data), sym.IndexGroup, sym.IndexOffset
		case ss.OnWrite != nil:
			return ss.OnWrite(sym.IndexGroup, sym.IndexOffset, data), sym.IndexGroup, sym.IndexOffset
		default:
			return ads.DeviceInvalidOffset, 0, 0
		}
	}
	if ss.OnWrite != nil {
		return ss.OnWrite(e.IndexGroup, e.IndexOffset, data), e.IndexGroup, e.IndexOffset
	}
	return ads.DeviceInvalidOffset, 0, 0
}
