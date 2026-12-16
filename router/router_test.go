package router

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/allocator"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()

	t.Run("OfficialFormat", func(t *testing.T) {
		// The official Beckhoff.TwinCAT.Ads.TcpRouter appsettings.json
		// schema, including the optional TcpPort and the Logging section
		// this router does not use.
		path := filepath.Join(dir, "appsettings.json")
		content := `{
  "AmsRouter": {
    "Name": "MyLocalSystem",
    "NetId": "192.168.1.20.1.1",
    "TcpPort": 50000,
    "RemoteConnections": [
      {
        "Name": "RemoteSystem1",
        "Address": "RemoteSystem1",
        "NetId": "192.168.1.21.1.1",
        "Type": "TCP_IP"
      }
    ]
  },
  "Logging": {
    "LogLevel": {
      "Default": "Information"
    }
  }
}`
		if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
			t.Fatalf("write config: %v", err)
		}

		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.AmsRouter.Name != "MyLocalSystem" {
			t.Errorf("Name = %q, want %q", cfg.AmsRouter.Name, "MyLocalSystem")
		}
		if cfg.AmsRouter.NetId != "192.168.1.20.1.1" {
			t.Errorf("NetId = %q, want %q", cfg.AmsRouter.NetId, "192.168.1.20.1.1")
		}
		if cfg.AmsRouter.TcpPort != 50000 {
			t.Errorf("TcpPort = %d, want 50000", cfg.AmsRouter.TcpPort)
		}
		if len(cfg.AmsRouter.RemoteConnections) != 1 {
			t.Fatalf("RemoteConnections = %d, want 1", len(cfg.AmsRouter.RemoteConnections))
		}
		rc := cfg.AmsRouter.RemoteConnections[0]
		if rc.Name != "RemoteSystem1" || rc.Address != "RemoteSystem1" ||
			rc.NetId != "192.168.1.21.1.1" || rc.Type != "TCP_IP" {
			t.Errorf("remote connection = %+v, want RemoteSystem1/192.168.1.21.1.1/TCP_IP", rc)
		}
	})

	t.Run("TcpPortAbsent", func(t *testing.T) {
		path := filepath.Join(dir, "settings.json")
		content := `{"AmsRouter": {"Name": "x", "NetId": "1.2.3.4.5.6", "RemoteConnections": []}}`
		if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
			t.Fatalf("write config: %v", err)
		}

		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.AmsRouter.TcpPort != 0 {
			t.Errorf("TcpPort = %d, want 0 (Start applies the standard default)", cfg.AmsRouter.TcpPort)
		}
	})

	t.Run("OfficialPeerFlag", func(t *testing.T) {
		path := filepath.Join(dir, "officialpeer.json")
		content := `{"AmsRouter": {"Name": "x", "NetId": "1.2.3.4.5.6", "RemoteConnections": [
			{"Name": "official", "Address": "10.0.0.2", "NetId": "2.3.4.5.6.1", "Type": "TCP_IP", "OfficialPeer": true},
			{"Name": "goPeer", "Address": "10.0.0.3", "NetId": "3.4.5.6.7.1", "Type": "TCP_IP"}
		]}}`
		if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
			t.Fatalf("write config: %v", err)
		}

		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if len(cfg.AmsRouter.RemoteConnections) != 2 {
			t.Fatalf("RemoteConnections = %d, want 2", len(cfg.AmsRouter.RemoteConnections))
		}
		if !cfg.AmsRouter.RemoteConnections[0].OfficialPeer {
			t.Error("OfficialPeer = false, want true for the official peer")
		}
		if cfg.AmsRouter.RemoteConnections[1].OfficialPeer {
			t.Error("OfficialPeer = true for an absent flag, want false (hello stays the default)")
		}
	})

	t.Run("MissingFile", func(t *testing.T) {
		if _, err := LoadConfig(filepath.Join(dir, "nope.json")); err == nil {
			t.Error("missing file should fail")
		}
	})

	t.Run("InvalidJSON", func(t *testing.T) {
		path := filepath.Join(dir, "bad.json")
		if err := os.WriteFile(path, []byte("{invalid"), 0o666); err != nil {
			t.Fatalf("write config: %v", err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Error("invalid JSON should fail")
		}
	})
}

