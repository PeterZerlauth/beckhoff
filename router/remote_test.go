package router

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

// amsTestFrame builds an AMS/TCP packet frame addressed to target:targetPort
// from source:sourcePort carrying payload.
func amsTestFrame(target ams.NetId, targetPort uint16, source ams.NetId, sourcePort uint16, payload string) []byte {
	hdr := &ams.Header{
		TargetNetId: target, TargetPort: targetPort,
		SourceNetId: source, SourcePort: sourcePort,
		CommandID:  adsCmdRead,
		StateFlags: ams.AmsStateRequest,
		DataLength: uint32(len(payload)),
		InvokeID:   7,
	}
	body := append(hdr.Encode(), payload...)
	frame := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdPacket)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
	return append(frame, body...)
}

// helloFrame builds the AMS/TCP frame a dialing router sends to announce a
// router-to-router link.
func helloFrame(netId ams.NetId) []byte {
	frame := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdRouterHello)
	frame = binary.LittleEndian.AppendUint32(frame, ams.RouterHelloSize)
	return append(frame, ams.BuildRouterHello(netId)...)
}

func TestAdoptRemoteFirstWins(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()

	netid := ams.NetId{10, 0, 0, 2, 1, 1}
	conn1, peer1 := net.Pipe()
	defer peer1.Close()
	conn2, peer2 := net.Pipe()
	defer peer2.Close()
	c1 := NewClient(conn1, r)
	c2 := NewClient(conn2, r)

	if !r.adoptRemote(netid, c1) {
		t.Fatal("first adoption failed")
	}
	if r.adoptRemote(netid, c2) {
		t.Error("second adoption succeeded, want first-wins rejection")
	}
	if !r.remoteAlive(netid) {
		t.Error("remoteAlive = false after adoption")
	}
}

// TestDialRemoteRejectsSelfDial verifies the self-dial guard: a remote whose
// address is this router's own listener must not adopt a route on the
// outbound dial — doing so would permanently occupy the NetId and block the
// inbound adoption paths (IP match / router hello) for it. The route must
// stay free for a later inbound adoption.
func TestDialRemoteRejectsSelfDial(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	t.Cleanup(r.Stop)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	r.listener = ln

	netid := ams.NetId{192, 168, 1, 21, 1, 1}

	orig := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string { return ln.Addr().String() }
	t.Cleanup(func() { remoteRouterAddress = orig })

	// The dial lands on the router's own listener; the guard must refuse
	// it instead of adopting the self-connection.
	if err := r.dialRemote(RemoteConnection{
		Name: "self", Address: "127.0.0.1",
		NetId: netid.String(), Type: "TCP_IP", OfficialPeer: true,
	}, netid); !errors.Is(err, errSelfRemote) {
		t.Fatalf("dialRemote err = %v, want errSelfRemote", err)
	}

	if r.remoteAlive(netid) {
		t.Error("self-dial adopted a route; route must stay free for inbound peers")
	}

	// With the self-dial refused, the inbound path must still be able to
	// adopt the NetId.
	peerConn, peer := net.Pipe()
	defer peer.Close()
	if !r.adoptRemote(netid, NewClient(peerConn, r)) {
		t.Error("inbound adoption after refused self-dial failed; route must be free")
	}
}

