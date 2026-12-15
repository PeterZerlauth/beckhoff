// Package integration contains end-to-end tests that run the full stack —
// router, server and client — together over real TCP connections, the router
// started from a real settings.json on a non-default TcpPort (48898 is off
// limits: the client package's tests bind it).
package integration

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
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

const (
	testNetId = "192.168.1.20.1.1"

	// routerPort is the TCP port the test router listens on (official
	// appsettings.json "TcpPort" setting). Deliberately not the standard
	// 48898 — see the package doc.
	routerPort = 48899

	serverPort1 = 25000
	serverPort2 = 25001
)

// startRouter writes an official-schema settings.json into a temp dir,
// switches the test into it (router.Start reads ./settings.json) and starts
// the router on the configured TcpPort.
func startRouter(t *testing.T) {
	t.Helper()

	// The logger is a process-wide singleton; point it at a temp dir before
	// the router or any server initialises it.
	logger.GetLogger(t.TempDir(), 7)

	dir := t.TempDir()
	cfg := fmt.Sprintf(`{
  "AmsRouter": {
    "Name": "IntegrationTestRouter",
    "NetId": %q,
    "TcpPort": %d,
    "RemoteConnections": []
  }
}`, testNetId, routerPort)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(cfg), 0o666); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	t.Chdir(dir)

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("start router: %v", err)
	}
	t.Cleanup(r.Stop)
}

// installTestData wires the fixed test-data callbacks used by both the plain
// and the symbolic test servers:
//
//	(1,1) uint16  → value
//	(1,3)         → ReadWrite doubling (read = write * 2)
//	(1,5) uint32  → last written value
//	(1,6) string  → last written string (16-byte buffer, NUL padded)
//	(1,7) uint16  → last written value (writable symbol for notifications)
//
// Everything else returns DeviceSymbolNotFound.
func installTestData(srv *server.Server, value uint16) {
	var written uint32      // only touched from callbacks, which the server serialises
	var writable uint16     // "
	var writtenStr [16]byte // "

	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		switch {
		case indexGroup == 1 && indexOffset == 1 && len(buf) >= 2:
			binary.LittleEndian.PutUint16(buf, value)
			return ads.NoError
		case indexGroup == 1 && indexOffset == 5 && len(buf) >= 4:
			binary.LittleEndian.PutUint32(buf, written)
			return ads.NoError
		case indexGroup == 1 && indexOffset == 6 && len(buf) >= len(writtenStr):
			copy(buf, writtenStr[:])
			return ads.NoError
		case indexGroup == 1 && indexOffset == 7 && len(buf) >= 2:
			binary.LittleEndian.PutUint16(buf, writable)
			return ads.NoError
		default:
			return ads.DeviceSymbolNotFound
		}
	}
	srv.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		switch {
		case indexGroup == 1 && indexOffset == 5 && len(data) >= 4:
			written = binary.LittleEndian.Uint32(data)
			return ads.NoError
		case indexGroup == 1 && indexOffset == 6 && len(data) <= len(writtenStr):
			copy(writtenStr[:], data)
			return ads.NoError
		case indexGroup == 1 && indexOffset == 7 && len(data) >= 2:
			writable = binary.LittleEndian.Uint16(data)
			return ads.NoError
		default:
			return ads.DeviceSymbolNotFound
		}
	}
	srv.OnReadWrite = func(indexGroup, indexOffset uint32, readData, writeData []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 3 && len(readData) >= 2 && len(writeData) >= 2 {
			binary.LittleEndian.PutUint16(readData, binary.LittleEndian.Uint16(writeData)*2)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
}

// startServer starts an ADS server at the given AMS port with the fixed test
// data (see installTestData).
func startServer(t *testing.T, port uint16, name string, value uint16) *server.Server {
	t.Helper()

	srv := server.NewServer(port, name)
	installTestData(srv, value)

	srv.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := srv.Start(); err != nil {
		t.Fatalf("start server %s: %v", name, err)
	}
	t.Cleanup(srv.Stop)
	return srv
}

// startSymbolicServer starts a SymbolicServer at the given AMS port with the
// fixed test data plus a set of named symbols mapping onto it:
//
//	MAIN.nValue     → (1,1) uint16  value
//	MAIN.nCounter   → (1,5) uint32  last written value
//	MAIN.sGreeting  → (1,6) string  last written string
//	MAIN.nTrigger   → (1,7) uint16  writable (notifications)
func startSymbolicServer(t *testing.T, port uint16, name string, value uint16) *server.SymbolicServer {
	t.Helper()

	ss := server.NewSymbolicServer(port, name)
	installTestData(ss.Server, value)

	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nValue", IndexGroup: 1, IndexOffset: 1,
		Size: 2, DataType: ads.DtInt16, Type: "INT", Comment: "the value",
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 5,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.sGreeting", IndexGroup: 1, IndexOffset: 6,
		Size: 16, DataType: ads.DtString, Type: "STRING",
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nTrigger", IndexGroup: 1, IndexOffset: 7,
		Size: 2, DataType: ads.DtInt16, Type: "INT",
	})

	ss.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := ss.Start(); err != nil {
		t.Fatalf("start symbolic server %s: %v", name, err)
	}
	t.Cleanup(ss.Stop)
	return ss
}