func TestForwardToLocalRoute(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	conn, peer := net.Pipe()
	defer peer.Close()
	target := NewClient(conn, r)
	if _, err := r.Register(r.localNetId, 851, target); err != nil {
		t.Fatalf("register: %v", err)
	}

	payload := []byte("hello router")
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, len(payload))
		if _, err := io.ReadFull(peer, buf); err == nil {
			got <- buf
		}
	}()

	if err := r.Forward(r.localNetId, 851, payload); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	select {
	case b := <-got:
		if !bytes.Equal(b, payload) {
			t.Errorf("forwarded = %q, want %q", b, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarded data")
	}
}

func TestForwardRemoteFallback(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()

	remoteNetId := ams.NetId{10, 9, 8, 7, 1, 1}
	conn, peer := net.Pipe()
	defer peer.Close()
	remote := NewClient(conn, r)
	r.mu.Lock()
	r.remotes[remoteNetId] = remote
	r.mu.Unlock()

	payload := []byte("over the wire")
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, len(payload))
		if _, err := io.ReadFull(peer, buf); err == nil {
			got <- buf
		}
	}()

	// Any port under the remote NetId falls back to the remote router.
	if err := r.Forward(remoteNetId, 1234, payload); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	select {
	case b := <-got:
		if !bytes.Equal(b, payload) {
			t.Errorf("forwarded = %q, want %q", b, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarded data")
	}
}

// TestRemoteConnectionRoutesToLocal verifies the remote-router receive path.
// Frames arriving on a remote router connection (RunWithoutRegister) are
// routed onward to local devices registered with this router. This is the
// mirror of TestForwardRemoteFallback. It covers the receiving side of a
// two-router setup without binding the standard AMS/TCP port (48898), which
// the integration tests must leave free for the client package.
func TestRemoteConnectionRoutesToLocal(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()

	// A local device (like an ADS server) registered under this router.
	localNetId := ams.NetId{192, 168, 1, 20, 1, 1}
	localConn, localPeer := net.Pipe()
	defer localPeer.Close()
	localClient := NewClient(localConn, r)
	if _, err := r.Register(localNetId, 25000, localClient); err != nil {
		t.Fatalf("register local: %v", err)
	}

	// A remote router connection: frames arriving here are routed onward to
	// local routes. RunWithoutRegister is what connectRemote starts once a
	// remote router has dialed in.
	remoteNetId := ams.NetId{10, 0, 0, 2, 1, 1}
	remoteConn, remotePeer := net.Pipe()
	defer remotePeer.Close()
	remoteClient := NewClient(remoteConn, r)
	remoteClient.netId = remoteNetId
	r.mu.Lock()
	r.remotes[remoteNetId] = remoteClient
	r.mu.Unlock()
	go remoteClient.RunWithoutRegister()

	// Build an AMS/TCP frame from the remote targeting the local device.
	// routeAMS only inspects the AMS target address, so the command word is
	// not significant here (0x0002 = ADS read).
	amsHdr := &ams.Header{
		TargetNetId: localNetId,
		TargetPort:  25000,
		SourceNetId: remoteNetId,
		SourcePort:  1234,
		CommandID:   0x0002,
		StateFlags:  ams.AmsStateRequest,
		DataLength:  4,
		InvokeID:    7,
	}
	body := append(amsHdr.Encode(), []byte("ping")...)
	frame := make([]byte, 0, ams.TcpHeaderSize+len(body))
	frame = binary.LittleEndian.AppendUint16(frame, ams.AmsTcpCmdPacket)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
	frame = append(frame, body...)

	// Send the frame in from the remote router connection. net.Pipe is
	// synchronous, so this returns once the remote client's read loop has
	// consumed it and handed it to routeAMS/Forward.
	if _, err := remotePeer.Write(frame); err != nil {
		t.Fatalf("write frame to remote: %v", err)
	}

	// The local device must receive the frame, byte for byte, on its own
	// connection.
	_ = localPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len(frame))
	if _, err := io.ReadFull(localPeer, got); err != nil {
		t.Fatalf("local device did not receive forwarded frame: %v", err)
	}
	if !bytes.Equal(got, frame) {
		t.Errorf("forwarded frame = % X, want % X", got, frame)
	}
}