// TestConnectRemoteHelloAnnouncement verifies that dialRemote announces the
// link with a router hello carrying the sender's own (local) NetId.
func TestConnectRemoteHelloAnnouncement(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	localNetId, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse local netid: %v", err)
	}
	r.localNetId = localNetId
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

	// dialRemote performs one synchronous dial: connect, adopt and send the
	// hello, so the announcement is on the wire when it returns.
	remoteNetId, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse remote netid: %v", err)
	}
	if err := r.dialRemote(RemoteConnection{
		Name: "remote", Address: "127.0.0.1",
		NetId: "10.0.0.2.1.1", Type: "TCP_IP",
	}, remoteNetId); err != nil {
		t.Fatalf("dialRemote: %v", err)
	}

	var conn net.Conn
	select {
	case conn = <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("fake remote did not accept a connection")
	}
	t.Cleanup(func() { _ = conn.Close() })

	// The first frame on the connection must be the hello.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var tcp [ams.TcpHeaderSize]byte
	if _, err := io.ReadFull(conn, tcp[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	if cmd := binary.LittleEndian.Uint16(tcp[0:2]); cmd != ams.AmsTcpCmdRouterHello {
		t.Fatalf("first command = 0x%04X, want RouterHello (0x1005)", cmd)
	}
	length := binary.LittleEndian.Uint32(tcp[2:6])
	body := make([]byte, length)
	if _, err := io.ReadFull(conn, body); err != nil {
		t.Fatalf("read frame body: %v", err)
	}
	// The hello must announce the sender's own NetId, not the dialed one.
	gotNetId, ok := ams.ParseRouterHello(body)
	if !ok || gotNetId != localNetId {
		t.Errorf("hello announces %v, want local %v", gotNetId, localNetId)
	}
}

// TestDialRemoteOfficialPeerSuppressesHello verifies the official-peer mode:
// a remote flagged OfficialPeer dials like normal but never puts the router
// hello on the wire — official routers close connections that carry it.
func TestDialRemoteOfficialPeerSuppressesHello(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	localNetId, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse local netid: %v", err)
	}
	r.localNetId = localNetId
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

	remoteNetId, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse remote netid: %v", err)
	}
	if err := r.dialRemote(RemoteConnection{
		Name: "official", Address: "127.0.0.1",
		NetId: "10.0.0.2.1.1", Type: "TCP_IP", OfficialPeer: true,
	}, remoteNetId); err != nil {
		t.Fatalf("dialRemote: %v", err)
	}

	var conn net.Conn
	select {
	case conn = <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("fake remote did not accept a connection")
	}
	t.Cleanup(func() { _ = conn.Close() })

	// The link must be adopted locally even without the hello announcement.
	if !r.remoteAlive(remoteNetId) {
		t.Error("remoteAlive = false after OfficialPeer dial")
	}

	// Nothing may arrive on the wire: an official peer closes the connection
	// on the hello frame, so the dial must stay silent until real traffic.
	_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 1)
	if n, err := conn.Read(buf); err == nil {
		t.Fatalf("OfficialPeer dial sent %d byte(s) on the wire, want silence", n)
	}
}

// TestConnectRemoteRetriesOnFailure verifies the reconnect loop: when a
// route drops (here: the peer closes every connection), the next round
// dials again instead of giving up.
func TestConnectRemoteRetriesOnFailure(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	// Shorten the timing knobs so the test converges quickly.
	origBackoff, origHealth := initialRemoteBackoff, remoteHealthInterval
	initialRemoteBackoff, remoteHealthInterval = 10*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		initialRemoteBackoff, remoteHealthInterval = origBackoff, origHealth
	})

	r := NewRouter()
	t.Cleanup(r.Stop)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	attempts := make(chan struct{}, 64)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			attempts <- struct{}{}
			_ = c.Close() // reject every link immediately
		}
	}()

	orig := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string { return ln.Addr().String() }
	t.Cleanup(func() { remoteRouterAddress = orig })

	// Run the loop in the background; done lets us wait for it to exit
	// before the test ends (the cleanup restores below must not race a
	// still-dialing goroutine).
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.connectRemote(RemoteConnection{
			Name: "remote", Address: "127.0.0.1",
			NetId: "10.0.0.2.1.1", Type: "TCP_IP",
		})
	}()

	deadline := time.Now().Add(3 * time.Second)
	count := 0
	for time.Now().Before(deadline) {
		select {
		case <-attempts:
			count++
		case <-time.After(100 * time.Millisecond):
		}
		if count >= 3 {
			break
		}
	}

	// Stop the loop and wait for it to exit before the cleanups restore the
	// package-level seams.
	r.Stop()
	<-done

	if count < 3 {
		t.Fatalf("only %d dial attempts in 3s, want repeated retries", count)
	}
}

// startTestRouter starts a router on a free port with one configured remote.
func startTestRouter(t *testing.T, netidStr string, remoteNetId string) (*Router, int) {
	t.Helper()
	r := NewRouter()
	cfg := &Config{}
	cfg.AmsRouter.Name = "TestRouter"
	cfg.AmsRouter.NetId = netidStr
	cfg.AmsRouter.TcpPort = freePort(t)
	cfg.AmsRouter.RemoteConnections = []RemoteConnection{{
		Name: "remote", Address: "127.0.0.1",
		NetId: remoteNetId, Type: "TCP_IP",
	}}
	if err := r.start(cfg); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(r.Stop)
	return r, cfg.AmsRouter.TcpPort
}

