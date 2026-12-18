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
	if _, err := c.RegisterStateNotification(func(ams.StateInfo) { fired.Add(1) }); err != nil {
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
