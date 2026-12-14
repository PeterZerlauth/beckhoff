package client

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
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
//   - ReadWrite on INFOBYNAMEEX: a symbol entry for BENCH.sym at (1,2), size 2
//   - ReadWrite elsewhere: readLen bytes of 0x2A
func startBenchResponder(b *testing.B, peer net.Conn) {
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
			if len(req) < 12 {
				continue
			}
			group := binary.LittleEndian.Uint32(req[0:4])

			switch hdr.CommandID {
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
				case ads.IgrpSymHandleByName:
					writeBenchResponse(b, peer, respHeader(ads.CmdReadWrite, hdr.InvokeID, 0, 12), readBody(0, le32(1)))
				case ads.IgrpSymInfoByNameEx:
					entry := symbolEntry("BENCH.sym", "INT", "", 1, 2, 2, ads.DtInt16, 0)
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

// BenchmarkClientReadByName measures the name-based read. With the
// name-handle cache every iteration after the first is the single-round-trip
// VALBYHND read a held handle needs (the HNDBYNAME resolution happened once,
// on the first call).
func BenchmarkClientReadByName(b *testing.B) {
	c, peer := newPipeClientBench(b)
	startReader(c)
	startBenchResponder(b, peer)

	buf := make([]byte, 4)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.ReadByName("BENCH.sym", buf); err != nil {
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
		if _, err := c.ReadValueByName("BENCH.sym"); err != nil {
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

	sym, err := c.NewSymbol("BENCH.sym")
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = sym.Release() }()

	// Warm the cached handle outside the measurement.
	buf := make([]byte, 2)
	if err := sym.Read(buf); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := sym.Read(buf); err != nil {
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

	info := &SymbolInfo{Name: "BENCH.sym", IndexGroup: 1, IndexOffset: 2, Size: 2, DataType: ads.DtInt16}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.ReadValue(info); err != nil {
			b.Fatal(err)
		}
	}
}