// TestConnectRemoteGuardClauses verifies connectRemote's early returns. They
// need no network: a non-TCP_IP connection type and an already-stopped router
// must both bail out without dialing or registering a remote. The
// dial-and-register happy path is exercised end to end through
// TestRemoteConnectionRoutesToLocal (RunWithoutRegister). It is only reachable
// here with a listener on the standard port 48898, which the test suite must
// leave free (the client package binds it).
func TestConnectRemoteGuardClauses(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	t.Run("NonTCPTypeIsSkipped", func(t *testing.T) {
		r := NewRouter()
		r.connectRemote(RemoteConnection{
			Name:    "remote",
			Address: "127.0.0.1",
			NetId:   "10.0.0.2.1.1",
			Type:    "AMS", // not TCP_IP
		})

		r.mu.RLock()
		n := len(r.remotes)
		r.mu.RUnlock()
		if n != 0 {
			t.Errorf("remotes = %d, want 0 (non-TCP_IP type must not connect)", n)
		}
	})

	t.Run("StoppedRouterDoesNotConnect", func(t *testing.T) {
		r := NewRouter()
		r.Stop()
		r.connectRemote(RemoteConnection{
			Name:    "remote",
			Address: "127.0.0.1",
			NetId:   "10.0.0.2.1.1",
			Type:    "TCP_IP",
		})

		r.mu.RLock()
		n := len(r.remotes)
		r.mu.RUnlock()
		if n != 0 {
			t.Errorf("remotes = %d, want 0 (stopped router must not connect)", n)
		}
	})
}

func TestForwardUnknownDestination(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()

	err := r.Forward(ams.NetId{1, 1, 1, 1, 1, 1}, 851, []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "destination not found") {
		t.Errorf("err = %v, want destination not found", err)
	}
}

func TestForwardAfterStop(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.Stop()

	if err := r.Forward(ams.NetId{1, 1, 1, 1, 1, 1}, 851, []byte("x")); err == nil ||
		!strings.Contains(err.Error(), "router stopped") {
		t.Errorf("err = %v, want router stopped", err)
	}
}

func TestUnregister(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	conn1, peer1 := net.Pipe()
	defer peer1.Close()
	conn2, peer2 := net.Pipe()
	defer peer2.Close()
	c1 := NewClient(conn1, r)
	c2 := NewClient(conn2, r)

	if _, err := r.Register(r.localNetId, 851, c1); err != nil {
		t.Fatalf("register: %v", err)
	}

	// Unregistering with the wrong client must keep the route.
	r.Unregister(r.localNetId, 851, c2)
	r.mu.RLock()
	_, ok := r.routes[routeKey{netId: r.localNetId, port: 851}]
	r.mu.RUnlock()
	if !ok {
		t.Error("route removed by unregister of a different client")
	}

	// Unregistering with the owning client removes it.
	r.Unregister(r.localNetId, 851, c1)
	r.mu.RLock()
	_, ok = r.routes[routeKey{netId: r.localNetId, port: 851}]
	r.mu.RUnlock()
	if ok {
		t.Error("route still registered after unregister")
	}
}

func TestRemoveClient(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}
	remoteNetId := ams.NetId{10, 9, 8, 7, 1, 1}

	conn, peer := net.Pipe()
	defer peer.Close()
	c := NewClient(conn, r)

	if _, err := r.Register(r.localNetId, 851, c); err != nil {
		t.Fatalf("register: %v", err)
	}
	r.mu.Lock()
	r.clients[c] = struct{}{}
	r.remotes[remoteNetId] = c
	r.mu.Unlock()

	r.RemoveClient(c)

	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := r.clients[c]; ok {
		t.Error("client still in clients map")
	}
	if _, ok := r.routes[routeKey{netId: r.localNetId, port: 851}]; ok {
		t.Error("route still registered")
	}
	if _, ok := r.remotes[remoteNetId]; ok {
		t.Error("remote still registered")
	}
}