// connectClient connects a client to the device at the given AMS port
// through the test router.
func connectClient(t *testing.T, port uint16) *client.Client {
	t.Helper()

	c := client.NewClient()
	c.SetTimeout(3 * time.Second)
	c.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := c.Connect(testNetId, port); err != nil {
		t.Fatalf("connect client to port %d: %v", port, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestRouterServerClient is the headline end-to-end scenario: a router
// started from a config file, an ADS server and a client talking to it over
// TCP. It walks the full client API surface through the real stack.
func TestRouterServerClient(t *testing.T) {
	startRouter(t)
	startServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	t.Run("ReadDeviceInfo", func(t *testing.T) {
		info, err := c.ReadDeviceInfo()
		if err != nil {
			t.Fatalf("ReadDeviceInfo: %v", err)
		}
		if info.Name != "PLC-1" {
			t.Errorf("Name = %q, want %q", info.Name, "PLC-1")
		}
		if info.Version.Major != 1 || info.Version.Minor != 2 || info.Version.Build != 3 {
			t.Errorf("Version = %+v, want 1.2.3", info.Version)
		}
	})

	t.Run("ReadState", func(t *testing.T) {
		state, err := c.ReadState()
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		if state.AdsState != ads.STATE_RUN {
			t.Errorf("AdsState = %d, want STATE_RUN (%d)", state.AdsState, ads.STATE_RUN)
		}
	})

	t.Run("Read", func(t *testing.T) {
		buf := make([]byte, 2)
		if err := c.Read(1, 1, buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got := binary.LittleEndian.Uint16(buf); got != 42 {
			t.Errorf("value = %d, want 42", got)
		}
	})

	t.Run("WriteReadRoundTrip", func(t *testing.T) {
		if err := c.Write(1, 5, []byte{0x78, 0x56, 0x34, 0x12}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		buf := make([]byte, 4)
		if err := c.Read(1, 5, buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got := binary.LittleEndian.Uint32(buf); got != 0x12345678 {
			t.Errorf("value = 0x%08X, want 0x12345678", got)
		}
	})

	t.Run("ReadWrite", func(t *testing.T) {
		read := make([]byte, 2)
		write := []byte{0x15, 0x00} // 21
		if err := c.ReadWrite(1, 3, read, write); err != nil {
			t.Fatalf("ReadWrite: %v", err)
		}
		if got := binary.LittleEndian.Uint16(read); got != 42 {
			t.Errorf("result = %d, want 42 (21 * 2)", got)
		}
	})

	t.Run("WriteControlStateChange", func(t *testing.T) {
		if err := c.WriteControl(client.StateInfo{AdsState: ads.STATE_STOP}); err != nil {
			t.Fatalf("WriteControl STOP: %v", err)
		}
		state, err := c.ReadState()
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		if state.AdsState != ads.STATE_STOP {
			t.Errorf("AdsState = %d, want STATE_STOP (%d)", state.AdsState, ads.STATE_STOP)
		}

		// Back to RUN, so later tests see the default state.
		if err := c.WriteControl(client.StateInfo{AdsState: ads.STATE_RUN}); err != nil {
			t.Fatalf("WriteControl RUN: %v", err)
		}
	})

	t.Run("ServerErrorCode", func(t *testing.T) {
		err := c.Read(9999, 0, make([]byte, 2))
		var se *client.StatusError
		if !errors.As(err, &se) {
			t.Fatalf("err = %v, want *client.StatusError", err)
		}
		if se.Code != ads.DeviceSymbolNotFound {
			t.Errorf("Code = 0x%04X, want DeviceSymbolNotFound (0x%04X)", uint32(se.Code), uint32(ads.DeviceSymbolNotFound))
		}
	})

	t.Run("Addresses", func(t *testing.T) {
		// Target side: the server's AMS port.
		if addr := c.Address(); addr.Port != serverPort1 {
			t.Errorf("Address().Port = %d, want %d", addr.Port, serverPort1)
		}
		if addr := c.Address(); addr.NetId.String() != testNetId {
			t.Errorf("Address().NetId = %v, want %v", addr.NetId, testNetId)
		}
		// Source side: a router-assigned dynamic port.
		addr := c.ClientAddress()
		if addr.NetId.String() != testNetId {
			t.Errorf("ClientAddress().NetId = %v, want %v", addr.NetId, testNetId)
		}
		if addr.Port < ams.AmsPortClientFirst || addr.Port > ams.AmsPortClientLast {
			t.Errorf("ClientAddress().Port = %d, want %d-%d",
				addr.Port, ams.AmsPortClientFirst, ams.AmsPortClientLast)
		}
	})
}

// TestMultipleServersMultipleClients verifies that one router hosts several
// servers and several clients at once: every client reaches its own server,
// gets a distinct router-assigned AMS port, and concurrent access is safe.
func TestMultipleServersMultipleClients(t *testing.T) {
	startRouter(t)
	startServer(t, serverPort1, "PLC-1", 111)
	startServer(t, serverPort2, "PLC-2", 222)

	c1 := connectClient(t, serverPort1)
	c2 := connectClient(t, serverPort1) // second client on the same server
	c3 := connectClient(t, serverPort2)

	// Every client gets a distinct AMS port from the dynamic range.
	seen := make(map[uint16]bool, 3)
	for i, c := range []*client.Client{c1, c2, c3} {
		addr := c.ClientAddress()
		if addr.Port < ams.AmsPortClientFirst || addr.Port > ams.AmsPortClientLast {
			t.Errorf("client %d port %d outside dynamic range", i, addr.Port)
		}
		if seen[addr.Port] {
			t.Errorf("client %d duplicate AMS port %d", i, addr.Port)
		}
		seen[addr.Port] = true
	}

	// Isolation: each client sees its own server's data and identity.
	buf := make([]byte, 2)
	if err := c1.Read(1, 1, buf); err != nil {
		t.Fatalf("c1 read: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 111 {
		t.Errorf("c1 value = %d, want 111", got)
	}
	if err := c3.Read(1, 1, buf); err != nil {
		t.Fatalf("c3 read: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 222 {
		t.Errorf("c3 value = %d, want 222", got)
	}

	info3, err := c3.ReadDeviceInfo()
	if err != nil {
		t.Fatalf("c3 ReadDeviceInfo: %v", err)
	}
	if info3.Name != "PLC-2" {
		t.Errorf("c3 device = %q, want PLC-2", info3.Name)
	}

	// Concurrency: several clients hammering one server at the same time.
	const rounds = 20
	var wg sync.WaitGroup
	errCh := make(chan error, 2*rounds)
	for _, c := range []*client.Client{c1, c2} {
		wg.Add(1)
		go func(c *client.Client) {
			defer wg.Done()
			for j := 0; j < rounds; j++ {
				b := make([]byte, 2)
				if err := c.Read(1, 1, b); err != nil {
					errCh <- fmt.Errorf("read: %w", err)
					return
				}
				if got := binary.LittleEndian.Uint16(b); got != 111 {
					errCh <- fmt.Errorf("value = %d, want 111", got)
					return
				}
				// Interleaved writes to a shared symbol must not corrupt
				// concurrent readers of other symbols.
				if err := c.Write(1, 5, []byte{byte(j), 0, 0, 0}); err != nil {
					errCh <- fmt.Errorf("write: %w", err)
					return
				}
			}
		}(c)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

// TestServerRestart verifies recovery through the router: when a server dies
// its route disappears and reads fail; when a new server takes over the same
// AMS port, the already-connected client keeps working without a reconnect,
// because the router re-routes by NetId + AMS port.
func TestServerRestart(t *testing.T) {
	startRouter(t)
	srv1 := startServer(t, serverPort1, "PLC-1", 42)

	c := client.NewClient()
	c.SetTimeout(time.Second) // short: the dead-server read must fail fast
	c.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := c.Connect(testNetId, serverPort1); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	// Sanity: reads work against the live server.
	buf := make([]byte, 2)
	if err := c.Read(1, 1, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 42 {
		t.Fatalf("value = %d, want 42", got)
	}

	// Kill the server; its route vanishes from the router.
	srv1.Stop()

	// The next read must fail — and the client connection itself survives,
	// because only the server side died.
	if err := c.Read(1, 1, buf); err == nil {
		t.Error("read against dead server should fail")
	}
	if !c.IsConnected() {
		t.Error("IsConnected = false after server died, want true (router connection unaffected)")
	}

	// A new server takes over the same AMS port...
	srv2 := startServer(t, serverPort1, "PLC-1-restarted", 77)
	if srv2 == nil {
		t.Fatal("startServer returned nil")
	}

	// ...and the SAME client keeps working — no reconnect needed.
	if err := c.Read(1, 1, buf); err != nil {
		t.Fatalf("read after server restart: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 77 {
		t.Errorf("value = %d, want 77", got)
	}

	info, err := c.ReadDeviceInfo()
	if err != nil {
		t.Fatalf("ReadDeviceInfo after restart: %v", err)
	}
	if info.Name != "PLC-1-restarted" {
		t.Errorf("device = %q, want PLC-1-restarted", info.Name)
	}

	// A fresh client works too.
	c2 := connectClient(t, serverPort1)
	if err := c2.Read(1, 1, buf); err != nil {
		t.Fatalf("fresh client read: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 77 {
		t.Errorf("fresh client value = %d, want 77", got)
	}
}

// TestServerRestartResurrect verifies the Resurrect flow end to end: a
// notification registered before the server restart is gone afterwards (the
// server dropped it with the route), Resurrect re-applies it, and samples
// flow again on the fresh handle.
func TestServerRestartResurrect(t *testing.T) {
	startRouter(t)
	srv1 := startServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	notes := make(chan client.DeviceNotification, 4)
	oldH, err := c.AddDeviceNotification(1, 7, 2, ads.AdsTransServerOnCha, 0, 0,
		func(n client.DeviceNotification) { notes <- n })
	if err != nil {
		t.Fatalf("AddDeviceNotification: %v", err)
	}

	// Sanity: the write pushes a sample on the original handle.
	if err := c.Write(1, 7, []byte{0x39, 0x00}); err != nil { // 57
		t.Fatalf("Write: %v", err)
	}
	select {
	case n := <-notes:
		if n.Handle != oldH {
			t.Errorf("Handle = %d, want %d", n.Handle, oldH)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification before the restart")
	}

	// Restart the server on the same AMS port; the client connection
	// survives, but the server-side notification is gone.
	srv1.Stop()
	srv2 := startServer(t, serverPort1, "PLC-1-restarted", 77)
	if srv2 == nil {
		t.Fatal("startServer returned nil")
	}

	// Resurrect re-applies the registration and maps the old handle to the
	// fresh one.
	mapping, err := c.Resurrect()
	if err != nil {
		t.Fatalf("Resurrect: %v", err)
	}
	newH, ok := mapping[oldH]
	if !ok || newH == 0 {
		t.Fatalf("mapping = %v, want old %d re-registered", mapping, oldH)
	}

	// Samples flow again on the fresh handle.
	if err := c.Write(1, 7, []byte{0x3A, 0x00}); err != nil { // 58
		t.Fatalf("Write after resurrect: %v", err)
	}
	select {
	case n := <-notes:
		if n.Handle != newH {
			t.Errorf("Handle = %d, want new %d", n.Handle, newH)
		}
		if len(n.Data) < 2 || binary.LittleEndian.Uint16(n.Data) != 58 {
			t.Errorf("Data = % X, want sample 58", n.Data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after resurrect")
	}
}

// TestRouterUnreachable verifies that servers and clients fail cleanly (and
// fast) when no router is listening.
func TestRouterUnreachable(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	// Grab a port that is guaranteed closed: listen, note the address,
	// release it immediately.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	deadAddr := ln.Addr().String()
	ln.Close()

	t.Run("ServerStartFails", func(t *testing.T) {
		srv := server.NewServer(serverPort1, "Orphan")
		srv.SetRouterAddress(deadAddr)
		if err := srv.Start(); err == nil {
			t.Error("server should fail to start without a router")
			srv.Stop()
		}
	})

	t.Run("ClientConnectFails", func(t *testing.T) {
		c := client.NewClient()
		c.SetTimeout(2 * time.Second)
		c.SetRouterAddress(deadAddr)
		err := c.Connect(testNetId, serverPort1)
		if err == nil || !strings.Contains(err.Error(), "dial router") {
			t.Errorf("Connect err = %v, want dial router error", err)
		}
		if c.IsConnected() {
			t.Error("IsConnected = true after failed connect")
		}
	})
}

// TestDeviceNotifications verifies the complete notification flow over the
// real stack: the client registers an on-change notification, the server
// pushes samples (command 0x0008) when the monitored data is written, and
// deleting the notification stops the stream.
func TestDeviceNotifications(t *testing.T) {
	startRouter(t)
	startServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	notes := make(chan client.DeviceNotification, 16)
	handle, err := c.AddDeviceNotification(1, 7, 2, ads.AdsTransServerOnCha, 0, 0,
		func(n client.DeviceNotification) { notes <- n })
	if err != nil {
		t.Fatalf("AddDeviceNotification: %v", err)
	}
	if handle == 0 {
		t.Fatal("notification handle = 0, want non-zero")
	}

	// Writing a new value must push one sample.
	if err := c.Write(1, 7, []byte{0x39, 0x00}); err != nil { // 57
		t.Fatalf("Write: %v", err)
	}
	select {
	case n := <-notes:
		if n.Handle != handle {
			t.Errorf("Handle = %d, want %d", n.Handle, handle)
		}
		if len(n.Data) < 2 || binary.LittleEndian.Uint16(n.Data) != 57 {
			t.Errorf("Data = % X, want sample 57", n.Data)
		}
		if n.Timestamp.IsZero() || n.Timestamp.Year() < 2020 {
			t.Errorf("Timestamp = %v, want a sane time", n.Timestamp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after write")
	}

	// Writing the same value again must NOT push (on-change semantics).
	if err := c.Write(1, 7, []byte{0x39, 0x00}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	select {
	case n := <-notes:
		t.Fatalf("unexpected notification for unchanged value: % X", n.Data)
	case <-time.After(300 * time.Millisecond):
	}

	// A different value pushes again.
	if err := c.Write(1, 7, []byte{0x3A, 0x00}); err != nil { // 58
		t.Fatalf("Write: %v", err)
	}
	select {
	case n := <-notes:
		if len(n.Data) < 2 || binary.LittleEndian.Uint16(n.Data) != 58 {
			t.Errorf("Data = % X, want sample 58", n.Data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after second write")
	}

	// Deleting the notification stops the stream.
	if err := c.DeleteDeviceNotification(handle); err != nil {
		t.Fatalf("DeleteDeviceNotification: %v", err)
	}
	if err := c.Write(1, 7, []byte{0x3B, 0x00}); err != nil { // 59
		t.Fatalf("Write: %v", err)
	}
	select {
	case n := <-notes:
		t.Fatalf("notification received after delete: % X", n.Data)
	case <-time.After(300 * time.Millisecond):
	}

	// Deleting an unknown handle must surface the server's error code —
	// the official DeviceNotifyHandleInvalid.
	err = c.DeleteDeviceNotification(9999)
	var se *client.StatusError
	if !errors.As(err, &se) || se.Code != ads.DeviceNotifyHandleInvalid {
		t.Errorf("delete unknown handle: err = %v, want DeviceNotifyHandleInvalid", err)
	}
}

// TestDeviceNotificationCycle verifies the cycle transmission mode: samples
// are pushed every cycle time without any writes in between.
func TestDeviceNotificationCycle(t *testing.T) {
	startRouter(t)
	startServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	notes := make(chan client.DeviceNotification, 16)
	_, err := c.AddDeviceNotification(1, 1, 2, ads.AdsTransServerCycle, 0, 100*time.Millisecond,
		func(n client.DeviceNotification) { notes <- n })
	if err != nil {
		t.Fatalf("AddDeviceNotification: %v", err)
	}

	// Without any writes, at least two samples must arrive within 2 seconds.
	seen := 0
	deadline := time.After(2 * time.Second)
	for seen < 2 {
		select {
		case n := <-notes:
			if len(n.Data) < 2 || binary.LittleEndian.Uint16(n.Data) != 42 {
				t.Errorf("cycle sample = % X, want 42", n.Data)
			}
			seen++
		case <-deadline:
			t.Fatalf("only %d cycle notifications in 2s, want >= 2", seen)
		}
	}
}

// TestAnyAccessHelpers verifies the client's "any" access helpers
// (ReadAny/WriteAny/ReadAnyString/WriteAnyString — the C# raw byte and
// string access without symbol type info) over the real stack.
func TestAnyAccessHelpers(t *testing.T) {
	startRouter(t)
	startServer(t, serverPort1, "PLC-1", 42)
	c := connectClient(t, serverPort1)

	// ReadAny returns a fresh buffer with the raw bytes.
	data, err := c.ReadAny(1, 1, 2)
	if err != nil {
		t.Fatalf("ReadAny: %v", err)
	}
	if got := binary.LittleEndian.Uint16(data); got != 42 {
		t.Errorf("ReadAny value = %d, want 42", got)
	}

	// WriteAny + ReadAny round-trip on the uint32 symbol.
	if err := c.WriteAny(1, 5, []byte{0xEF, 0xCD, 0xAB, 0x90}); err != nil {
		t.Fatalf("WriteAny: %v", err)
	}
	data, err = c.ReadAny(1, 5, 4)
	if err != nil {
		t.Fatalf("ReadAny: %v", err)
	}
	if got := binary.LittleEndian.Uint32(data); got != 0x90ABCDEF {
		t.Errorf("ReadAny value = 0x%08X, want 0x90ABCDEF", got)
	}

	// WriteAnyString + ReadAnyString round-trip on the string symbol; the
	// read trims the NUL padding of the 16-byte buffer.
	if err := c.WriteAnyString(1, 6, "HELLO", 16, client.EncodingAnsi); err != nil {
		t.Fatalf("WriteAnyString: %v", err)
	}
	s, err := c.ReadAnyString(1, 6, 16, client.EncodingAnsi)
	if err != nil {
		t.Fatalf("ReadAnyString: %v", err)
	}
	if s != "HELLO" {
		t.Errorf("ReadAnyString = %q, want HELLO", s)
	}

	// Reading an unknown symbol surfaces the server's error code.
	if _, err := c.ReadAny(9999, 0, 4); err == nil {
		t.Error("ReadAny on unknown symbol should fail")
	}
}

// TestWStringSymbolEndToEnd verifies the WSTRING round trip over the full
// stack: the client writes a Go string into a fixed-size WSTRING symbol and
// reads it back decoded — via the symbol path (WriteStringByName /
// ReadValueByName) and via the raw-address any-string helpers with
// EncodingUnicode. The server stores the value as UTF-16LE, the official
// WSTRING wire format (WSTRING(13) = 28 bytes: 13 code units + terminator).
func TestWStringSymbolEndToEnd(t *testing.T) {
	startRouter(t)

	const wstrSize = 28 // WSTRING(13)
	srv := server.NewSymbolicServer(serverPort1, "PLC-W")
	var wstr [wstrSize]byte
	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 100 && len(buf) >= len(wstr) {
			copy(buf, wstr[:])
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	srv.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		if indexGroup == 1 && indexOffset == 100 && len(data) <= len(wstr) {
			copy(wstr[:], data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.sWStr", IndexGroup: 1, IndexOffset: 100,
		Size: wstrSize, DataType: ads.DtWString, Type: "WSTRING(13)",
	})
	srv.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := srv.Start(); err != nil {
		t.Fatalf("start WSTRING server: %v", err)
	}
	t.Cleanup(srv.Stop)

	c := connectClient(t, serverPort1)

	// Symbol path: write a Go string, read it back decoded.
	if err := c.WriteStringByName("MAIN.sWStr", "grüezi"); err != nil {
		t.Fatalf("WriteStringByName: %v", err)
	}
	v, err := c.ReadValueByName("MAIN.sWStr")
	if err != nil {
		t.Fatalf("ReadValueByName: %v", err)
	}
	if v != "grüezi" {
		t.Errorf("ReadValueByName = %v, want %q", v, "grüezi")
	}

	// Raw-address path: the any-string helpers with EncodingUnicode.
	if err := c.WriteAnyString(1, 100, "tc", 13, client.EncodingUnicode); err != nil {
		t.Fatalf("WriteAnyString: %v", err)
	}
	s, err := c.ReadAnyString(1, 100, wstrSize, client.EncodingUnicode)
	if err != nil {
		t.Fatalf("ReadAnyString: %v", err)
	}
	if s != "tc" {
		t.Errorf("ReadAnyString = %q, want %q", s, "tc")
	}
}

// TestConnectAddressDirect verifies the ConnectAddress form (an explicit
// ams.Address, mirroring C# Connect(AmsAddress)) rather than the NetId
// string form used by Connect.
func TestConnectAddressDirect(t *testing.T) {
	startRouter(t)
	startServer(t, serverPort1, "PLC-1", 42)

	netid, err := ams.ParseNetId(testNetId)
	if err != nil {
		t.Fatalf("ParseNetId: %v", err)
	}

	c := client.NewClient()
	c.SetTimeout(3 * time.Second)
	c.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := c.ConnectAddress(ams.Address{NetId: netid, Port: serverPort1}); err != nil {
		t.Fatalf("ConnectAddress: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	buf := make([]byte, 2)
	if err := c.Read(1, 1, buf); err != nil {
		t.Fatalf("read after ConnectAddress: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 42 {
		t.Errorf("value = %d, want 42", got)
	}
}

// TestServerCloseMethod verifies Server.Close — the lighter teardown as
// opposed to Stop: it releases the server's route so reads fail, keeps the
// client's own router connection up, and is safe to call repeatedly (the
// fixture cleanup also calls Stop afterwards).
func TestServerCloseMethod(t *testing.T) {
	startRouter(t)
	srv := startServer(t, serverPort1, "PLC-1", 42)

	c := client.NewClient()
	c.SetTimeout(time.Second) // short: the post-close read must fail fast
	c.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := c.Connect(testNetId, serverPort1); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	buf := make([]byte, 2)
	if err := c.Read(1, 1, buf); err != nil {
		t.Fatalf("read before close: %v", err)
	}

	// Close releases the route: reads now fail (the router drops packets to
	// a vanished destination), while the client's router connection stays up.
	srv.Close()
	if err := c.Read(1, 1, buf); err == nil {
		t.Error("read after server Close should fail")
	}
	if !c.IsConnected() {
		t.Error("IsConnected = false after server Close, want true")
	}

	// Close is idempotent; a second call (followed by Stop via the fixture
	// cleanup) must not panic.
	srv.Close()
}

// TestSymbolicServerEndToEnd verifies name-based symbol access over the full
// stack: a SymbolicServer (router + server + client) resolved and read/written
// by name, plus a device notification registered by symbol name.
func TestSymbolicServerEndToEnd(t *testing.T) {
	startRouter(t)
	ss := startSymbolicServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	t.Run("SymbolInfoByName", func(t *testing.T) {
		info, err := c.SymbolInfoByName("MAIN.nValue")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		if info.Name != "MAIN.nValue" || info.Type != "INT" || info.Comment != "the value" {
			t.Errorf("info = %+v, want name/type/comment mismatch", info)
		}
		if info.IndexGroup != 1 || info.IndexOffset != 1 || info.Size != 2 || info.DataType != ads.DtInt16 {
			t.Errorf("info = %+v, want (1,1) size 2 DtInt16", info)
		}
	})

	t.Run("ReadByName", func(t *testing.T) {
		buf, err := c.ReadByNameAny("MAIN.nValue", 2)
		if err != nil {
			t.Fatalf("ReadByName: %v", err)
		}
		if got := binary.LittleEndian.Uint16(buf); got != 42 {
			t.Errorf("value = %d, want 42", got)
		}
	})

	t.Run("WriteReadByNameRoundTrip", func(t *testing.T) {
		if err := c.WriteByName("MAIN.nCounter", []byte{0xEF, 0xCD, 0xAB, 0x90}); err != nil {
			t.Fatalf("WriteByName: %v", err)
		}
		buf, err := c.ReadByNameAny("MAIN.nCounter", 4)
		if err != nil {
			t.Fatalf("ReadByName: %v", err)
		}
		if got := binary.LittleEndian.Uint32(buf); got != 0x90ABCDEF {
			t.Errorf("value = 0x%08X, want 0x90ABCDEF", got)
		}
	})

	t.Run("WriteReadStringByName", func(t *testing.T) {
		if err := c.WriteByName("MAIN.sGreeting", []byte("HELLO")); err != nil {
			t.Fatalf("WriteByName: %v", err)
		}
		buf, err := c.ReadByNameAny("MAIN.sGreeting", 16)
		if err != nil {
			t.Fatalf("ReadByName: %v", err)
		}
		if got := strings.TrimRight(string(buf), "\x00"); got != "HELLO" {
			t.Errorf("string = %q, want HELLO", got)
		}
	})

	t.Run("ReadByNameUnknownSymbol", func(t *testing.T) {
		_, err := c.ReadByNameAny("MAIN.missing", 2)
		var se *client.StatusError
		if !errors.As(err, &se) || se.Code != ads.DeviceSymbolNotFound {
			t.Errorf("err = %v, want StatusError DeviceSymbolNotFound", err)
		}
	})

	t.Run("NotificationByName", func(t *testing.T) {
		notes := make(chan client.DeviceNotification, 4)
		handle, err := c.AddDeviceNotificationByName("MAIN.nTrigger",
			ads.AdsTransServerOnCha, 0, 0,
			func(n client.DeviceNotification) { notes <- n })
		if err != nil {
			t.Fatalf("AddDeviceNotificationByName: %v", err)
		}
		if handle == 0 {
			t.Fatal("notification handle = 0, want non-zero")
		}
		defer func() { _ = c.DeleteDeviceNotification(handle) }()

		// Writing through the symbol must fire the on-change notification.
		if err := c.WriteByName("MAIN.nTrigger", []byte{0x2A, 0x00}); err != nil {
			t.Fatalf("WriteByName: %v", err)
		}
		select {
		case n := <-notes:
			if len(n.Data) < 2 || binary.LittleEndian.Uint16(n.Data) != 42 {
				t.Errorf("sample = % X, want 42", n.Data)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no notification after named write")
		}
	})

	t.Run("ReadWriteByNameFallback", func(t *testing.T) {
		// Without OnReadWriteSymbol the server composes write-then-read from
		// the symbol's address: write 0x12345678 to MAIN.nCounter at (1,5),
		// then read it back in the same Read/Write command.
		readBuf := make([]byte, 4)
		if err := c.ReadWriteByName("MAIN.nCounter", readBuf, []byte{0x78, 0x56, 0x34, 0x12}); err != nil {
			t.Fatalf("ReadWriteByName: %v", err)
		}
		if got := binary.LittleEndian.Uint32(readBuf); got != 0x12345678 {
			t.Errorf("read value = 0x%08X, want 0x12345678", got)
		}
	})

	t.Run("ReadWriteSymbolCallback", func(t *testing.T) {
		// An explicit OnReadWriteSymbol serves the Read/Write command on
		// ADSIGRP_SYM_VALBYHND — the PLC-method-call (TcRpcEnable) command.
		var gotName string
		ss.OnReadWriteSymbol = func(sym server.Symbol, readBuf, writeData []byte) ads.ErrorCode {
			gotName = sym.Name
			binary.LittleEndian.PutUint32(readBuf, binary.LittleEndian.Uint32(writeData)*2)
			return ads.NoError
		}
		t.Cleanup(func() { ss.OnReadWriteSymbol = nil })

		readBuf := make([]byte, 4)
		if err := c.ReadWriteByName("MAIN.nValue", readBuf, []byte{0x15, 0x00, 0x00, 0x00}); err != nil {
			t.Fatalf("ReadWriteByName: %v", err)
		}
		if gotName != "MAIN.nValue" {
			t.Errorf("OnReadWriteSymbol sym.Name = %q, want MAIN.nValue", gotName)
		}
		if got := binary.LittleEndian.Uint32(readBuf); got != 42 {
			t.Errorf("read value = %d, want 42 (21 * 2)", got)
		}
	})

	t.Run("ReadValue", func(t *testing.T) {
		// ReadValue marshals the symbol value to a Go value matching its
		// data type — the counterpart of C# AdsClient.ReadValue(ISymbol).

		// INT symbol -> int16.
		info, err := c.SymbolInfoByName("MAIN.nValue")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		v, err := c.ReadValue(info)
		if err != nil {
			t.Fatalf("ReadValue: %v", err)
		}
		if i, ok := v.(int16); !ok || i != 42 {
			t.Errorf("value = %v (%T), want int16(42)", v, v)
		}

		// UDINT symbol -> uint32.
		if err := c.WriteByName("MAIN.nCounter", []byte{0x78, 0x56, 0x34, 0x12}); err != nil {
			t.Fatalf("WriteByName: %v", err)
		}
		info, err = c.SymbolInfoByName("MAIN.nCounter")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		v, err = c.ReadValue(info)
		if err != nil {
			t.Fatalf("ReadValue: %v", err)
		}
		if u, ok := v.(uint32); !ok || u != 0x12345678 {
			t.Errorf("value = %v (%T), want uint32(0x12345678)", v, v)
		}

		// STRING symbol -> string (NUL-terminated).
		if err := c.WriteByName("MAIN.sGreeting", []byte("HELLO")); err != nil {
			t.Fatalf("WriteByName: %v", err)
		}
		info, err = c.SymbolInfoByName("MAIN.sGreeting")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		v, err = c.ReadValue(info)
		if err != nil {
			t.Fatalf("ReadValue: %v", err)
		}
		if s, ok := v.(string); !ok || s != "HELLO" {
			t.Errorf("value = %v (%T), want string HELLO", v, v)
		}

		// ReadValueByName resolves and marshals in one step.
		v, err = c.ReadValueByName("MAIN.sGreeting")
		if err != nil {
			t.Fatalf("ReadValueByName: %v", err)
		}
		if s, ok := v.(string); !ok || s != "HELLO" {
			t.Errorf("value = %v (%T), want string HELLO", v, v)
		}

		// ReadValueAs returns the value with a compile-time type.
		nvInfo, err := c.SymbolInfoByName("MAIN.nValue")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		i, err := client.ReadValueAs[int16](c, nvInfo)
		if err != nil {
			t.Fatalf("ReadValueAs[int16]: %v", err)
		}
		if i != 42 {
			t.Errorf("value = %d, want 42", i)
		}

		// A mismatched ReadValueAs type must fail, not panic.
		if _, err := client.ReadValueAs[uint64](c, nvInfo); err == nil {
			t.Error("ReadValueAs[uint64] on an INT symbol: err = nil, want error")
		}

		// ReadValueByNameAs reads by name with a compile-time type.
		u32, err := client.ReadValueByNameAs[uint32](c, "MAIN.nCounter")
		if err != nil {
			t.Fatalf("ReadValueByNameAs[uint32]: %v", err)
		}
		if u32 != 0x12345678 {
			t.Errorf("value = 0x%08X, want 0x12345678", u32)
		}

		// A mismatched ReadValueByNameAs type must fail, not panic.
		if _, err := client.ReadValueByNameAs[int64](c, "MAIN.nCounter"); err == nil {
			t.Error("ReadValueByNameAs[int64] on a UDINT symbol: err = nil, want error")
		}

		// An unknown symbol must fail with DeviceSymbolNotFound.
		if _, err := c.ReadValue(&client.SymbolInfo{Name: "MAIN.missing", Size: 2}); err == nil {
			t.Error("ReadValue(unknown) err = nil, want error")
		}
		if _, err := c.ReadValueByName("MAIN.missing"); err == nil {
			t.Error("ReadValueByName(unknown) err = nil, want error")
		}
		if _, err := client.ReadValueByNameAs[uint32](c, "MAIN.missing"); err == nil {
			t.Error("ReadValueByNameAs(unknown) err = nil, want error")
		}
	})
}

// TestConcurrentByNameMultipleClients verifies by-name access from two
// clients to one SymbolicServer. Both clients keep their own handle cache
// (the server assigns a fresh handle per resolution, so the caches never
// interact): phase 1 hammers a shared symbol from both clients at once —
// ReadWriteByName is atomic per command under the server lock, so each
// client must read back exactly what it wrote — and phase 2 replaces a
// symbol server-side, which invalidates both clients' cached handles; the
// by-name operations must transparently re-resolve and keep working.
func TestConcurrentByNameMultipleClients(t *testing.T) {
	startRouter(t)
	ss := startSymbolicServer(t, serverPort1, "PLC-1", 42)

	c1 := connectClient(t, serverPort1)
	c2 := connectClient(t, serverPort1)

	// Phase 1: concurrent by-name access on the shared counter.
	const rounds = 30
	var wg sync.WaitGroup
	errCh := make(chan error, 4*rounds)
	worker := func(c *client.Client, base uint32) {
		defer wg.Done()
		for j := 0; j < rounds; j++ {
			val := base + uint32(j)
			var wb [4]byte
			binary.LittleEndian.PutUint32(wb[:], val)

			readBuf := make([]byte, 4)
			if err := c.ReadWriteByName("MAIN.nCounter", readBuf, wb[:]); err != nil {
				errCh <- fmt.Errorf("readwrite %d: %w", val, err)
				return
			}
			if got := binary.LittleEndian.Uint32(readBuf); got != val {
				errCh <- fmt.Errorf("readback = %d, want own write %d", got, val)
				return
			}
			// The stable value symbol: plain cached-handle reads.
			vbuf, err := c.ReadByNameAny("MAIN.nValue", 2)
			if err != nil {
				errCh <- fmt.Errorf("read nValue: %w", err)
				return
			}
			if got := binary.LittleEndian.Uint16(vbuf); got != 42 {
				errCh <- fmt.Errorf("nValue = %d, want 42", got)
				return
			}
		}
	}
	wg.Add(2)
	go worker(c1, 0)
	go worker(c2, 1000)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	// Phase 2: replace MAIN.nCounter server-side. An explicitly acquired
	// handle dies with the removal, and both clients' cached handles go
	// stale — the next by-name operations must recover automatically.
	oldHandle, err := c1.SymbolHandleByName("MAIN.nCounter")
	if err != nil {
		t.Fatalf("SymbolHandleByName: %v", err)
	}
	if !ss.RemoveSymbol("MAIN.nCounter") {
		t.Fatal("RemoveSymbol(MAIN.nCounter) = false, want true")
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 5,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})

	// The removed handle is dead on the server.
	if err := c1.ReadByHandle(oldHandle, make([]byte, 4)); err == nil {
		t.Error("read via removed handle = nil, want error")
	}

	// By-name access recovers from the stale caches on both clients.
	for i, c := range []*client.Client{c1, c2} {
		val := uint32(0x11111111 + i)
		var wb [4]byte
		binary.LittleEndian.PutUint32(wb[:], val)
		if err := c.WriteByName("MAIN.nCounter", wb[:]); err != nil {
			t.Fatalf("client %d WriteByName after table change: %v", i, err)
		}
		buf, err := c.ReadByNameAny("MAIN.nCounter", 4)
		if err != nil {
			t.Fatalf("client %d ReadByName after table change: %v", i, err)
		}
		if got := binary.LittleEndian.Uint32(buf); got != val {
			t.Errorf("client %d value = 0x%08X, want 0x%08X", i, got, val)
		}
	}
	// The untouched symbol's cache entry is still valid (no spurious
	// re-resolution): a plain read returns the stable value.
	if buf, err := c1.ReadByNameAny("MAIN.nValue", 2); err != nil ||
		binary.LittleEndian.Uint16(buf) != 42 {
		t.Errorf("nValue after table change = %v, %v; want 42", buf, err)
	}
}

// TestDualNotificationSubscribers verifies that two clients can subscribe to
// the same symbol by name at once: each AddDeviceNotificationByName holds its
// own symbol handle, and every write must reach both subscribers.
func TestDualNotificationSubscribers(t *testing.T) {
	startRouter(t)
	startSymbolicServer(t, serverPort1, "PLC-1", 42)

	c1 := connectClient(t, serverPort1)
	c2 := connectClient(t, serverPort1)
	cw := connectClient(t, serverPort1) // the writer

	notes1 := make(chan client.DeviceNotification, 8)
	notes2 := make(chan client.DeviceNotification, 8)
	h1, err := c1.AddDeviceNotificationByName("MAIN.nTrigger",
		ads.AdsTransServerOnCha, 0, 0,
		func(n client.DeviceNotification) { notes1 <- n })
	if err != nil {
		t.Fatalf("c1 AddDeviceNotificationByName: %v", err)
	}
	defer func() { _ = c1.DeleteDeviceNotification(h1) }()
	h2, err := c2.AddDeviceNotificationByName("MAIN.nTrigger",
		ads.AdsTransServerOnCha, 0, 0,
		func(n client.DeviceNotification) { notes2 <- n })
	if err != nil {
		t.Fatalf("c2 AddDeviceNotificationByName: %v", err)
	}
	defer func() { _ = c2.DeleteDeviceNotification(h2) }()

	// Distinct non-zero values: nTrigger starts at 0, so every write is a
	// change and fires on-change for both subscribers.
	const writes = 5
	for j := 1; j <= writes; j++ {
		var wb [2]byte
		binary.LittleEndian.PutUint16(wb[:], uint16(j))
		if err := cw.WriteByName("MAIN.nTrigger", wb[:]); err != nil {
			t.Fatalf("write %d: %v", j, err)
		}
	}

	for idx, notes := range []chan client.DeviceNotification{notes1, notes2} {
		seen := make(map[uint16]int, writes)
		for i := 0; i < writes; i++ {
			select {
			case n := <-notes:
				if len(n.Data) < 2 {
					t.Errorf("client %d sample %d: short data % X", idx, i, n.Data)
					continue
				}
				seen[binary.LittleEndian.Uint16(n.Data)]++
			case <-time.After(3 * time.Second):
				t.Fatalf("client %d: only %d/%d notifications arrived", idx, i, writes)
			}
		}
		for j := 1; j <= writes; j++ {
			if seen[uint16(j)] == 0 {
				t.Errorf("client %d missing notification for value %d", idx, j)
			}
		}
	}
}

// TestStructSymbolEndToEnd reads a structured symbol — a fixed-layout struct
// served as an opaque ADST_BIGTYPE blob — end to end: the server hands out the
// struct's raw bytes at its address (via the OnRead fallback, no
// OnReadSymbol), and the client resolves the symbol by name and decodes the
// fields itself. Typed marshalling of structs is not implemented, so
// ReadValue must return the raw bytes rather than fail or guess.
// TestSymbolUploadEndToEnd verifies the official symbol-discovery flow over
// the full stack: the client uploads the server's symbol table with
// ADSIGRP_SYM_UPLOADINFO + ADSIGRP_SYM_UPLOAD — the path TwinCAT XAE and the
// TcXaeMgmt PowerShell module use to browse a server's symbols — and the
// uploaded records serve regular access.
func TestSymbolUploadEndToEnd(t *testing.T) {
	startRouter(t)
	ss := startSymbolicServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	info, err := c.SymbolUploadInfo()
	if err != nil {
		t.Fatalf("SymbolUploadInfo: %v", err)
	}
	if info.SymbolCount != 4 {
		t.Errorf("symbol count = %d, want 4", info.SymbolCount)
	}
	if info.SymbolSize == 0 {
		t.Error("symbol size = 0, want the total blob size")
	}

	syms, err := c.UploadSymbols()
	if err != nil {
		t.Fatalf("UploadSymbols: %v", err)
	}
	if len(syms) != int(info.SymbolCount) {
		t.Fatalf("uploaded %d symbols, want %d", len(syms), info.SymbolCount)
	}

	// The blob is sorted by name.
	wantNames := []string{"MAIN.nCounter", "MAIN.nTrigger", "MAIN.nValue", "MAIN.sGreeting"}
	for i, want := range wantNames {
		if syms[i].Name != want {
			t.Errorf("symbol %d = %q, want %q", i, syms[i].Name, want)
		}
	}

	// An uploaded record carries the full metadata.
	var nValue *client.SymbolInfo
	for i := range syms {
		if syms[i].Name == "MAIN.nValue" {
			nValue = &syms[i]
			break
		}
	}
	if nValue == nil {
		t.Fatal("MAIN.nValue not in the uploaded table")
	}
	if nValue.IndexGroup != 1 || nValue.IndexOffset != 1 || nValue.Size != 2 ||
		nValue.DataType != ads.DtInt16 || nValue.Type != "INT" || nValue.Comment != "the value" {
		t.Errorf("MAIN.nValue = %+v, want (1,1) size 2 INT 'the value'", *nValue)
	}

	// The uploaded address serves a regular read: the fixture value is 42.
	buf := make([]byte, 2)
	if err := c.Read(nValue.IndexGroup, nValue.IndexOffset, buf); err != nil {
		t.Fatalf("Read via uploaded address: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 42 {
		t.Errorf("value = %d, want 42", got)
	}

	// The upload reflects the current table: removing a symbol shows up in
	// the next info and upload.
	if !ss.RemoveSymbol("MAIN.nTrigger") {
		t.Fatal("RemoveSymbol(MAIN.nTrigger) = false, want true")
	}
	info2, err := c.SymbolUploadInfo()
	if err != nil {
		t.Fatalf("SymbolUploadInfo after remove: %v", err)
	}
	if info2.SymbolCount != 3 {
		t.Errorf("symbol count after remove = %d, want 3", info2.SymbolCount)
	}
	syms2, err := c.UploadSymbols()
	if err != nil {
		t.Fatalf("UploadSymbols after remove: %v", err)
	}
	if len(syms2) != 3 {
		t.Errorf("uploaded %d symbols after remove, want 3", len(syms2))
	}
}

// TestSubscribeAllEndToEnd covers the bulk subscription helper over the
// full stack: SubscribeAll registers an on-change notification for every
// symbol of the table, a write to one symbol pushes exactly that symbol's
// sample, and UnsubscribeAll tears the whole set down.
func TestSubscribeAllEndToEnd(t *testing.T) {
	startRouter(t)
	startSymbolicServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	notes := make(chan client.DeviceNotification, 16)
	handles, err := c.SubscribeAll(ads.AdsTransServerOnCha, 0, 0,
		func(n client.DeviceNotification) { notes <- n })
	if err != nil {
		t.Fatalf("SubscribeAll: %v", err)
	}
	// The fixture table has four symbols, none of them RPC entries.
	if len(handles) != 4 {
		t.Fatalf("registered %d notifications, want 4", len(handles))
	}

	// Handle order follows the upload order (sorted by name):
	// MAIN.nCounter, MAIN.nTrigger, MAIN.nValue, MAIN.sGreeting — so the
	// notification for MAIN.nTrigger is handles[1].
	if err := c.WriteByName("MAIN.nTrigger", []byte{0x2A, 0x00}); err != nil {
		t.Fatalf("WriteByName(MAIN.nTrigger): %v", err)
	}
	select {
	case n := <-notes:
		if n.Handle != handles[1] {
			t.Errorf("pushed handle = %d, want %d (MAIN.nTrigger's)", n.Handle, handles[1])
		}
		if len(n.Data) < 2 || binary.LittleEndian.Uint16(n.Data) != 0x2A {
			t.Errorf("sample = % X, want 2A 00", n.Data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after write")
	}

	// UnsubscribeAll stops the whole set: a further write pushes nothing.
	if err := c.UnsubscribeAll(handles); err != nil {
		t.Fatalf("UnsubscribeAll: %v", err)
	}
	if err := c.WriteByName("MAIN.nTrigger", []byte{0x2B, 0x00}); err != nil {
		t.Fatalf("WriteByName after unsubscribe: %v", err)
	}
	select {
	case n := <-notes:
		t.Fatalf("notification after UnsubscribeAll: handle %d", n.Handle)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestClientDisconnectReap covers the disconnect lifecycle over the full
// stack: when a client disconnects, the Go router announces it to the server
// (ams.RouterNotePeerClosed), the server fires OnClientDisconnect and reaps
// the disconnecting client's device notifications — while the notifications
// of other, still-connected clients keep working.
func TestClientDisconnectReap(t *testing.T) {
	startRouter(t)
	ss := startSymbolicServer(t, serverPort1, "PLC-1", 42)

	hookCh := make(chan struct{}, 1)
	ss.Server.OnClientDisconnect = func(netId ams.NetId, port uint16) { hookCh <- struct{}{} }

	// Client A registers an on-change notification, then disconnects. Its
	// connection is managed manually (not connectClient) so the test
	// controls when the disconnect happens.
	cA := client.NewClient()
	cA.SetTimeout(3 * time.Second)
	cA.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := cA.Connect(testNetId, serverPort1); err != nil {
		t.Fatalf("connect client A: %v", err)
	}
	handleA, err := cA.AddDeviceNotificationByName("MAIN.nCounter", ads.AdsTransServerOnCha, 0, 0,
		func(client.DeviceNotification) {})
	if err != nil {
		t.Fatalf("client A AddDeviceNotificationByName: %v", err)
	}

	// Client B keeps its own notification on the same symbol.
	cB := connectClient(t, serverPort1)
	notesB := make(chan client.DeviceNotification, 8)
	handleB, err := cB.AddDeviceNotificationByName("MAIN.nCounter", ads.AdsTransServerOnCha, 0, 0,
		func(n client.DeviceNotification) { notesB <- n })
	if err != nil {
		t.Fatalf("client B AddDeviceNotificationByName: %v", err)
	}

	// Disconnect A: the router announces it, the server reaps A's
	// notification (before the hook fires) and fires the hook.
	if err := cA.Close(); err != nil {
		t.Fatalf("close client A: %v", err)
	}
	select {
	case <-hookCh:
	case <-time.After(3 * time.Second):
		t.Fatal("OnClientDisconnect did not fire")
	}

	// A's notification is reaped: deleting its handle now reports it
	// invalid (from B's connection — the delete is handle-based).
	err = cB.DeleteDeviceNotification(handleA)
	var se *client.StatusError
	if !errors.As(err, &se) || se.Code != ads.DeviceNotifyHandleInvalid {
		t.Errorf("delete of reaped handle: err = %v, want StatusError DeviceNotifyHandleInvalid", err)
	}

	// B's notification survived the selective reap: a write pushes to B.
	if err := cB.WriteByName("MAIN.nCounter", []byte{0x2A, 0x00, 0x00, 0x00}); err != nil {
		t.Fatalf("WriteByName(MAIN.nCounter): %v", err)
	}
	select {
	case n := <-notesB:
		if n.Handle != handleB {
			t.Errorf("pushed handle = %d, want %d (client B's)", n.Handle, handleB)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client B's notification did not push after client A's disconnect")
	}
}

// TestSymbolDownloadEndToEnd covers the symbol-table migration story: a
// table uploaded from one server is downloaded into another (the Go-stack
// ADSIGRP_SYM_DOWNLOAD counterpart of UploadSymbols). The downloaded records
// replace same-name entries on the target and add new names; the target's
// data callbacks then serve reads and writes through the migrated names.
func TestSymbolDownloadEndToEnd(t *testing.T) {
	startRouter(t)
	startSymbolicServer(t, serverPort1, "PLC-1", 42)
	startSymbolicServer(t, serverPort2, "PLC-2", 77)

	// Upload PLC-1's table, then extend it with a symbol only PLC-1 knows.
	c1 := connectClient(t, serverPort1)
	syms, err := c1.UploadSymbols()
	if err != nil {
		t.Fatalf("UploadSymbols: %v", err)
	}
	if len(syms) != 4 {
		t.Fatalf("uploaded %d symbols, want 4", len(syms))
	}
	syms = append(syms, client.SymbolInfo{
		Name: "MAIN.triggerCopy", IndexGroup: 1, IndexOffset: 7,
		Size: 2, DataType: ads.DtInt16, Type: "INT", Comment: "migrated",
	})

	// Download the extended table into PLC-2.
	c2 := connectClient(t, serverPort2)
	if err := c2.DownloadSymbols(syms); err != nil {
		t.Fatalf("DownloadSymbols: %v", err)
	}

	// The migrated table shows up in PLC-2's upload: same four names plus
	// the new one.
	info, err := c2.SymbolUploadInfo()
	if err != nil {
		t.Fatalf("SymbolUploadInfo: %v", err)
	}
	if info.SymbolCount != 5 {
		t.Errorf("PLC-2 symbol count = %d, want 5", info.SymbolCount)
	}

	// The replaced record serves PLC-2's own data: MAIN.nValue at (1,1)
	// reads PLC-2's fixture value (77), not PLC-1's (42).
	buf := make([]byte, 2)
	if err := c2.ReadByName("MAIN.nValue", buf); err != nil {
		t.Fatalf("ReadByName(MAIN.nValue) on PLC-2: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 77 {
		t.Errorf("MAIN.nValue on PLC-2 = %d, want 77 (PLC-2's data)", got)
	}

	// Writes through a migrated name land in PLC-2's storage.
	data := make([]byte, 4)
	binary.LittleEndian.PutUint32(data, 1234)
	if err := c2.WriteByName("MAIN.nCounter", data); err != nil {
		t.Fatalf("WriteByName(MAIN.nCounter): %v", err)
	}
	readBack := make([]byte, 4)
	if err := c2.ReadByName("MAIN.nCounter", readBack); err != nil {
		t.Fatalf("ReadByName(MAIN.nCounter): %v", err)
	}
	if got := binary.LittleEndian.Uint32(readBack); got != 1234 {
		t.Errorf("MAIN.nCounter read-back = %d, want 1234", got)
	}

	// The new name added by the download resolves on PLC-2 too.
	if err := c2.WriteByName("MAIN.triggerCopy", []byte{5, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatalf("WriteByName(MAIN.triggerCopy): %v", err)
	}
}

// TestNotificationBySymbolHandleEndToEnd verifies the official symbol-path
// subscription flow over the full stack: the client resolves a symbol to a
// variable handle (HNDBYNAME) and subscribes on ADSIGRP_SYM_VALBYHND with
// that handle — the flow the official C# client uses for
// AddDeviceNotification(symbolPath, ...). The server translates the handle to
// the symbol's address, so writes push samples, and releasing the handle
// tears the subscription down.
func TestNotificationBySymbolHandleEndToEnd(t *testing.T) {
	startRouter(t)
	startSymbolicServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	// MAIN.nTrigger is the writable uint16 at (1,7).
	handle, err := c.SymbolHandleByName("MAIN.nTrigger")
	if err != nil {
		t.Fatalf("SymbolHandleByName: %v", err)
	}

	notes := make(chan client.DeviceNotification, 4)
	notifHandle, err := c.AddDeviceNotification(ads.IgrpSymValueByHandle, handle, 2,
		ads.AdsTransServerOnCha, 0, 0, func(n client.DeviceNotification) { notes <- n })
	if err != nil {
		t.Fatalf("AddDeviceNotification on symbol handle: %v", err)
	}
	t.Cleanup(func() { _ = c.DeleteDeviceNotification(notifHandle) })

	// Registering snapshots the baseline; nothing is pushed yet.
	select {
	case n := <-notes:
		t.Fatalf("unexpected notification before any change: %+v", n)
	case <-time.After(200 * time.Millisecond):
	}

	// A write through the handle pushes the new sample.
	if err := c.WriteByHandle(handle, []byte{0x39, 0x00}); err != nil {
		t.Fatalf("WriteByHandle: %v", err)
	}
	select {
	case n := <-notes:
		if n.Handle != notifHandle {
			t.Errorf("notification handle = %d, want %d", n.Handle, notifHandle)
		}
		if len(n.Data) < 2 || binary.LittleEndian.Uint16(n.Data) != 0x39 {
			t.Errorf("sample = % X, want 39 00", n.Data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after handle-based write")
	}

	// Writing the same value again must not push (on-change semantics).
	if err := c.WriteByHandle(handle, []byte{0x39, 0x00}); err != nil {
		t.Fatalf("WriteByHandle (same value): %v", err)
	}
	select {
	case n := <-notes:
		t.Fatalf("unexpected notification for unchanged value: %+v", n)
	case <-time.After(200 * time.Millisecond):
	}

	// Releasing the symbol handle tears the subscription down: a later write
	// through the (now invalid) handle fails, and no further samples arrive.
	if err := c.ReleaseSymbolHandle(handle); err != nil {
		t.Fatalf("ReleaseSymbolHandle: %v", err)
	}
	if err := c.WriteByHandle(handle, []byte{0x3A, 0x00}); err == nil {
		t.Error("WriteByHandle after release = nil, want error")
	}
	select {
	case n := <-notes:
		t.Fatalf("unexpected notification after release: %+v", n)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestSymbolVersionWatchEndToEnd verifies the symbol-version watch over the
// full stack: the client registers the official on-change watch on
// ADSIGRP_SYM_VERSION (0xF008, length 1 — the C# RegisterSymbolVersionChanged
// counterpart), and the server pushes the new version byte whenever its
// symbol table changes.
func TestSymbolVersionWatchEndToEnd(t *testing.T) {
	startRouter(t)
	srv := startSymbolicServer(t, serverPort1, "PLC-1", 42) // 4 symbols → version 4

	c := connectClient(t, serverPort1)

	// The fixture added 4 symbols before the watch existed; the first push
	// carries version 5 after the next table change.
	notes := make(chan client.DeviceNotification, 4)
	notifHandle, err := c.RegisterSymbolVersionChanged(func(n client.DeviceNotification) {
		notes <- n
	})
	if err != nil {
		t.Fatalf("RegisterSymbolVersionChanged: %v", err)
	}
	t.Cleanup(func() { _ = c.DeleteDeviceNotification(notifHandle) })

	// Registering baselines the current version; nothing is pushed yet.
	select {
	case n := <-notes:
		t.Fatalf("unexpected notification before any table change: %+v", n)
	case <-time.After(200 * time.Millisecond):
	}

	// Adding a symbol bumps the version and pushes the new byte.
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.nExtra", IndexGroup: 1, IndexOffset: 9,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	select {
	case n := <-notes:
		if n.Handle != notifHandle {
			t.Errorf("notification handle = %d, want %d", n.Handle, notifHandle)
		}
		if len(n.Data) != 1 || n.Data[0] != 5 {
			t.Errorf("sample = % X, want a single byte 05 (version after add)", n.Data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after symbol-table change")
	}

	// A direct read of the group serves the same version byte.
	verBuf := make([]byte, 1)
	if err := c.Read(ads.IgrpSymVersion, 0, verBuf); err != nil {
		t.Fatalf("read symbol version: %v", err)
	}
	if verBuf[0] != 5 {
		t.Errorf("version = %d, want 5", verBuf[0])
	}

	// Removing the symbol bumps the version again and pushes the new byte.
	if !srv.RemoveSymbol("MAIN.nExtra") {
		t.Fatal("RemoveSymbol(MAIN.nExtra) = false, want true")
	}
	select {
	case n := <-notes:
		if len(n.Data) != 1 || n.Data[0] != 6 {
			t.Errorf("sample = % X, want a single byte 06 (version after remove)", n.Data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after symbol removal")
	}

	// Removing a symbol that does not exist is a no-op: no version bump,
	// no push.
	if srv.RemoveSymbol("MAIN.nNeverExisted") {
		t.Error("RemoveSymbol of unknown symbol = true, want false")
	}
	select {
	case n := <-notes:
		t.Fatalf("unexpected notification after no-op removal: %+v", n)
	case <-time.After(200 * time.Millisecond):
	}

	// Clearing the table bumps the version a final time.
	srv.ClearSymbols()
	select {
	case n := <-notes:
		if len(n.Data) != 1 || n.Data[0] != 7 {
			t.Errorf("sample = % X, want a single byte 07 (version after clear)", n.Data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after ClearSymbols")
	}
}

func TestStructSymbolEndToEnd(t *testing.T) {
	startRouter(t)

	// The struct lives at (1,8): int16 X, int16 Y, uint32 serial — 8 bytes.
	var point [8]byte
	var negY int16 = -4
	binary.LittleEndian.PutUint16(point[0:2], 3)
	binary.LittleEndian.PutUint16(point[2:4], uint16(negY))
	binary.LittleEndian.PutUint32(point[4:8], 0xDEADBEEF)

	ss := server.NewSymbolicServer(serverPort1, "PLC-1")
	ss.OnRead = func(group, offset uint32, buf []byte) ads.ErrorCode {
		if group == 1 && offset == 8 && len(buf) >= len(point) {
			copy(buf, point[:])
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.stPoint", IndexGroup: 1, IndexOffset: 8,
		Size: 8, DataType: ads.DtBigType, Type: "ST_POINT", Comment: "a struct",
	})
	ss.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := ss.Start(); err != nil {
		t.Fatalf("start symbolic server: %v", err)
	}
	t.Cleanup(ss.Stop)

	c := connectClient(t, serverPort1)

	t.Run("SymbolInfo", func(t *testing.T) {
		info, err := c.SymbolInfoByName("MAIN.stPoint")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		if info.Name != "MAIN.stPoint" || info.Type != "ST_POINT" || info.Comment != "a struct" {
			t.Errorf("info = %+v, want name/type/comment mismatch", info)
		}
		if info.IndexGroup != 1 || info.IndexOffset != 8 || info.Size != 8 || info.DataType != ads.DtBigType {
			t.Errorf("info = %+v, want (1,8) size 8 DtBigType", info)
		}
	})

	t.Run("ReadStructFields", func(t *testing.T) {
		buf, err := c.ReadByNameAny("MAIN.stPoint", 8)
		if err != nil {
			t.Fatalf("ReadByNameAny: %v", err)
		}
		if len(buf) != 8 {
			t.Fatalf("read %d bytes, want 8", len(buf))
		}
		if x := int16(binary.LittleEndian.Uint16(buf[0:2])); x != 3 {
			t.Errorf("X = %d, want 3", x)
		}
		if y := int16(binary.LittleEndian.Uint16(buf[2:4])); y != -4 {
			t.Errorf("Y = %d, want -4", y)
		}
		if serial := binary.LittleEndian.Uint32(buf[4:8]); serial != 0xDEADBEEF {
			t.Errorf("serial = 0x%08X, want 0xDEADBEEF", serial)
		}
	})

	t.Run("ReadValueRawBytes", func(t *testing.T) {
		// A BIGTYPE symbol has no Go mapping: ReadValue must hand back the
		// raw bytes, and a struct-typed ReadValueAs must report the mismatch
		// instead of pretending to decode.
		info, err := c.SymbolInfoByName("MAIN.stPoint")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		v, err := c.ReadValue(info)
		if err != nil {
			t.Fatalf("ReadValue: %v", err)
		}
		raw, ok := v.([]byte)
		if !ok {
			t.Fatalf("value = %T, want []byte", v)
		}
		if !bytes.Equal(raw, point[:]) {
			t.Errorf("value = % X, want % X", raw, point)
		}
		if _, err := client.ReadValueAs[uint64](c, info); err == nil {
			t.Error("ReadValueAs[uint64] on a BIGTYPE symbol: err = nil, want error")
		}
	})
}

// TestRpcMethodRoundTrip exercises the RPC method flow end to end through
// the router: the official access path "MAIN#M_Add" resolves like any symbol
// name, the call itself is a Read/Write command on the method's value handle,
// and the handler's response comes back as the call result.
func TestRpcMethodRoundTrip(t *testing.T) {
	startRouter(t)
	ss := startSymbolicServer(t, serverPort1, "PLC-1", 42)

	// M_Add: two int32 in-parameters, their sum as the return value.
	ss.AddRpcMethod("MAIN", "M_Add", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(writeData) < 8 {
			return ads.DeviceInvalidSize
		}
		if len(readBuf) < 4 {
			return ads.DeviceInvalidSize
		}
		sum := binary.LittleEndian.Uint32(writeData[0:4]) + binary.LittleEndian.Uint32(writeData[4:8])
		binary.LittleEndian.PutUint32(readBuf, sum)
		return ads.NoError
	})

	c := connectClient(t, serverPort1)

	t.Run("Invoke", func(t *testing.T) {
		in := make([]byte, 8)
		binary.LittleEndian.PutUint32(in[0:4], 20)
		binary.LittleEndian.PutUint32(in[4:8], 22)
		out := make([]byte, 4)
		if err := c.InvokeRpcMethod("MAIN", "M_Add", out, in); err != nil {
			t.Fatalf("InvokeRpcMethod: %v", err)
		}
		if got := binary.LittleEndian.Uint32(out); got != 42 {
			t.Errorf("M_Add(20, 22) = %d, want 42", got)
		}
	})

	// The second call serves from the cached handle — same result.
	t.Run("InvokeCachedHandle", func(t *testing.T) {
		in := make([]byte, 8)
		binary.LittleEndian.PutUint32(in[0:4], 100)
		binary.LittleEndian.PutUint32(in[4:8], 200)
		out := make([]byte, 4)
		if err := c.InvokeRpcMethod("MAIN", "M_Add", out, in); err != nil {
			t.Fatalf("InvokeRpcMethod (cached): %v", err)
		}
		if got := binary.LittleEndian.Uint32(out); got != 300 {
			t.Errorf("M_Add(100, 200) = %d, want 300", got)
		}
	})

	t.Run("UnknownMethod", func(t *testing.T) {
		err := c.InvokeRpcMethod("MAIN", "Nope", make([]byte, 4), nil)
		var se *client.StatusError
		if !errors.As(err, &se) || se.Code != ads.DeviceSymbolNotFound {
			t.Errorf("err = %v, want StatusError DeviceSymbolNotFound", err)
		}
	})

	t.Run("MethodInSymbolTable", func(t *testing.T) {
		info, err := c.SymbolInfoByName("MAIN#M_Add")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		if info.Name != "MAIN#M_Add" {
			t.Errorf("Name = %q, want MAIN#M_Add", info.Name)
		}
		if info.DataType != ads.DtBigType || info.Type != "RPC" {
			t.Errorf("symbol = %+v, want an opaque RPC entry", info)
		}
	})
}

// TestRpcFbMathScenario models a TcRpcEnable function block (an FB_Math
// shape): a method with a struct input parameter — two LREAL fields A and B,
// marshalled as 16 bytes — returning an LREAL, plus a read-only property
// (the instance's LastResult) accessed through the official __get convention.
func TestRpcFbMathScenario(t *testing.T) {
	startRouter(t)
	ss := startSymbolicServer(t, serverPort1, "PLC-1", 42)

	var lastResult float64

	// M_ADD : LREAL, VAR_INPUT Param : M_ADD_Parameters (A, B : LREAL).
	// The struct layout is application-defined (no type system): A then B
	// as IEEE-754 double, return value as IEEE-754 double.
	ss.AddRpcMethod("fbMath", "M_Add", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(writeData) < 16 || len(readBuf) < 8 {
			return ads.DeviceInvalidSize
		}
		a := math.Float64frombits(binary.LittleEndian.Uint64(writeData[0:8]))
		b := math.Float64frombits(binary.LittleEndian.Uint64(writeData[8:16]))
		lastResult = a + b
		binary.LittleEndian.PutUint64(readBuf, math.Float64bits(lastResult))
		return ads.NoError
	})

	// Property LastResult (read-only): the __get accessor registers the
	// symbol "fbMath#LastResult"; a set attempt is rejected by the handler.
	ss.AddRpcMethod("fbMath", "__getLastResult", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(writeData) > 0 {
			return ads.DeviceInvalidAccess
		}
		if len(readBuf) < 8 {
			return ads.DeviceInvalidSize
		}
		binary.LittleEndian.PutUint64(readBuf, math.Float64bits(lastResult))
		return ads.NoError
	})

	c := connectClient(t, serverPort1)

	t.Run("StructParamMethod", func(t *testing.T) {
		in := make([]byte, 16)
		binary.LittleEndian.PutUint64(in[0:8], math.Float64bits(1.5))
		binary.LittleEndian.PutUint64(in[8:16], math.Float64bits(2.25))
		out := make([]byte, 8)
		if err := c.InvokeRpcMethod("fbMath", "M_Add", out, in); err != nil {
			t.Fatalf("M_Add: %v", err)
		}
		if got := math.Float64frombits(binary.LittleEndian.Uint64(out)); got != 3.75 {
			t.Errorf("M_Add(1.5, 2.25) = %v, want 3.75", got)
		}
	})

	t.Run("PropertyGet", func(t *testing.T) {
		pout := make([]byte, 8)
		if err := c.InvokeRpcMethod("fbMath", "__getLastResult", pout, nil); err != nil {
			t.Fatalf("__getLastResult: %v", err)
		}
		if got := math.Float64frombits(binary.LittleEndian.Uint64(pout)); got != 3.75 {
			t.Errorf("LastResult = %v, want 3.75 (the M_ADD result)", got)
		}
	})

	t.Run("ReadOnlyPropertySetRejected", func(t *testing.T) {
		err := c.InvokeRpcMethod("fbMath", "__setLastResult", nil, make([]byte, 8))
		var se *client.StatusError
		if !errors.As(err, &se) || se.Code != ads.DeviceInvalidAccess {
			t.Errorf("err = %v, want StatusError DeviceInvalidAccess", err)
		}
	})
}
