package router

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

// writeSettings writes a router settings.json with the given NetId and TcpPort
// into dir and chdir's there, so Router.Start (which reads "settings.json" from
// the working directory) picks it up.
func writeSettings(t *testing.T, dir, netid string, tcpPort int) {
	t.Helper()
	content := fmt.Sprintf(
		`{"AmsRouter": {"Name": "TestRouter", "NetId": %q, "TcpPort": %d, "RemoteConnections": []}}`,
		netid, tcpPort)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(content), 0o666); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	t.Chdir(dir)
}

// freePort returns a port that is free at the moment of the call, by binding
// and immediately releasing an ephemeral listener.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// dialAndRegister connects to the router at port and completes the official
// PortConnect handshake with an unfixed (auto-assigned) port. It returns the
// connection and the port the router assigned.
func dialAndRegister(t *testing.T, port int) (net.Conn, uint16) {
	t.Helper()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial router: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	req := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdPortConnect)
	req = binary.LittleEndian.AppendUint32(req, 2)
	req = binary.LittleEndian.AppendUint16(req, ams.AmsPortUnfixed)
	if _, err := conn.Write(req); err != nil {
		t.Fatalf("write PortConnect: %v", err)
	}

	// Response: cmd (2) + length (4) + netid (6) + port (LE16).
	res := make([]byte, 14)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn, res); err != nil {
		t.Fatalf("read PortConnect response: %v", err)
	}
	if got := binary.LittleEndian.Uint16(res[0:2]); got != ams.AmsTcpCmdPortConnect {
		t.Fatalf("response command = 0x%04X, want PortConnect", got)
	}
	assigned := binary.LittleEndian.Uint16(res[12:14])
	if assigned == 0 {
		t.Fatal("router assigned port 0")
	}
	return conn, assigned
}

// TestRouterStartAndHandshake drives the full server-facing path over a real
// TCP listener: Start, acceptLoop, the PortConnect handshake (handleRegister),
// the read loop, AMS routing (routeAMS/Forward/Send) between two registered
// devices, and route cleanup when a device disconnects.
func TestRouterStartAndHandshake(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	dir := t.TempDir()
	netidStr := "192.168.1.20.1.1"
	writeSettings(t, dir, netidStr, freePort(t))

	// Recover the port Start actually bound by re-reading the settings.
	cfg, err := LoadConfig(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	port := cfg.AmsRouter.TcpPort

	r := NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(r.Stop)

	netid, err := ams.ParseNetId(netidStr)
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	// Two devices complete the handshake and receive auto-assigned ports.
	connA, portA := dialAndRegister(t, port)
	connB, portB := dialAndRegister(t, port)
	if portA == portB {
		t.Fatalf("both devices got port %d", portA)
	}

	// Device B sends an AMS packet addressed to device A; the router must
	// forward it verbatim (TCP command 0x0000 carries an AMS packet).
	amsHdr := &ams.Header{
		TargetNetId: netid,
		TargetPort:  portA,
		SourceNetId: netid,
		SourcePort:  portB,
		CommandID:   adsCmdRead,
		StateFlags:  ams.AmsStateRequest,
		DataLength:  4,
		InvokeID:    99,
	}
	body := append(amsHdr.Encode(), []byte("ping")...)
	frame := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdPacket)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
	frame = append(frame, body...)

	if _, err := connB.Write(frame); err != nil {
		t.Fatalf("device B write: %v", err)
	}

	_ = connA.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len(frame))
	if _, err := io.ReadFull(connA, got); err != nil {
		t.Fatalf("device A did not receive forwarded frame: %v", err)
	}
	if len(got) != len(frame) {
		t.Fatalf("forwarded %d bytes, want %d", len(got), len(frame))
	}
	// The AMS payload must arrive intact.
	if string(got[len(frame)-4:]) != "ping" {
		t.Errorf("forwarded payload = %q, want ping", got[len(frame)-4:])
	}

	// Disconnecting device B must unregister its route (readLoop EOF ->
	// shutdown -> Unregister/RemoveClient).
	_ = connB.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.RLock()
		_, still := r.routes[routeKey{netId: netid, port: portB}]
		r.mu.RUnlock()
		if !still {
			return // success
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("route for device B (port %d) still registered after disconnect", portB)
}