// TestRouterHelloInboundAdoption verifies the inbound path: a peer that
// announces itself with a router hello for a configured NetId is adopted as
// a remote route, and AMS frames on that connection are routed onward.
func TestRouterHelloInboundAdoption(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	remoteNetIdStr := "10.0.0.2.1.1"
	r, port := startTestRouter(t, "192.168.1.20.1.1", remoteNetIdStr)

	remoteNetId, err := ams.ParseNetId(remoteNetIdStr)
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial router: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	if _, err := conn.Write(helloFrame(remoteNetId)); err != nil {
		t.Fatalf("write hello: %v", err)
	}

	// The route must be adopted.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r.remoteAlive(remoteNetId) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !r.remoteAlive(remoteNetId) {
		t.Fatal("router hello did not adopt a remote route")
	}

	// A local device; a frame from the remote link must reach it.
	localNetId := ams.NetId{192, 168, 1, 20, 1, 1}
	lConn, lPeer := net.Pipe()
	defer lPeer.Close()
	lc := NewClient(lConn, r)
	if _, err := r.Register(localNetId, 25000, lc); err != nil {
		t.Fatalf("register local: %v", err)
	}

	frame := amsTestFrame(localNetId, 25000, remoteNetId, 1234, "ping")
	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("write frame: %v", err)
	}
	_ = lPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len(frame))
	if _, err := io.ReadFull(lPeer, got); err != nil {
		t.Fatalf("local device did not receive routed frame: %v", err)
	}
	if string(got[len(frame)-4:]) != "ping" {
		t.Errorf("routed payload = %q, want ping", got[len(frame)-4:])
	}

	// A second hello for the same NetId must be rejected (first-wins): the
	// router closes that connection.
	conn2, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial router: %v", err)
	}
	defer conn2.Close()
	if _, err := conn2.Write(helloFrame(remoteNetId)); err != nil {
		t.Fatalf("write second hello: %v", err)
	}
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn2, make([]byte, 1)); err == nil {
		t.Error("second hello was accepted, want first-wins rejection")
	}
}

// TestRouterHelloUnconfiguredRejected verifies that a hello claiming an
// unconfigured NetId is refused and the connection closed.
func TestRouterHelloUnconfiguredRejected(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r, port := startTestRouter(t, "192.168.1.20.1.1", "10.0.0.2.1.1")

	strangerNetId := ams.NetId{10, 9, 8, 7, 1, 1}
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial router: %v", err)
	}
	defer conn.Close()

	if _, err := conn.Write(helloFrame(strangerNetId)); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn, make([]byte, 1)); err == nil {
		t.Error("unconfigured hello was accepted, want rejection")
	}

	time.Sleep(100 * time.Millisecond)
	if r.remoteAlive(strangerNetId) {
		t.Error("unconfigured NetId adopted a remote route")
	}
}

