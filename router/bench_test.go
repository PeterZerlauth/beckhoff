package router

import (
	"io"
	"net"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

// BenchmarkRouterForward measures the per-packet forwarding hot path: route
// lookup plus hand-off to a drained local destination.
func BenchmarkRouterForward(b *testing.B) {
	logger.GetLogger(b.TempDir(), 7)
	r := NewRouter()

	conn, peer := net.Pipe()
	b.Cleanup(func() {
		peer.Close()
		conn.Close()
	})
	go func() { _, _ = io.Copy(io.Discard, peer) }()

	dest := NewClient(conn, r)
	destNetId := ams.NetId{1, 2, 3, 4, 5, 6}
	const destPort = uint16(25000)
	r.mu.Lock()
	r.routes[routeKey{netId: destNetId, port: destPort}] = &RouteEntry{client: dest}
	r.mu.Unlock()

	frame := make([]byte, ams.TcpHeaderSize+ams.HeaderSize+16)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := r.Forward(destNetId, destPort, frame); err != nil {
			b.Fatal(err)
		}
	}
}