// feedFrame writes one AMS/TCP frame ([6-byte header][body]) to the peer end
// of a pipe connection.
func feedFrame(t *testing.T, peer net.Conn, command uint16, body []byte) {
	t.Helper()
	frame := binary.LittleEndian.AppendUint16(nil, command)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
	frame = append(frame, body...)
	if _, err := peer.Write(frame); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

func TestReadLoopPortClose(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	conn, peer := net.Pipe()
	defer peer.Close()

	c := NewClient(conn, r)
	c.netId = r.localNetId
	c.port = 40000
	if _, err := r.Register(c.netId, c.port, c); err != nil {
		t.Fatalf("register: %v", err)
	}

	done := make(chan struct{})
	go func() {
		c.readLoop()
		close(done)
	}()

	// An official PortClose must end the read loop.
	feedFrame(t, peer, ams.AmsTcpCmdPortClose, []byte{byte(c.port), 0})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop did not return on PortClose")
	}
}

func TestReadLoopShortPacket(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()

	conn, peer := net.Pipe()
	defer peer.Close()

	c := NewClient(conn, r)
	done := make(chan struct{})
	go func() {
		c.readLoop()
		close(done)
	}()

	// An AMS packet shorter than the 32-byte AMS header must end the loop.
	feedFrame(t, peer, ams.AmsTcpCmdPacket, make([]byte, 10))

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop did not return on short AMS packet")
	}
}

func TestReadLoopUnknownCommandContinues(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()

	conn, peer := net.Pipe()
	defer peer.Close()

	c := NewClient(conn, r)
	done := make(chan struct{})
	go func() {
		c.readLoop()
		close(done)
	}()

	// Unknown commands are logged and ignored; the loop keeps going...
	feedFrame(t, peer, 0x9999, nil)
	// ...until a PortClose ends it.
	feedFrame(t, peer, ams.AmsTcpCmdPortClose, []byte{0, 0})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop did not return after unknown command + PortClose")
	}
}

func TestRouteAMS(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	conn, peer := net.Pipe()
	defer peer.Close()
	target := NewClient(conn, r)
	if _, err := r.Register(r.localNetId, 851, target); err != nil {
		t.Fatalf("register: %v", err)
	}

	// A complete AMS/TCP frame addressed to localNetId:851. routeAMS takes
	// ownership of the frame and recycles it, so build it from the pool.
	amsBody := (&ams.Header{
		TargetNetId: r.localNetId,
		TargetPort:  851,
		CommandID:   2,
	}).Encode()
	frame := allocator.GetBuffer(ams.TcpHeaderSize + len(amsBody))
	copy(frame[ams.TcpHeaderSize:], amsBody)
	want := append([]byte(nil), frame...)

	src := NewClient(nil, r)
	go src.routeAMS(frame)
	peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len(want))
	if _, err := io.ReadFull(peer, got); err != nil {
		t.Fatalf("read forwarded packet: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("forwarded = % X, want % X", got, want)
	}
}

func TestSendAndShutdown(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	conn, peer := net.Pipe()
	defer peer.Close()
	c := NewClient(conn, r)
	c.netId = r.localNetId
	c.port = 40000
	if _, err := r.Register(c.netId, c.port, c); err != nil {
		t.Fatalf("register: %v", err)
	}

	readDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 3)
		_, err := io.ReadFull(peer, buf)
		if err == nil && string(buf) != "abc" {
			err = errors.New("wrong data")
		}
		readDone <- err
	}()

	if err := c.Send([]byte("abc")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := <-readDone; err != nil {
		t.Fatalf("peer did not receive data: %v", err)
	}

	// Shutdown unregisters the route and closes the connection.
	c.shutdown()

	r.mu.RLock()
	_, ok := r.routes[routeKey{netId: c.netId, port: c.port}]
	r.mu.RUnlock()
	if ok {
		t.Error("route still registered after shutdown")
	}

	peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(peer, make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("peer read err = %v, want EOF after shutdown", err)
	}
}