// adsCmdRead is a stand-in AMS command ID for routing tests; the router only
// inspects the AMS target address, not the command.
const adsCmdRead uint16 = 0x0002

func TestRouterStartErrorPaths(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	t.Run("MissingConfig", func(t *testing.T) {
		t.Chdir(t.TempDir()) // no settings.json
		r := NewRouter()
		if err := r.Start(); err == nil || !strings.Contains(err.Error(), "failed to load config") {
			t.Errorf("err = %v, want failed to load config", err)
		}
	})

	t.Run("InvalidNetId", func(t *testing.T) {
		dir := t.TempDir()
		content := `{"AmsRouter": {"Name": "x", "NetId": "not-a-netid"}}`
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(content), 0o666); err != nil {
			t.Fatalf("write settings: %v", err)
		}
		t.Chdir(dir)
		r := NewRouter()
		if err := r.Start(); err == nil || !strings.Contains(err.Error(), "failed to init router") {
			t.Errorf("err = %v, want failed to init router", err)
		}
	})

	t.Run("PortInUse", func(t *testing.T) {
		dir := t.TempDir()
		port := freePort(t)
		writeSettings(t, dir, "192.168.1.20.1.1", port)

		// Hold the port so the router cannot bind it.
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatalf("hold port: %v", err)
		}
		defer ln.Close()

		r := NewRouter()
		if err := r.Start(); err == nil || !strings.Contains(err.Error(), "failed to start ADS router") {
			t.Errorf("err = %v, want failed to start ADS router", err)
		}
	})
}

// TestConnectRemoteRegistersAndRoutes verifies connectRemote's dial-and-register
// happy path against a fake remote router: the remote is stored under its
// NetId, and frames arriving on it are routed onward to local devices. The
// remoteRouterAddress seam points the dial at the fake listener instead of the
// standard (test-suite-busy) AMS/TCP port.
func TestConnectRemoteRegistersAndRoutes(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	t.Run("DialRegisterAndRoute", func(t *testing.T) {
		r := NewRouter()
		t.Cleanup(r.Stop)

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err == nil {
				accepted <- c
			}
		}()

		orig := remoteRouterAddress
		remoteRouterAddress = func(rc RemoteConnection) string { return ln.Addr().String() }
		t.Cleanup(func() { remoteRouterAddress = orig })

		r.connectRemote(RemoteConnection{
			Name: "remote", Address: "127.0.0.1",
			NetId: "10.0.0.2.1.1", Type: "TCP_IP",
		})

		// The remote must be registered under its NetId.
		remoteNetId, err := ams.ParseNetId("10.0.0.2.1.1")
		if err != nil {
			t.Fatalf("parse netid: %v", err)
		}
		var fakeConn net.Conn
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			r.mu.RLock()
			_, ok := r.remotes[remoteNetId]
			r.mu.RUnlock()
			if ok {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		r.mu.RLock()
		_, ok := r.remotes[remoteNetId]
		r.mu.RUnlock()
		if !ok {
			t.Fatal("remote router not registered")
		}

		select {
		case fakeConn = <-accepted:
		case <-time.After(2 * time.Second):
			t.Fatal("fake remote did not accept a connection")
		}
		t.Cleanup(func() { _ = fakeConn.Close() })

		// A local device registered with this router.
		localNetId := ams.NetId{192, 168, 1, 20, 1, 1}
		lConn, lPeer := net.Pipe()
		defer lPeer.Close()
		lc := NewClient(lConn, r)
		if _, err := r.Register(localNetId, 25000, lc); err != nil {
			t.Fatalf("register local: %v", err)
		}

		// A frame arriving from the remote router must be routed to the local
		// device (RunWithoutRegister -> readLoop -> routeAMS -> Forward).
		amsHdr := &ams.Header{
			TargetNetId: localNetId, TargetPort: 25000,
			SourceNetId: remoteNetId, SourcePort: 1234,
			CommandID: adsCmdRead, StateFlags: ams.AmsStateRequest, DataLength: 4,
		}
		body := append(amsHdr.Encode(), []byte("pong")...)
		frame := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdPacket)
		frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
		frame = append(frame, body...)

		if _, err := fakeConn.Write(frame); err != nil {
			t.Fatalf("write frame from fake remote: %v", err)
		}

		_ = lPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
		got := make([]byte, len(frame))
		if _, err := io.ReadFull(lPeer, got); err != nil {
			t.Fatalf("local device did not receive routed frame: %v", err)
		}
		if string(got[len(frame)-4:]) != "pong" {
			t.Errorf("routed payload = %q, want pong", got[len(frame)-4:])
		}
	})

	t.Run("InvalidNetIdClosesConn", func(t *testing.T) {
		r := NewRouter()
		t.Cleanup(r.Stop)

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err == nil {
				accepted <- c
			}
		}()

		orig := remoteRouterAddress
		remoteRouterAddress = func(rc RemoteConnection) string { return ln.Addr().String() }
		t.Cleanup(func() { remoteRouterAddress = orig })

		// Dial succeeds, but the NetId is invalid: connectRemote must close the
		// dialed connection and register nothing.
		r.connectRemote(RemoteConnection{
			Name: "remote", Address: "127.0.0.1",
			NetId: "bogus", Type: "TCP_IP",
		})

		r.mu.RLock()
		n := len(r.remotes)
		r.mu.RUnlock()
		if n != 0 {
			t.Errorf("remotes = %d, want 0 (invalid NetId must not register)", n)
		}

		select {
		case c := <-accepted:
			// The connection was dialed then closed by connectRemote.
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := io.ReadFull(c, make([]byte, 1)); err == nil {
				t.Error("expected closed connection, got data")
			}
			_ = c.Close()
		case <-time.After(2 * time.Second):
			t.Fatal("fake remote did not accept a connection")
		}
	})
}

