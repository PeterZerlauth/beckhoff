package server_test

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/allocator"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/server"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// BenchmarkHandlePacketRead measures the server-side read hot path in
// isolation (no networking).
func BenchmarkHandlePacketRead(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)

	srv := server.NewServer(25000, "BenchRead")
	var v uint16 // only touched from the callback, which the server serialises
	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, v)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	b.Cleanup(srv.Stop)

	req := buildReq(ads.CmdRead, 1, rPayload(1, 7, 2))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := srv.HandlePacket(req)
		if err != nil {
			b.Fatal(err)
		}
		// Recycle the response frame, as the connection worker does:
		// keeps the pool warm and the benchmark allocation-free.
		allocator.Default.Free(resp)
	}
}

// BenchmarkHandlePacketConcurrent hammers the read and write hot paths from
// many goroutines, the way a server with several client connections does.
func BenchmarkHandlePacketConcurrent(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)

	var v uint16 // only touched from callbacks, which the server serialises
	srv := server.NewServer(25000, "BenchConc")
	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, v)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	srv.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	b.Cleanup(srv.Stop)

	// HandlePacket treats the request as read-only, so the goroutines can
	// share the frames; each response is a pooled buffer the calling
	// goroutine recycles.
	readReq := buildReq(ads.CmdRead, 1, rPayload(1, 7, 2))
	writeReq := buildReq(ads.CmdWrite, 2, writePayload(1, 7, make([]byte, 2)))

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			resp, err := srv.HandlePacket(readReq)
			if err != nil {
				b.Error(err)
				return
			}
			allocator.Default.Free(resp)

			resp, err = srv.HandlePacket(writeReq)
			if err != nil {
				b.Error(err)
				return
			}
			allocator.Default.Free(resp)
		}
	})
}

// acquireBenchSymbolHandle resolves a symbol name to its handle the way an
// official client does: Read/Write on ADSIGRP_SYM_HNDBYNAME with the
// NUL-terminated name.
func acquireBenchSymbolHandle(b *testing.B, ss *server.SymbolicServer, name string) uint32 {
	b.Helper()

	payload := make([]byte, 0, 16+len(name)+1)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ads.IndexGroupSymbolHandleByName))
	payload = binary.LittleEndian.AppendUint32(payload, 0) // offset: unused
	payload = binary.LittleEndian.AppendUint32(payload, 0) // read length: unused
	payload = binary.LittleEndian.AppendUint32(payload, uint32(len(name)+1))
	payload = append(payload, name...)
	payload = append(payload, 0)

	resp, err := ss.HandlePacket(buildReq(ads.CmdReadWrite, 5, payload))
	if err != nil {
		b.Fatalf("HNDBYNAME: %v", err)
	}
	// Response payload: [result][handle].
	h := binary.LittleEndian.Uint32(resp[ams.TcpHeaderSize+ams.HeaderSize+4:])
	allocator.Default.Free(resp)
	if h == 0 {
		b.Fatal("HNDBYNAME returned handle 0")
	}
	return h
}

// newBenchSymbolicServer builds a SymbolicServer exposing a uint16 at (1,7)
// behind BENCH.sym, without starting it.
func newBenchSymbolicServer(b *testing.B) *server.SymbolicServer {
	b.Helper()

	var v uint16 // only touched from callbacks, which the server serialises
	ss := server.NewSymbolicServer(25000, "BenchSym")
	ss.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, v)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss.AddSymbol(server.Symbol{Name: "BENCH.sym", IndexGroup: 1, IndexOffset: 7, Size: 2, DataType: ads.DtInt16})
	b.Cleanup(ss.Stop)
	return ss
}

// BenchmarkSymbolValueRead measures the symbol handle read path: CmdRead on
// ADSIGRP_SYM_VALBYHND.
func BenchmarkSymbolValueRead(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)
	ss := newBenchSymbolicServer(b)
	h := acquireBenchSymbolHandle(b, ss, "BENCH.sym")

	payload := make([]byte, 12)
	binary.LittleEndian.PutUint32(payload[0:4], uint32(ads.IndexGroupSymbolValueByHandle))
	binary.LittleEndian.PutUint32(payload[4:8], h)
	binary.LittleEndian.PutUint32(payload[8:12], 2)
	req := buildReq(ads.CmdRead, 6, payload)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := ss.HandlePacket(req)
		if err != nil {
			b.Fatal(err)
		}
		allocator.Default.Free(resp)
	}
}

// BenchmarkSymbolValueWrite measures the symbol handle write path: CmdWrite
// on ADSIGRP_SYM_VALBYHND without a registered notification.
func BenchmarkSymbolValueWrite(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)
	ss := newBenchSymbolicServer(b)
	h := acquireBenchSymbolHandle(b, ss, "BENCH.sym")

	data := make([]byte, 2)
	payload := make([]byte, 0, 14)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ads.IndexGroupSymbolValueByHandle))
	payload = binary.LittleEndian.AppendUint32(payload, h)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(len(data)))
	payload = append(payload, data...)
	req := buildReq(ads.CmdWrite, 7, payload)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := ss.HandlePacket(req)
		if err != nil {
			b.Fatal(err)
		}
		allocator.Default.Free(resp)
	}
}

// BenchmarkSymbolValueReadWrite measures the Read/Write command on
// ADSIGRP_SYM_VALBYHND — what the official client's ReadWrite sends.
func BenchmarkSymbolValueReadWrite(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)
	ss := newBenchSymbolicServer(b)
	h := acquireBenchSymbolHandle(b, ss, "BENCH.sym")

	data := make([]byte, 2)
	payload := make([]byte, 0, 18)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ads.IndexGroupSymbolValueByHandle))
	payload = binary.LittleEndian.AppendUint32(payload, h)
	payload = binary.LittleEndian.AppendUint32(payload, 2) // read length
	payload = binary.LittleEndian.AppendUint32(payload, uint32(len(data)))
	payload = append(payload, data...)
	req := buildReq(ads.CmdReadWrite, 8, payload)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := ss.HandlePacket(req)
		if err != nil {
			b.Fatal(err)
		}
		allocator.Default.Free(resp)
	}
}

