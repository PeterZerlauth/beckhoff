package server_test

import (
	"encoding/binary"
	"io"
	"net"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/server"
)

// BenchmarkHandlePacketRead measures the server-side read hot path in
// isolation (no networking): HandlePacket dispatch, the OnRead callback and
// response framing.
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
		// Recycle the response frame, as the ams connection worker does
		// after sending it — this keeps the packet buffer pool warm and
		// the benchmark allocation-free in steady state.
		ams.PutBuffer(resp)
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
		ams.PutBuffer(resp)
	}
}
