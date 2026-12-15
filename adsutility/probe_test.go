package adsutility

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// listenOnLoopback starts a listener on a free loopback port and returns it.
func listenOnLoopback(t testing.TB) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

// loopbackPort extracts the port of a loopback listener address.
func loopbackPort(t testing.TB, address string) int {
	t.Helper()
	_, portString, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatalf("split address %q: %v", address, err)
	}
	port, err := strconv.Atoi(portString)
	if err != nil {
		t.Fatalf("parse port %q: %v", portString, err)
	}
	return port
}

// freeLoopbackPort reserves a free loopback port and releases it again, so a
// probe against it meets a closed port.
func freeLoopbackPort(t testing.TB) int {
	t.Helper()
	listener := listenOnLoopback(t)
	port := loopbackPort(t, listener.Addr().String())
	if err := listener.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return port
}

func TestProbeReachable(t *testing.T) {
	listener := listenOnLoopback(t)
	port := loopbackPort(t, listener.Addr().String())
	result := Probe(context.Background(), "127.0.0.1", port, time.Second)
	if !result.Reachable {
		t.Fatalf("probe = %+v, want reachable", result)
	}
	if result.Err != nil {
		t.Fatalf("probe error = %v, want none", result.Err)
	}
	if result.Port != port {
		t.Fatalf("probe port = %d, want %d", result.Port, port)
	}
	if result.Host != "127.0.0.1" {
		t.Fatalf("probe host = %q, want 127.0.0.1", result.Host)
	}
	if result.ResolveIP != "" {
		t.Fatalf("literal IP probe resolved to %q, want empty", result.ResolveIP)
	}
}

func TestProbeHostNameResolves(t *testing.T) {
	listener := listenOnLoopback(t)
	port := loopbackPort(t, listener.Addr().String())
	result := Probe(context.Background(), "localhost", port, time.Second)
	if !result.Reachable {
		t.Fatalf("localhost probe = %+v, want reachable", result)
	}
	if result.ResolveIP == "" {
		t.Fatal("localhost probe did not record a resolved IP")
	}
}

func TestProbeClosedPort(t *testing.T) {
	port := freeLoopbackPort(t)
	result := Probe(context.Background(), "127.0.0.1", port, 500*time.Millisecond)
	if result.Reachable {
		t.Fatalf("probe = %+v, want unreachable", result)
	}
	if result.Err == nil {
		t.Fatal("unreachable probe carried no error")
	}
}

func TestProbeUnresolvableHost(t *testing.T) {
	result := Probe(context.Background(), "no-such-host.invalid", ams.RouterTcpPort, 500*time.Millisecond)
	if result.Reachable {
		t.Fatalf("probe = %+v, want unreachable", result)
	}
	if result.Err == nil {
		t.Fatal("unreachable probe carried no error")
	}
}

func TestProbeContextCancel(t *testing.T) {
	listener := listenOnLoopback(t)
	port := loopbackPort(t, listener.Addr().String())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := Probe(ctx, "127.0.0.1", port, time.Second)
	if result.Reachable {
		t.Fatalf("cancelled probe = %+v, want unreachable", result)
	}
	if result.Err == nil {
		t.Fatal("cancelled probe carried no error")
	}
}

func TestProbeAll(t *testing.T) {
	listener := listenOnLoopback(t)
	port := loopbackPort(t, listener.Addr().String())
	// 127.0.0.2 is loopback too, but nothing listens on the port there.
	results := ProbeAll(context.Background(),
		[]string{"127.0.0.1", "127.0.0.2"}, port, time.Second, 2)
	if len(results) != 2 {
		t.Fatalf("result count = %d, want 2", len(results))
	}
	if !results["127.0.0.1"].Reachable {
		t.Fatalf("live host unreachable: %+v", results["127.0.0.1"])
	}
	if results["127.0.0.2"].Reachable {
		t.Fatalf("dead host reachable: %+v", results["127.0.0.2"])
	}
}

func TestProbeAllEmpty(t *testing.T) {
	results := ProbeAll(context.Background(), nil, 0, 0, 0)
	if len(results) != 0 {
		t.Fatalf("empty probe returned %d results", len(results))
	}
}

func TestProbeDefaultPort(t *testing.T) {
	// Port zero selects the standard router port.
	result := Probe(context.Background(), "127.0.0.1", 0, 200*time.Millisecond)
	if result.Port != ams.RouterTcpPort {
		t.Fatalf("default port = %d, want %d", result.Port, ams.RouterTcpPort)
	}
}

func BenchmarkProbe(b *testing.B) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	drainAccepts(listener)
	port := loopbackPort(b, listener.Addr().String())
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if result := Probe(ctx, "127.0.0.1", port, time.Second); !result.Reachable {
			b.Fatal("probe unreachable in benchmark")
		}
	}
}

func BenchmarkProbeAll(b *testing.B) {
	// Bind all interfaces so every 127.0.0.x probe below succeeds.
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		b.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	drainAccepts(listener)
	port := loopbackPort(b, listener.Addr().String())
	hosts := []string{"127.0.0.1", "127.0.0.2", "127.0.0.3", "127.0.0.4"}
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		results := ProbeAll(ctx, hosts, port, time.Second, 4)
		if len(results) != len(hosts) {
			b.Fatalf("result count = %d, want %d", len(results), len(hosts))
		}
	}
}

// drainAccepts accepts and closes connections until the listener fails, so
// benchmark dials never fill the accept queue.
func drainAccepts(listener net.Listener) {
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
}