func TestRegisterPortExhaustion(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	// Occupy the whole dynamic client range.
	r.mu.Lock()
	for p := ams.AmsPortClientFirst; p <= ams.AmsPortClientLast; p++ {
		r.routes[routeKey{netId: r.localNetId, port: p}] = nil
	}
	r.mu.Unlock()

	if _, err := r.Register(r.localNetId, ams.AmsPortUnfixed, NewClient(nil, r)); err == nil ||
		!strings.Contains(err.Error(), "no free AMS port") {
		t.Errorf("err = %v, want no free AMS port", err)
	}

	// An explicit port outside the dynamic range still works.
	port, err := r.Register(r.localNetId, 851, NewClient(nil, r))
	if err != nil || port != 851 {
		t.Errorf("register = (%d, %v), want (851, nil)", port, err)
	}
}

func TestRegisterSkipsTakenPorts(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	if _, err := r.Register(r.localNetId, ams.AmsPortClientFirst, NewClient(nil, r)); err != nil {
		t.Fatalf("register first: %v", err)
	}
	if _, err := r.Register(r.localNetId, ams.AmsPortClientFirst+1, NewClient(nil, r)); err != nil {
		t.Fatalf("register second: %v", err)
	}

	port, err := r.Register(r.localNetId, ams.AmsPortUnfixed, NewClient(nil, r))
	if err != nil {
		t.Fatalf("register unfixed: %v", err)
	}
	if want := ams.AmsPortClientFirst + 2; port != want {
		t.Errorf("assigned port = %d, want %d", port, want)
	}
}

func TestForwardSendFailure(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	// registerConn returns a client registered under localNetId:40001 over
	// the given connection.
	registerConn := func(conn net.Conn) *Client {
		c := NewClient(conn, r)
		c.netId = r.localNetId
		c.port = 40001
		if _, err := r.Register(c.netId, c.port, c); err != nil {
			t.Fatalf("register: %v", err)
		}
		return c
	}
	data := make([]byte, ams.TcpHeaderSize+ams.HeaderSize)

	t.Run("deadline failure", func(t *testing.T) {
		// A closed net.Pipe fails even SetWriteDeadline.
		conn, peer := net.Pipe()
		defer conn.Close()
		peer.Close()
		registerConn(conn)

		if err := r.Forward(r.localNetId, 40001, data); err == nil {
			t.Error("Forward err = nil, want deadline error on the dead connection")
		}
	})

	t.Run("send failure", func(t *testing.T) {
		// A TCP connection whose peer is gone. The deadline can still be
		// set, but the write itself fails once the reset has landed. Warm
		// the connection up with request writes until one fails. Then the
		// Forward write deterministically hits the send-error branch.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		peerCh := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err == nil {
				peerCh <- c
			}
		}()
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		peer := <-peerCh
		defer ln.Close()
		peer.Close() // the destination is gone; writes will be reset

		for i := 0; i < 100; i++ {
			if _, err := conn.Write([]byte("x")); err != nil {
				break // reset landed: the connection is in the failed state
			}
			time.Sleep(10 * time.Millisecond)
		}
		registerConn(conn)

		if err := r.Forward(r.localNetId, 40001, data); err == nil {
			t.Error("Forward err = nil, want send error on the dead connection")
		}
	})

	t.Run("send timeout", func(t *testing.T) {
		// A peer that never reads: the write blocks until the forward
		// deadline expires.
		conn, peer := net.Pipe()
		defer conn.Close()
		defer peer.Close()
		registerConn(conn)

		old := forwardTimeout
		forwardTimeout = 50 * time.Millisecond
		defer func() { forwardTimeout = old }()

		err := r.Forward(r.localNetId, 40001, data)
		if err == nil || !strings.Contains(err.Error(), "timeout") {
			t.Errorf("Forward err = %v, want timeout error", err)
		}
	})
}