// benchRouterAddr starts a minimal *testing.B counterpart of fakeRouter: it
// accepts the server's connection, completes the PortConnect handshake and
// then drains every frame the server pushes. It returns the router address.
func benchRouterAddr(b *testing.B) string {
	b.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatalf("listen: %v", err)
	}
	b.Cleanup(func() { _ = ln.Close() })

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return // listener closed: the benchmark is over
		}

		// PortConnect handshake, as in fakeRouter.
		var req [8]byte
		if _, err := io.ReadFull(conn, req[:]); err != nil {
			_ = conn.Close()
			return
		}
		var res [14]byte
		binary.LittleEndian.PutUint16(res[0:2], ams.AmsTcpCmdPortConnect)
		binary.LittleEndian.PutUint32(res[2:6], 8)
		copy(res[6:12], fakeNetId[:])
		binary.LittleEndian.PutUint16(res[12:14], fakePort)
		if _, err := conn.Write(res[:]); err != nil {
			_ = conn.Close()
			return
		}

		// Drain the pushed frames; the benchmark measures the server's
		// push machinery up to the TCP write, not frame parsing.
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
	}()

	return ln.Addr().String()
}

// BenchmarkNotifyPush measures the end-to-end on-change push path:
// HandlePacket write → OnWrite → change detection → official stamp-format
// sample build → TCP write to the registered client. The written value
// changes every iteration, so every iteration pushes.
func BenchmarkNotifyPush(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)

	addr := benchRouterAddr(b)

	var v uint16 // only touched from callbacks, which the server serialises
	ss := server.NewSymbolicServer(25000, "BenchNotif")
	ss.SetRouterAddress(addr)
	ss.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, v)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 7 && len(data) >= 2 {
			v = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	if err := ss.Start(); err != nil {
		b.Fatalf("start: %v", err)
	}
	b.Cleanup(ss.Stop)

	// Register the on-change watch (the official clients' connect-time one).
	if _, err := ss.HandlePacket(notifReq(1, 7, 2, ads.AdsTransServerOnCha, 0, 0)); err != nil {
		b.Fatalf("register notification: %v", err)
	}

	// Build the write request once and mutate the data bytes in place each
	// iteration (the value must change for the push to fire): rebuilding the
	// frame per iteration would attribute the test harness's own allocations
	// to the push path.
	data := make([]byte, 2)
	req := buildReq(ads.CmdWrite, 2, writePayload(1, 7, data))
	const dataOff = 32 + 12 // AMS header + group/offset/length of writePayload
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		binary.LittleEndian.PutUint16(data, uint16(i+1))
		copy(req[dataOff:], data)
		resp, err := ss.HandlePacket(req)
		if err != nil {
			b.Fatal(err)
		}
		// Recycle the write response, as the ams connection worker does
		// after sending it.
		allocator.Default.Free(resp)
	}
}

// BenchmarkStateNotifyPush measures the device state-change push path:
// SetState → change detection → official stamp-format sample build → TCP
// write to the registered client. The device word alternates every iteration,
// so every iteration pushes.
func BenchmarkStateNotifyPush(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)

	addr := benchRouterAddr(b)

	srv := server.NewServer(25000, "BenchState")
	srv.SetRouterAddress(addr)
	if err := srv.Start(); err != nil {
		b.Fatalf("start: %v", err)
	}
	b.Cleanup(srv.Stop)

	// Register the on-change state watch.
	if _, err := srv.HandlePacket(notifReq(uint32(ads.IndexGroupDeviceData), 0, 4, ads.AdsTransServerOnCha, 0, 0)); err != nil {
		b.Fatalf("register notification: %v", err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Alternate two device words so every iteration is a change.
		var ds uint16
		if i%2 == 0 {
			ds = 1
		}
		srv.SetDeviceState(ds)
	}
}

// BenchmarkSymbolDataTypeUpload measures the data type upload path: a CmdRead
// on ADSIGRP_SYM_DT_UPLOAD, which builds the type stream from the registered
// entries and copies a slice of it out.
func BenchmarkSymbolDataTypeUpload(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)
	ss := server.NewSymbolicServer(25000, "BenchDT")
	for i := range 20 {
		ss.AddDataType(&symbol.DataTypeEntry{
			EntryName:  fmt.Sprintf("ST_TYPE%02d", i),
			TypeName:   fmt.Sprintf("ST_TYPE%02d", i),
			BaseTypeID: ads.DtBigType, Size: 16, Flags: symbol.DataTypeFlagDataType,
			SubItems: []*symbol.DataTypeEntry{
				{EntryName: "A", TypeName: "INT", BaseTypeID: ads.DtInt16, Size: 2, Offset: 0},
				{EntryName: "B", TypeName: "DINT", BaseTypeID: ads.DtInt32, Size: 4, Offset: 16},
			},
		})
	}

	payload := make([]byte, 12)
	binary.LittleEndian.PutUint32(payload[0:4], uint32(ads.IndexGroupSymbolDataTypeUpload))
	binary.LittleEndian.PutUint32(payload[4:8], 0)
	binary.LittleEndian.PutUint32(payload[8:12], ams.MaxPacketSize)
	req := buildReq(ads.CmdRead, 8, payload)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := ss.HandlePacket(req)
		if err != nil {
			b.Fatal(err)
		}
		allocator.Default.Free(resp)
	}
}