// TestTwoRouterEndToEnd drives two Go routers over real TCP listeners, each
// configured with the other as a remote. Two clients on one side read from a
// server on the other side in parallel through the router-to-router link.
func TestTwoRouterEndToEnd(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	netIdA, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid A: %v", err)
	}
	netIdB, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid B: %v", err)
	}

	portA, portB := freePort(t), freePort(t)

	orig := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string {
		id, err := ams.ParseNetId(rc.NetId)
		if err == nil && id == netIdB {
			return fmt.Sprintf("127.0.0.1:%d", portB)
		}
		return fmt.Sprintf("127.0.0.1:%d", portA)
	}
	t.Cleanup(func() { remoteRouterAddress = orig })

	startPair := func(netid ams.NetId, port int, remoteNetId ams.NetId) *Router {
		r := NewRouter()
		cfg := &Config{}
		cfg.AmsRouter.Name = "TestRouter"
		cfg.AmsRouter.NetId = netid.String()
		cfg.AmsRouter.TcpPort = port
		cfg.AmsRouter.RemoteConnections = []RemoteConnection{{
			Name: "peer", Address: "127.0.0.1",
			NetId: remoteNetId.String(), Type: "TCP_IP",
		}}
		if err := r.start(cfg); err != nil {
			t.Fatalf("start: %v", err)
		}
		t.Cleanup(r.Stop)
		return r
	}

	// Start B first: its initial dial to A fails (A is not listening yet)
	// and B drops into backoff. Starting A second makes A's dial the
	// uncontested winner, so the pair converges on a single link. The
	// fully simultaneous case is racy (both links can be torn down and the
	// retry loop only re-checks after the health interval); see roadmap.md.
	rB := startPair(netIdB, portB, netIdA)
	time.Sleep(300 * time.Millisecond)
	rA := startPair(netIdA, portA, netIdB)

	// Wait for the remote links to converge.
	waitRemote := func(r *Router, netid ams.NetId, what string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if r.remoteAlive(netid) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s: remote route for %v not established", what, netid)
	}
	waitRemote(rA, netIdB, "router A")
	waitRemote(rB, netIdA, "router B")

	// Server on router B: echo every request payload back to its source.
	serverConn, serverPort := dialAndRegister(t, portB)
	go func() {
		buf := make([]byte, 4096)
		for {
			_ = serverConn.SetReadDeadline(time.Now().Add(10 * time.Second))
			var tcp [ams.TcpHeaderSize]byte
			if _, err := io.ReadFull(serverConn, tcp[:]); err != nil {
				return
			}
			bodyLen := binary.LittleEndian.Uint32(tcp[2:6])
			if bodyLen == 0 || int(bodyLen) > len(buf) {
				return
			}
			body := buf[:bodyLen]
			if _, err := io.ReadFull(serverConn, body); err != nil {
				return
			}
			hdr, err := ams.Decode(body[:ams.HeaderSize])
			if err != nil {
				continue
			}
			resp := amsTestFrame(hdr.SourceNetId, hdr.SourcePort, netIdB, serverPort,
				string(body[ams.HeaderSize:]))
			if _, err := serverConn.Write(resp); err != nil {
				return
			}
		}
	}()

	// Two clients on router A read from the server in parallel: each
	// request crosses both routers and the link, and each response comes
	// back to its own client.
	connA1, portA1 := dialAndRegister(t, portA)
	connA2, portA2 := dialAndRegister(t, portA)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	readFrom := func(name string, conn net.Conn, port uint16, payload string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			frame := amsTestFrame(netIdB, serverPort, netIdA, port, payload)
			if _, err := conn.Write(frame); err != nil {
				errs <- fmt.Errorf("%s: write: %w", name, err)
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			got := make([]byte, len(frame))
			if _, err := io.ReadFull(conn, got); err != nil {
				errs <- fmt.Errorf("%s: read: %w", name, err)
				return
			}
			if body := string(got[ams.TcpHeaderSize+ams.HeaderSize:]); body != payload {
				errs <- fmt.Errorf("%s: payload = %q, want %q", name, body, payload)
			}
		}()
	}
	readFrom("client 1", connA1, portA1, "req-1")
	readFrom("client 2", connA2, portA2, "req-2")
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	// First-wins convergence: exactly one remote route per peer.
	for _, tc := range []struct {
		name  string
		r     *Router
		netid ams.NetId
	}{{"A", rA, netIdB}, {"B", rB, netIdA}} {
		r := tc.r
		r.mu.RLock()
		n := len(r.remotes)
		r.mu.RUnlock()
		if n != 1 {
			t.Errorf("router %s: remotes = %d, want 1 (first-wins convergence)", tc.name, n)
		}
	}
}

// TestRouterIPMatchInboundAdoption verifies the official router's no-handshake
// adoption model: a peer whose source IP matches a configured remote is
// adopted when its first frame is AMS data (no router hello), and that first
// frame is processed like any routed traffic.
func TestRouterIPMatchInboundAdoption(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	remoteNetIdStr := "10.0.0.2.1.1"
	r, port := startTestRouter(t, "192.168.1.20.1.1", remoteNetIdStr)

	remoteNetId, err := ams.ParseNetId(remoteNetIdStr)
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	// The peer skips the hello and sends AMS data as its first frame —
	// exactly what an official router does on a remote link.
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial router: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// A local device; the first data frame must reach it after adoption.
	localNetId := ams.NetId{192, 168, 1, 20, 1, 1}
	lConn, lPeer := net.Pipe()
	defer lPeer.Close()
	lc := NewClient(lConn, r)
	if _, err := r.Register(localNetId, 25000, lc); err != nil {
		t.Fatalf("register local: %v", err)
	}

	frame := amsTestFrame(localNetId, 25000, remoteNetId, 1234, "ping")
	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("write first data frame: %v", err)
	}

	// The route must be adopted under the configured remote's NetId.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r.remoteAlive(remoteNetId) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !r.remoteAlive(remoteNetId) {
		t.Fatal("inbound data frame did not adopt a remote route (IP match)")
	}

	// The first frame itself must have been routed to the local device.
	_ = lPeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len(frame))
	if _, err := io.ReadFull(lPeer, got); err != nil {
		t.Fatalf("local device did not receive routed first frame: %v", err)
	}
	if string(got[len(frame)-4:]) != "ping" {
		t.Errorf("routed payload = %q, want ping", got[len(frame)-4:])
	}

	// Subsequent frames on the adopted connection keep flowing.
	frame2 := amsTestFrame(localNetId, 25000, remoteNetId, 1234, "pong")
	if _, err := conn.Write(frame2); err != nil {
		t.Fatalf("write second frame: %v", err)
	}
	got2 := make([]byte, len(frame2))
	if _, err := io.ReadFull(lPeer, got2); err != nil {
		t.Fatalf("local device did not receive second frame: %v", err)
	}
	if string(got2[len(frame2)-4:]) != "pong" {
		t.Errorf("routed payload = %q, want pong", got2[len(frame2)-4:])
	}
}