func TestRegisterReplacesExistingRoute(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	// A second client registering the same NetId+port replaces the first
	// (with a warning) instead of failing or creating a duplicate route.
	first := NewClient(nil, r)
	second := NewClient(nil, r)
	if _, err := r.Register(r.localNetId, 851, first); err != nil {
		t.Fatalf("first register: %v", err)
	}
	port, err := r.Register(r.localNetId, 851, second)
	if err != nil || port != 851 {
		t.Fatalf("second register = (%d, %v), want (851, nil)", port, err)
	}

	r.mu.RLock()
	got := r.routes[routeKey{netId: r.localNetId, port: 851}]
	r.mu.RUnlock()
	if got != second {
		t.Error("route still points at the first client")
	}
}

func TestRemoteRouterAddressDefault(t *testing.T) {
	// The production default reaches remote routers on the standard AMS/TCP
	// port, whatever address the route carries.
	addr := remoteRouterAddress(RemoteConnection{Address: "192.168.1.21"})
	if want := "192.168.1.21:48898"; addr != want {
		t.Errorf("remoteRouterAddress = %q, want %q", addr, want)
	}
}

func TestConnectRemoteDialFailure(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()

	// Point the dial at a closed port: the single dial attempt fails and is
	// logged, without registering a remote or panicking. (The retry loop
	// around it is covered by TestConnectRemoteRetriesOnFailure.)
	old := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string { return "127.0.0.1:1" }
	defer func() { remoteRouterAddress = old }()

	netid, err := ams.ParseNetId("192.168.1.21.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	rc := RemoteConnection{
		Name:    "remote",
		Address: "127.0.0.1",
		NetId:   "192.168.1.21.1.1",
		Type:    "TCP_IP",
	}
	if err := r.dialRemote(rc, netid); err == nil {
		t.Error("dialRemote to a closed port should fail")
	}

	r.mu.RLock()
	n := len(r.remotes)
	r.mu.RUnlock()
	if n != 0 {
		t.Errorf("remotes = %d, want 0 after a failed dial", n)
	}
}

