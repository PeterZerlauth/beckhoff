package client

import (
	"encoding/binary"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// newPipeClientBench is newPipeClient for benchmarks: b.Cleanup instead of
// t.Cleanup.
func newPipeClientBench(b *testing.B) (*Client, net.Conn) {
	b.Helper()
	clientConn, peer := net.Pipe()
	b.Cleanup(func() {
		peer.Close()
		clientConn.Close()
	})

	c := NewClient()
	c.timeout = 2 * time.Second
	c.conn = clientConn
	c.addr = ams.Address{NetId: ams.NetId{10, 0, 0, 9, 1, 1}, Port: 851}
	return c, peer
}

// readBenchFrame drains one request frame from the peer end and returns the
// body after the TCP header; it reports false once the connection is done.
func readBenchFrame(b *testing.B, peer net.Conn) ([]byte, bool) {
	var tcp [ams.TcpHeaderSize]byte
	if _, err := io.ReadFull(peer, tcp[:]); err != nil {
		return nil, false
	}
	length := binary.LittleEndian.Uint32(tcp[2:6])
	if length > ams.MaxPacketSize {
		return nil, false
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(peer, buf); err != nil {
		return nil, false
	}
	return buf, true
}

// writeBenchResponse writes one response frame ([6-byte TCP header][AMS
// header][body]).
func writeBenchResponse(b *testing.B, peer net.Conn, h *ams.Header, body []byte) {
	frame := make([]byte, 0, ams.TcpHeaderSize+ams.HeaderSize+len(body))
	frame = binary.LittleEndian.AppendUint16(frame, 0)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(ams.HeaderSize+len(body)))
	frame = append(frame, h.Encode()...)
	frame = append(frame, body...)
	if _, err := peer.Write(frame); err != nil {
		b.Error("write response:", err)
	}
}

// startBenchResponder runs a generic fake server answering every request
// with the smallest plausible response for its command/group, so benchmarks
// can drive any client API without per-test scripting:
//
//   - Read: readLen bytes of 0x2A (dataFrom needs at least the requested size)
//   - Write: ok
//   - ReadWrite on HNDBYNAME: handle 1
//   - ReadWrite on INFOBYNAMEEX: a symbol entry for BENCH.symbol at (1,2), size 2
//   - ReadWrite elsewhere: readLen bytes of 0x2A
func startBenchResponder(b *testing.B, peer net.Conn) {
	go func() {
		addCounter := uint32(1000)
		for {
			body, ok := readBenchFrame(b, peer)
			if !ok {
				return
			}
			hdr, err := ams.Decode(body[:ams.HeaderSize])
			if err != nil {
				continue
			}
			req := body[ams.HeaderSize:]
			if len(req) < 12 {
				continue
			}
			group := binary.LittleEndian.Uint32(req[0:4])

			switch hdr.CommandID {
			case ads.CmdAddNotification:
				addCounter++
				resp := append(le32(uint32(ads.NoError)), le32(addCounter)...)
				writeBenchResponse(b, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(resp)), resp)

			case ads.CmdRead:
				readLen := int(binary.LittleEndian.Uint32(req[8:12]))
				data := make([]byte, readLen)
				for i := range data {
					data[i] = 0x2A
				}
				writeBenchResponse(b, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, len(data)+8), readBody(0, data))

			case ads.CmdWrite:
				writeBenchResponse(b, peer, respHeader(ads.CmdWrite, hdr.InvokeID, 0, 4), writeBody(0))

			case ads.CmdReadWrite:
				switch group {
				case uint32(ads.IndexGroupSymbolHandleByName):
					writeBenchResponse(b, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(1)))
				case uint32(ads.IndexGroupSymbolInfoByNameEx):
					entry := symbolEntry("BENCH.symbol", "INT", "", 1, 2, 2, ads.DtInt16, 0)
					writeBenchResponse(b, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(entry)+8), readBody(0, entry))
				default:
					readLen := int(binary.LittleEndian.Uint32(req[8:12]))
					data := make([]byte, readLen)
					writeBenchResponse(b, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, len(data)+8), readBody(0, data))
				}
			}
		}
	}()
}

// BenchmarkClientRead measures the raw one-round-trip read path: the floor
// every higher-level API is built on.
func BenchmarkClientRead(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)

	buf := make([]byte, 4)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.Read(1, 2, buf); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkClientReadByName measures the name-based read: after the first
// iteration every call is the single-round-trip VALBYHND read of the cached
// handle.
func BenchmarkClientReadByName(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)

	buf := make([]byte, 4)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.ReadByName("BENCH.symbol", buf); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkClientReadValueByName measures the typed by-name read:
// INFOBYNAMEEX plus the read flow.
func BenchmarkClientReadValueByName(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.ReadValueByName("BENCH.symbol"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSymbolRead measures the cached-Symbol read: after warm-up every
// iteration is a single round trip (VALBYHND at the cached handle).
func BenchmarkSymbolRead(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)

	symbol, err := c.NewSymbol("BENCH.symbol")
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = symbol.Release() }()

	// Warm the cached handle outside the measurement.
	buf := make([]byte, 2)
	if err := symbol.Read(buf); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := symbol.Read(buf); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkClientReadValueByInfo measures the typed read from an already
// resolved SymbolInfo carrying its address.
func BenchmarkClientReadValueByInfo(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)

	info := &SymbolInfo{Name: "BENCH.symbol", IndexGroup: 1, IndexOffset: 2, Size: 2, DataType: ads.DtInt16}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.ReadValue(info); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkStateNotificationDispatch measures the client-side state
// notification delivery path: official stamp-stream parse → handle lookup →
// the state closure's payload decode + change detection → handler. The
// state byte alternates every iteration, so no push is collapsed by the
// dedupe.
func BenchmarkStateNotificationDispatch(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)

	// Answer the registration with handle 42, then keep draining.
	go func() {
		for {
			body, ok := readBenchFrame(b, peer)
			if !ok {
				return
			}
			hdr, err := ams.Decode(body[:ams.HeaderSize])
			if err != nil || hdr.CommandID != ads.CmdAddNotification {
				continue
			}
			respBody := le32(uint32(ads.NoError))
			respBody = append(respBody, le32(42)...)
			writeBenchResponse(b, peer, respHeader(ads.CmdAddNotification, hdr.InvokeID, 0, len(respBody)), respBody)
		}
	}()

	var fired atomic.Int64
	if _, err := c.RegisterStateNotification(func(StateInfo) { fired.Add(1) }); err != nil {
		b.Fatalf("register state notification: %v", err)
	}

	// One stream frame carrying a single 4-byte state sample; the state byte
	// is mutated in place each iteration so the dedupe never skips. A real
	// (non-zero) FILETIME is required: with timestamp 0 the payload's
	// classic-format probe would misread the sample size.
	payload := ads.BuildNotificationStream(stateTestFiletime, ads.NotificationSample{
		Handle: 42,
		Data:   []byte{byte(ads.STATE_RUN), 0, 0, 0},
	})
	const dataOff = 20 + 8 // stream header + one sample header

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%2 == 0 {
			payload[dataOff] = byte(ads.STATE_RUN)
		} else {
			payload[dataOff] = byte(ads.STATE_STOP)
		}
		c.dispatchNotification(payload)
	}
	b.StopTimer()
	if got, want := fired.Load(), int64(b.N); got != want {
		b.Fatalf("handler fired %d times, want %d", got, want)
	}
}

// BenchmarkResurrectReapply measures the Resurrect re-registration cycle:
// eight device notifications are recorded up front, and every iteration
// re-applies them (the records survive a Resurrect, so the cycle repeats
// with fresh server handles each time).
func BenchmarkResurrectReapply(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)

	for i := 0; i < 8; i++ {
		if _, err := c.AddDeviceNotification(uint32(1000+i), 0, 4,
			ads.AdsTransServerOnCha, 0, 0, func(n DeviceNotification) {}); err != nil {
			b.Fatal(err)
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.Resurrect(); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSumReadBatch measures the sum-command batch path: 8 symbols in a
// single request (the symbol handles are pre-cached by newSumSymbols, so
// every iteration is exactly one round trip).
func BenchmarkSumReadBatch(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)

	symbols := newSumSymbols("MAIN.a", "MAIN.b", "MAIN.c", "MAIN.d",
		"MAIN.e", "MAIN.f", "MAIN.g", "MAIN.h")

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.SumRead(symbols...); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSumReadIndividualFallback measures the same batch with the
// sum-command read capability off: 8 individual reads instead of one.
func BenchmarkSumReadIndividualFallback(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)
	c.SetAccessCapabilities(AccessDefault &^ AccessSumCommandRead)

	symbols := newSumSymbols("MAIN.a", "MAIN.b", "MAIN.c", "MAIN.d",
		"MAIN.e", "MAIN.f", "MAIN.g", "MAIN.h")

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.SumRead(symbols...); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkClientUploadDataTypes measures the data type upload flow: the
// upload-info round trip plus the single-read DT upload of a small type
// table, end to end through the pipe transport.
func BenchmarkClientUploadDataTypes(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)

	blob := symbol.BuildDataTypeEntries([]*symbol.DataTypeEntry{
		{EntryName: "ST_BENCH", TypeName: "ST_BENCH", BaseTypeID: ads.DtBigType,
			Size: 8, Flags: symbol.DataTypeFlagDataType,
			SubItems: []*symbol.DataTypeEntry{
				{EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 0},
				{EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 32},
			},
		},
		{EntryName: "E_BENCH", TypeName: "E_BENCH", BaseTypeID: ads.DtInt16,
			Size: 2, Flags: symbol.DataTypeFlagDataType | symbol.DataTypeFlagEnumInfos,
			Enums: []symbol.EnumInfo{{Name: "On", Value: []byte{1, 0}}}},
	})
	info := v3UploadInfo(0, 0, 2, uint32(len(blob)))

	go func() {
		for {
			body, ok := readBenchFrame(b, peer)
			if !ok {
				return
			}
			hdr, err := ams.Decode(body[:ams.HeaderSize])
			if err != nil {
				continue
			}
			req := body[ams.HeaderSize:]
			if hdr.CommandID != ads.CmdRead || len(req) < 12 {
				continue
			}
			switch binary.LittleEndian.Uint32(req[0:4]) {
			case uint32(ads.IndexGroupSymbolUploadInfo2):
				writeBenchResponse(b, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(info)),
					readBody(0, info))
			case uint32(ads.IndexGroupSymbolDataTypeUpload):
				writeBenchResponse(b, peer, respHeader(ads.CmdRead, hdr.InvokeID, 0, 8+len(blob)),
					readBody(0, blob))
			}
		}
	}()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.UploadDataTypes(); err != nil {
			b.Fatal(err)
		}
	}
}
