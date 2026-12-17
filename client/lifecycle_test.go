package client_test

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/client"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
)

func TestClientAddress(t *testing.T) {
	c := setup(t)

	addr := c.ClientAddress()
	if addr.NetId.String() != testRouterNetId {
		t.Errorf("ClientAddress().NetId = %v, want %v", addr.NetId, testRouterNetId)
	}
	if addr.Port < ams.AmsPortClientFirst || addr.Port > ams.AmsPortClientLast {
		t.Errorf("ClientAddress().Port = %d, want router-assigned port in %d-%d",
			addr.Port, ams.AmsPortClientFirst, ams.AmsPortClientLast)
	}
}

func TestWriteAnyHelpers(t *testing.T) {
	c := setup(t)

	if err := c.WriteAny(1000, 5, []byte{0x01, 0x02, 0x03, 0x04}); err != nil {
		t.Fatalf("WriteAny: %v", err)
	}
	data, err := c.ReadAny(1000, 5, 4)
	if err != nil {
		t.Fatalf("ReadAny: %v", err)
	}
	for i, want := range []byte{0x01, 0x02, 0x03, 0x04} {
		if data[i] != want {
			t.Fatalf("ReadAny = % X, want 01 02 03 04", data)
		}
	}

	if err := c.WriteAnyString(1000, 6, "hi", 8, client.EncodingAnsi); err != nil {
		t.Fatalf("WriteAnyString: %v", err)
	}
	s, err := c.ReadAnyString(1000, 6, 16, client.EncodingAnsi)
	if err != nil {
		t.Fatalf("ReadAnyString: %v", err)
	}
	if s != "hi" {
		t.Errorf("string = %q, want %q", s, "hi")
	}
}

func TestConnectErrors(t *testing.T) {
	t.Run("InvalidNetId", func(t *testing.T) {
		c := client.NewClient()
		err := c.Connect("1.2.3", 851)
		if err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Errorf("err = %v, want parse error", err)
		}
	})

	t.Run("RouterDown", func(t *testing.T) {
		// No router is running at this point; the dial must fail cleanly.
		c := client.NewClient()
		c.SetTimeout(2 * time.Second)
		err := c.Connect(testRouterNetId, 851)
		if err == nil || !strings.Contains(err.Error(), "dial router") {
			t.Errorf("err = %v, want dial error", err)
		}
	})
}

func TestAlreadyConnected(t *testing.T) {
	c := setup(t)

	if err := c.Connect(testRouterNetId, testServerPort); err == nil ||
		!strings.Contains(err.Error(), "already connected") {
		t.Errorf("err = %v, want already-connected error", err)
	}
}

func TestCloseSemantics(t *testing.T) {
	t.Run("NotConnected", func(t *testing.T) {
		c := client.NewClient()
		if err := c.Close(); err != nil {
			t.Errorf("Close on fresh client: %v", err)
		}
		if c.IsConnected() {
			t.Error("IsConnected = true, want false")
		}
	})

	t.Run("Idempotent", func(t *testing.T) {
		c := setup(t)
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if c.IsConnected() {
			t.Error("IsConnected = true after Close")
		}
		if err := c.Close(); err != nil {
			t.Errorf("second Close: %v", err)
		}
	})
}

func TestReconnectAfterClose(t *testing.T) {
	c := setup(t)

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := c.Connect(testRouterNetId, testServerPort); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if !c.IsConnected() {
		t.Fatal("IsConnected = false after reconnect")
	}

	buf := make([]byte, 2)
	if err := c.Read(1000, 1, buf); err != nil {
		t.Fatalf("Read after reconnect: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 42 {
		t.Errorf("value = %d, want 42", got)
	}

	addr := c.ClientAddress()
	if addr.Port < ams.AmsPortClientFirst || addr.Port > ams.AmsPortClientLast {
		t.Errorf("ClientAddress().Port = %d, want dynamic range", addr.Port)
	}
}

func TestConcurrentRequests(t *testing.T) {
	c := setup(t)

	const goroutines = 8
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				if i%2 == 1 {
					// Writers hammer a symbol that does not affect the
					// readers' symbol, so results stay deterministic.
					if err := c.WriteAnyString(1000, 6, fmt.Sprintf("g%d", i), 16, client.EncodingAnsi); err != nil {
						errCh <- err
						return
					}
				}
				buf := make([]byte, 2)
				if err := c.Read(1000, 1, buf); err != nil {
					errCh <- err
					return
				}
				if got := binary.LittleEndian.Uint16(buf); got != 42 {
					errCh <- fmt.Errorf("value = %d, want 42", got)
					return
				}
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

// freeTestPort reserves a TCP port on :0 and returns it after closing the
// listener. The suites use fixed, process-global ports; tests that bind a
// listener of their own allocate dynamically instead, so repeated and
// parallel runs cannot collide on a well-known port.
func freeTestPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// TestCustomRouterPort verifies end-to-end that a router configured with the
// official optional TcpPort setting works with clients and servers pointed at
// it via SetRouterAddress.
func TestCustomRouterPort(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	routerPort := freeTestPort(t)

	dir := t.TempDir()
	cfg := fmt.Sprintf(`{
  "AmsRouter": {
    "Name": "CustomPortRouter",
    "NetId": "%s",
    "TcpPort": %d,
    "RemoteConnections": []
  }
}`, testRouterNetId, routerPort)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(cfg), 0o666); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	t.Chdir(dir)

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("start router: %v", err)
	}
	t.Cleanup(r.Stop)

	serverPort := uint16(freeTestPort(t))
	srv := server.NewServer(serverPort, "CustomPortServer")
	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 1 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, 77)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	srv.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := srv.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(srv.Stop)

	c := client.NewClient()
	c.SetTimeout(3 * time.Second)
	c.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := c.Connect(testRouterNetId, serverPort); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	buf := make([]byte, 2)
	if err := c.Read(1, 1, buf); err != nil {
		t.Fatalf("Read via custom-port router: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 77 {
		t.Errorf("value = %d, want 77", got)
	}

	// The router-assigned client address must still work for back-routing.
	addr := c.ClientAddress()
	if addr.Port < ams.AmsPortClientFirst || addr.Port > ams.AmsPortClientLast {
		t.Errorf("ClientAddress().Port = %d, want dynamic range", addr.Port)
	}
}