// TestRouterIPMatchUnconfiguredIPRejected verifies that a data frame from a
// source IP matching no configured remote is rejected and the connection
// closed — the official CanCommunicate refusal.
func TestRouterIPMatchUnconfiguredIPRejected(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	// Point the outbound dial at a dead local port so the background
	// retry loop cannot stall Stop on a long dial timeout.
	orig := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string { return "127.0.0.1:1" }
	t.Cleanup(func() { remoteRouterAddress = orig })

	r := NewRouter()
	cfg := &Config{}
	cfg.AmsRouter.Name = "TestRouter"
	cfg.AmsRouter.NetId = "192.168.1.20.1.1"
	cfg.AmsRouter.TcpPort = freePort(t)
	cfg.AmsRouter.RemoteConnections = []RemoteConnection{{
		Name: "remote", Address: "10.9.8.7",
		NetId: "10.0.0.2.1.1", Type: "TCP_IP",
	}}
	if err := r.start(cfg); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(r.Stop)

	remoteNetId, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	// The connection arrives from 127.0.0.1; the configured remote lives
	// at 10.9.8.7, so no IP matches.
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.AmsRouter.TcpPort))
	if err != nil {
		t.Fatalf("dial router: %v", err)
	}
	defer conn.Close()

	frame := amsTestFrame(ams.NetId{192, 168, 1, 20, 1, 1}, 25000, remoteNetId, 1234, "ping")
	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("write data frame: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn, make([]byte, 1)); err == nil {
		t.Error("unmatched-IP data frame was accepted, want rejection")
	}

	time.Sleep(100 * time.Millisecond)
	if r.remoteAlive(remoteNetId) {
		t.Error("unmatched source IP adopted a remote route")
	}
}

// TestRouterIPMatchFirstWins verifies that IP-match adoption respects
// first-wins: once a route for the NetId exists (here adopted via hello), a
// second connection from a matching IP is rejected and the existing route
// stays up.
func TestRouterIPMatchFirstWins(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	remoteNetIdStr := "10.0.0.2.1.1"
	r, port := startTestRouter(t, "192.168.1.20.1.1", remoteNetIdStr)

	remoteNetId, err := ams.ParseNetId(remoteNetIdStr)
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	// Adopt the route via the hello path first.
	conn1, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial router: %v", err)
	}
	t.Cleanup(func() { _ = conn1.Close() })
	if _, err := conn1.Write(helloFrame(remoteNetId)); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r.remoteAlive(remoteNetId) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !r.remoteAlive(remoteNetId) {
		t.Fatal("hello did not adopt a remote route")
	}

	// A second connection from a matching IP sends a data frame instead;
	// first-wins must reject it and close the connection.
	conn2, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial router: %v", err)
	}
	defer conn2.Close()
	frame := amsTestFrame(ams.NetId{192, 168, 1, 20, 1, 1}, 25000, remoteNetId, 1234, "ping")
	if _, err := conn2.Write(frame); err != nil {
		t.Fatalf("write data frame: %v", err)
	}
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn2, make([]byte, 1)); err == nil {
		t.Error("second IP-match connection was accepted, want first-wins rejection")
	}
	if !r.remoteAlive(remoteNetId) {
		t.Error("existing remote route was lost after rejected second adoption")
	}
}
