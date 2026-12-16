// Package benchmark contains system-level and cross-stack benchmark tests:
// end-to-end round trips through a real router, the Go baseline that the C++
// cross-stack comparison is measured against. Package-internal
// microbenchmarks stay in their packages; this folder is for benchmarks that
// cross stack boundaries or drive external harnesses.
package benchmark

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/client"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
)

const (
	benchNetId      = "192.168.1.20.1.1"
	benchRouterPort = 48996
	benchSrvPort    = 25101
	benchIndexGroup = uint32(1)
	benchOffset     = uint32(1)
)

// startRouterAndServe brings up a router and a Go server registered with it.
// Everything is torn down via b.Cleanup. The router reads settings.json from
// the working directory, so the benchmark chdirs into a temp dir for its
// lifetime. The server answers raw uint16 reads/writes on the benchmark index
// group/offset.
func startRouterAndServe(b *testing.B) {
	startRouterAndServeRemotes(b, "")
}

// startRouterAndServeRemotes is startRouterAndServe with a RemoteConnections
// JSON array injected (empty selects none). Cross-stack harnesses that
// connect without a PortConnect handshake need their NetId configured as a
// remote so the router adopts their link by source IP.
func startRouterAndServeRemotes(b *testing.B, remoteConnections string) {
	b.Helper()

	logger.GetLogger(b.TempDir(), 7)

	work := b.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		b.Fatalf("getwd: %v", err)
	}
	b.Cleanup(func() { _ = os.Chdir(origDir) })
	if remoteConnections == "" {
		remoteConnections = "[]"
	}
	cfg := fmt.Sprintf(`{
  "AmsRouter": {
    "Name": "BenchmarkRouter",
    "NetId": %q,
    "TcpPort": %d,
    "RemoteConnections": %s
  }
}`, benchNetId, benchRouterPort, remoteConnections)
	if err := os.WriteFile(filepath.Join(work, "settings.json"), []byte(cfg), 0o666); err != nil {
		b.Fatalf("write settings: %v", err)
	}
	if err := os.Chdir(work); err != nil {
		b.Fatalf("chdir: %v", err)
	}

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		b.Fatalf("router start: %v", err)
	}
	b.Cleanup(r.Stop)

	srv := server.NewSymbolicServer(benchSrvPort, "BenchmarkServer")
	// value is only touched from the OnRead/OnWrite callbacks, which the
	// server serialises.
	var value uint16 = 77
	srv.Server.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		if g == benchIndexGroup && o == benchOffset && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, value)
			return ads.NoError
		}
		return ads.DeviceInvalidOffset
	}
	srv.Server.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode {
		if g == benchIndexGroup && o == benchOffset && len(data) >= 2 {
			value = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceInvalidOffset
	}
	srv.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", benchRouterPort))
	if err := srv.Start(); err != nil {
		b.Fatalf("server start: %v", err)
	}
	b.Cleanup(srv.Stop)
}

// startStack brings up a router and a server registered with it, connects a
// client through the router, and returns the client. Everything is torn down
// via b.Cleanup.
func startStack(b *testing.B) *client.Client {
	b.Helper()
	startRouterAndServe(b)

	c := client.NewClient()
	c.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", benchRouterPort))
	if err := c.Connect(benchNetId, benchSrvPort); err != nil {
		b.Fatalf("client connect: %v", err)
	}
	b.Cleanup(func() { _ = c.Close() })

	return c
}

// BenchmarkEndToEndRead measures a full client → router → server read round
// trip over real TCP: the Go baseline for cross-stack read comparisons.
func BenchmarkEndToEndRead(b *testing.B) {
	c := startStack(b)
	buf := make([]byte, 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.Read(benchIndexGroup, benchOffset, buf); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEndToEndWrite measures a full client → router → server write round
// trip over real TCP.
func BenchmarkEndToEndWrite(b *testing.B) {
	c := startStack(b)
	data := []byte{0x39, 0x05}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.Write(benchIndexGroup, benchOffset, data); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEndToEndRoundTrip measures a write followed by a read-back: two
// round trips per iteration, the closest single-number proxy for request
// latency through the stack.
func BenchmarkEndToEndRoundTrip(b *testing.B) {
	c := startStack(b)
	data := []byte{0x39, 0x05}
	buf := make([]byte, 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.Write(benchIndexGroup, benchOffset, data); err != nil {
			b.Fatal(err)
		}
		if err := c.Read(benchIndexGroup, benchOffset, buf); err != nil {
			b.Fatal(err)
		}
	}
}
