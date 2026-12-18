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
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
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
// Everything is torn down via tb.Cleanup. The router reads settings.json from
// the working directory, so the caller chdirs into a temp dir for its
// lifetime. The server answers raw uint16 reads/writes on the benchmark index
// group/offset. It returns the server for callers that need to trigger
// server-side changes.
func startRouterAndServe(tb testing.TB) *server.SymbolicServer {
	return startRouterAndServeRemotes(tb, "")
}

// startRouterAndServeRemotes is startRouterAndServe with a RemoteConnections
// JSON array injected (empty selects none). Cross-stack harnesses that
// connect without a PortConnect handshake need their NetId configured as a
// remote so the router adopts their link by source IP.
func startRouterAndServeRemotes(tb testing.TB, remoteConnections string) *server.SymbolicServer {
	tb.Helper()

	logger.GetLogger(tb.TempDir(), 7)

	work := tb.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		tb.Fatalf("getwd: %v", err)
	}
	tb.Cleanup(func() { _ = os.Chdir(origDir) })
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
		tb.Fatalf("write settings: %v", err)
	}
	if err := os.Chdir(work); err != nil {
		tb.Fatalf("chdir: %v", err)
	}

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		tb.Fatalf("router start: %v", err)
	}
	tb.Cleanup(r.Stop)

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
	// OnReadWrite echoes the write payload into the read buffer; it does not
	// touch the shared value, so the ReadWrite benchmark stays independent of
	// the Read/Write state.
	srv.Server.OnReadWrite = func(g, o uint32, readData, writeData []byte) ads.ErrorCode {
		if g == benchIndexGroup && o == benchOffset && len(readData) >= len(writeData) {
			copy(readData, writeData)
			return ads.NoError
		}
		return ads.DeviceInvalidOffset
	}
	srv.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", benchRouterPort))
	if err := srv.Start(); err != nil {
		tb.Fatalf("server start: %v", err)
	}
	tb.Cleanup(srv.Stop)
	return srv
}

// startStack brings up a router and a server registered with it, connects a
// client through the router, and returns the client. Everything is torn down
// via b.Cleanup.
func startStack(b *testing.B) *client.Client {
	b.Helper()
	c, _ := startStackWithServer(b)
	return c
}

// startStackWithServer is startStack but also returns the server, for
// benchmarks that need to trigger server-side changes (notification pushes).
func startStackWithServer(b *testing.B) (*client.Client, *server.SymbolicServer) {
	b.Helper()
	srv := startRouterAndServe(b)

	c := client.NewClient()
	c.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", benchRouterPort))
	if err := c.Connect(benchNetId, benchSrvPort); err != nil {
		b.Fatalf("client connect: %v", err)
	}
	b.Cleanup(func() { _ = c.Close() })

	return c, srv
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

// BenchmarkEndToEndReadDeviceInfo measures the Read Device Info (0x0001) round
// trip: the server answers with its name and version.
func BenchmarkEndToEndReadDeviceInfo(b *testing.B) {
	c := startStack(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.ReadDeviceInfo(); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEndToEndReadState measures the Read State (0x0004) round trip: the
// server reports its ADS state and device state.
func BenchmarkEndToEndReadState(b *testing.B) {
	c := startStack(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.ReadState(); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEndToEndWriteControl measures the Write Control (0x0005) round
// trip. Each iteration writes the same valid state and no state-change
// notification is registered, so this measures the command round trip only.
func BenchmarkEndToEndWriteControl(b *testing.B) {
	c := startStack(b)
	state := ams.StateInfo{AdsState: ads.STATE_RUN, DeviceState: 0}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.WriteControl(state); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEndToEndReadWrite measures the Read Write (0x0009) round trip: one
// command that writes writeData and reads the response in a single request.
func BenchmarkEndToEndReadWrite(b *testing.B) {
	c := startStack(b)
	readBuf := make([]byte, 2)
	writeData := []byte{0x39, 0x05}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.ReadWrite(benchIndexGroup, benchOffset, readBuf, writeData); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEndToEndAddDeviceNotification measures the Add Device Notification
// (0x0006) round trip. Every registration is deleted right afterwards (outside
// the timed region) so repeated iterations cannot leak server-side
// notifications.
func BenchmarkEndToEndAddDeviceNotification(b *testing.B) {
	c := startStack(b)
	var handler client.NotificationHandler = func(client.DeviceNotification) {}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		handle, err := c.AddDeviceNotification(benchIndexGroup, benchOffset, 2,
			ads.AdsTransServerOnCha, 0, 0, handler)
		if err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		if err := c.DeleteDeviceNotification(handle); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

// BenchmarkEndToEndDeleteDeviceNotification measures the Delete Device
// Notification (0x0007) round trip. Each iteration registers a fresh
// notification as untimed setup and times only its deletion.
func BenchmarkEndToEndDeleteDeviceNotification(b *testing.B) {
	c := startStack(b)
	var handler client.NotificationHandler = func(client.DeviceNotification) {}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		handle, err := c.AddDeviceNotification(benchIndexGroup, benchOffset, 2,
			ads.AdsTransServerOnCha, 0, 0, handler)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := c.DeleteDeviceNotification(handle); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
	}
}

// BenchmarkEndToEndDeviceNotificationPush measures the Device Notification
// push (0x0008) delivery path end to end: the server detects a state change,
// builds the official stamp-format sample, pushes it through the router, and
// the client dispatches it to the handler. The change is triggered server-side
// (SetDeviceState) so the number isolates the push instead of bundling in a
// request that causes it; the device word alternates every iteration so every
// iteration pushes.
func BenchmarkEndToEndDeviceNotificationPush(b *testing.B) {
	c, srv := startStackWithServer(b)

	pushed := make(chan time.Time, 1)
	handler := func(client.DeviceNotification) {
		select {
		case pushed <- time.Now():
		default:
		}
	}
	handle, err := c.AddDeviceNotification(uint32(ads.IndexGroupDeviceData), 0, 4,
		ads.AdsTransServerOnCha, 0, 0, handler)
	if err != nil {
		b.Fatalf("register state notification: %v", err)
	}
	b.Cleanup(func() { _ = c.DeleteDeviceNotification(handle) })

	// Reused timer: the push must arrive, but a hang should fail the
	// benchmark rather than block it forever.
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.Server.SetDeviceState(uint16(1 + i%2))
		if !timeout.Stop() {
			select {
			case <-timeout.C:
			default:
			}
		}
		timeout.Reset(5 * time.Second)
		select {
		case <-pushed:
		case <-timeout.C:
			b.Fatalf("iteration %d: notification push not delivered", i)
		}
	}
}