// TestStartWithRemoteConnections covers Start's remote-connection startup:
// every RemoteConnections entry spawns a connectRemote goroutine. The
// non-TCP_IP entry is ignored, and the TCP_IP entry dials — here pointed at a
// closed port via the remoteRouterAddress seam, so the dial fails fast.
func TestStartWithRemoteConnections(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	dir := t.TempDir()
	content := fmt.Sprintf(
		`{"AmsRouter": {"Name": "TestRouter", "NetId": "192.168.1.20.1.1", "TcpPort": %d, "RemoteConnections": [
			{"Name": "ignored", "Address": "127.0.0.1", "NetId": "10.0.0.2.1.1", "Type": "UDP"},
			{"Name": "dial-fail", "Address": "127.0.0.1", "NetId": "10.0.0.3.1.1", "Type": "TCP_IP"}
		]}}`,
		freePort(t))
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(content), 0o666); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	t.Chdir(dir)

	orig := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string { return "127.0.0.1:1" }
	t.Cleanup(func() { remoteRouterAddress = orig })

	r := NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(r.Stop)

	// Give the goroutines time to run and fail; nothing may be registered.
	time.Sleep(200 * time.Millisecond)
	r.mu.RLock()
	n := len(r.remotes)
	r.mu.RUnlock()
	if n != 0 {
		t.Errorf("remotes = %d, want 0 after the failed dial", n)
	}
}

// TestRouteAMSForwardErrorLogs covers routeAMS's failure branch: a device
// sends a frame addressed to a destination with no route, Forward fails, the
// error is logged, and the connection stays usable.
func TestRouteAMSForwardErrorLogs(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	dir := t.TempDir()
	writeSettings(t, dir, "192.168.1.20.1.1", freePort(t))

	r := NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(r.Stop)

	cfg, err := LoadConfig(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	conn, _ := dialAndRegister(t, cfg.AmsRouter.TcpPort)

	// Addressed to a NetId+port that has no route and no remote.
	amsHdr := &ams.Header{
		TargetNetId: ams.NetId{10, 9, 8, 7, 1, 1}, TargetPort: 1234,
		SourceNetId: ams.NetId{192, 168, 1, 20, 1, 1}, SourcePort: 3456,
		CommandID: adsCmdRead, StateFlags: ams.AmsStateRequest, DataLength: 4,
	}
	body := append(amsHdr.Encode(), []byte("nope")...)
	frame := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdPacket)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
	frame = append(frame, body...)

	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("write frame to unknown destination: %v", err)
	}

	// The forward error must not kill the connection: a second frame is
	// still accepted.
	time.Sleep(100 * time.Millisecond)
	if _, err := conn.Write(frame); err != nil {
		t.Errorf("connection died after a forward error: %v", err)
	}
}