// TestPeerClosedNoteOnDisconnect covers the disconnect announcement. A
// registered client that forwarded packets to a local route gets a
// peer-closed note (ams.RouterNotePeerClosed, carrying the client's AMS
// identity) sent to that route when it disconnects. Go servers use this
// signal to reap the client's orphaned notifications and fire lifecycle
// hooks. Peers are recorded only for successful forwards. Failed forwards
// (unknown destinations) record nothing.
func TestPeerClosedNoteOnDisconnect(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	// The server route: receives the forwarded packet and the note.
	srvConn, srvPeer := net.Pipe()
	defer srvConn.Close()
	srv := NewClient(srvConn, r)
	if _, err := r.Register(r.localNetId, 851, srv); err != nil {
		t.Fatalf("register server: %v", err)
	}

	// The client: registered (PortConnect done). It forwards one packet to
	// the server route. net.Pipe is synchronous, so the forward runs in
	// its own goroutine while the main goroutine reads (as in
	// TestRouteAMS).
	cliConn, _ := net.Pipe()
	cli := NewClient(cliConn, r)
	cli.netId = r.localNetId
	cli.port = 40000
	cli.registered = true
	if _, err := r.Register(cli.netId, cli.port, cli); err != nil {
		t.Fatalf("register client: %v", err)
	}

	amsBody := (&ams.Header{
		TargetNetId: r.localNetId,
		TargetPort:  851,
		CommandID:   2,
	}).Encode()
	frame := allocator.GetBuffer(ams.TcpHeaderSize + len(amsBody))
	copy(frame[ams.TcpHeaderSize:], amsBody)

	forwardDone := make(chan struct{})
	go func() { cli.routeAMS(frame); close(forwardDone) }()

	srvPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, ams.TcpHeaderSize+len(amsBody))
	if _, err := io.ReadFull(srvPeer, got); err != nil {
		t.Fatalf("read forwarded packet: %v", err)
	}
	<-forwardDone // the forward completed: the peer is recorded

	// A failed forward (unknown destination) records no peer.
	unknown := (&ams.Header{
		TargetNetId: ams.NetId{10, 0, 0, 1, 1, 1},
		TargetPort:  851,
		CommandID:   2,
	}).Encode()
	f2 := allocator.GetBuffer(ams.TcpHeaderSize + len(unknown))
	copy(f2[ams.TcpHeaderSize:], unknown)
	cli.routeAMS(f2) // no write happens: the destination is unknown
	if len(cli.peers) != 1 {
		t.Errorf("peers = %v, want only the server route", cli.peers)
	}

	// Disconnect: the note goes to the server route, carrying the
	// client's identity. The note write is synchronous on net.Pipe and
	// blocks until the peer reads. So the read must run concurrently with
	// shutdown, which performs the write.
	type noteResult struct {
		cmd    uint16
		length uint32
		netId  ams.NetId
		port   uint16
		ok     bool
		err    error
	}
	resCh := make(chan noteResult, 1)
	go func() {
		srvPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
		hdr := make([]byte, ams.TcpHeaderSize)
		if _, err := io.ReadFull(srvPeer, hdr); err != nil {
			resCh <- noteResult{err: err}
			return
		}
		payload := make([]byte, ams.RouterNotePeerClosedSize)
		if _, err := io.ReadFull(srvPeer, payload); err != nil {
			resCh <- noteResult{err: err}
			return
		}
		netId, port, ok := ams.ParseRouterNotePeerClosed(payload)
		resCh <- noteResult{
			cmd:    binary.LittleEndian.Uint16(hdr[0:2]),
			length: binary.LittleEndian.Uint32(hdr[2:6]),
			netId:  netId,
			port:   port,
			ok:     ok,
		}
	}()

	cli.shutdown()

	res := <-resCh
	if res.err != nil {
		t.Fatalf("read note: %v", res.err)
	}
	if res.cmd != ams.AmsTcpCmdPeerClosedNote {
		t.Errorf("note command = 0x%04X, want AmsTcpCmdPeerClosedNote (0x1004)", res.cmd)
	}
	if res.length != ams.RouterNotePeerClosedSize {
		t.Errorf("note length = %d, want %d", res.length, ams.RouterNotePeerClosedSize)
	}
	if !res.ok {
		t.Fatal("note payload is not a peer-closed note")
	}
	if res.netId != cli.netId || res.port != cli.port {
		t.Errorf("note identity = %v:%d, want %v:%d (the disconnecting client)",
			res.netId, res.port, cli.netId, cli.port)
	}
}

// TestPeerClosedNoteNotAnnouncedByRemotes checks that an unregistered
// (remote-router) connection neither records peers nor announces its
// disconnect. Remote routers manage their own clients.
func TestPeerClosedNoteNotAnnouncedByRemotes(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	srvConn, srvPeer := net.Pipe()
	defer srvConn.Close()
	srv := NewClient(srvConn, r)
	if _, err := r.Register(r.localNetId, 851, srv); err != nil {
		t.Fatalf("register server: %v", err)
	}

	// A remote-router connection: netId set (like connectRemote does),
	// but never registered through PortConnect.
	remoteConn, _ := net.Pipe()
	remote := NewClient(remoteConn, r)
	remote.netId = ams.NetId{192, 168, 1, 21, 1, 1}

	amsBody := (&ams.Header{
		TargetNetId: r.localNetId,
		TargetPort:  851,
		CommandID:   2,
	}).Encode()
	frame := allocator.GetBuffer(ams.TcpHeaderSize + len(amsBody))
	copy(frame[ams.TcpHeaderSize:], amsBody)

	remoteDone := make(chan struct{})
	go func() { remote.routeAMS(frame); close(remoteDone) }()

	srvPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, ams.TcpHeaderSize+len(amsBody))
	if _, err := io.ReadFull(srvPeer, got); err != nil {
		t.Fatalf("read forwarded packet: %v", err)
	}
	<-remoteDone

	if len(remote.peers) != 0 {
		t.Errorf("remote peers = %v, want none", remote.peers)
	}

	// The remote disconnects: no note may reach the server route.
	remote.shutdown()

	srvPeer.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := srvPeer.Read(make([]byte, 1)); err == nil {
		t.Error("server received a note from a remote-router disconnect, want silence")
	}
}
