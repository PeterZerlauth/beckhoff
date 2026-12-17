package router

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/allocator"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

// writeTestCertPair generates a self-signed certificate/key pair, writes them
// as PEM files, and returns the file paths plus the certificate's SHA-256
// fingerprint — the value a peer pins in its RemoteConnection config.
func writeTestCertPair(t *testing.T, name string) (certFile, keyFile, fingerprint string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(1, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}

	dir := t.TempDir()
	certFile = filepath.Join(dir, name+".crt")
	keyFile = filepath.Join(dir, name+".key")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile, certFingerprint(cert)
}

func TestTlsConnectInfoRoundTrip(t *testing.T) {
	netid := ams.NetId{192, 168, 1, 20, 1, 1}
	tests := []struct {
		name                         string
		hostname, username, password string
	}{
		{"no tails", "router-a", "", ""},
		{"hostname at 32-byte boundary", strings.Repeat("h", 31), "", ""},
		{"hostname filling 32 bytes", strings.Repeat("h", 32), "", ""},
		{"long hostname", strings.Repeat("h", 100), "", ""},
		{"username", "router-a", "user", ""},
		{"password", "router-a", "", "secret"},
		{"all tails", strings.Repeat("h", 40), "user", "secret"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := &tlsConnectInfo{
				Flags: tlsFlagSelfSigned | tlsFlagAmsAllowed | tlsFlagResponse,
				NetId: netid,
			}
			data, err := encodeTlsConnectInfo(info, tc.hostname, tc.username, tc.password)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if len(data) < tlsConnectInfoFixed {
				t.Fatalf("encoded %d bytes, want at least %d", len(data), tlsConnectInfoFixed)
			}

			got, gotHost, gotUser, gotPass, err := decodeTlsConnectInfo(data)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got.TotalLength != uint16(len(data)) {
				t.Errorf("TotalLength = %d, want %d", got.TotalLength, len(data))
			}
			if got.Flags != info.Flags {
				t.Errorf("Flags = %#04x, want %#04x", got.Flags, info.Flags)
			}
			if got.Version != tlsConnectInfoVersion {
				t.Errorf("Version = %d, want %d", got.Version, tlsConnectInfoVersion)
			}
			if got.Error != tlsErrNone {
				t.Errorf("Error = %d, want 0", got.Error)
			}
			if got.NetId != netid {
				t.Errorf("NetId = %v, want %v", got.NetId, netid)
			}
			if gotHost != tc.hostname {
				t.Errorf("hostname = %q, want %q", gotHost, tc.hostname)
			}
			if gotUser != tc.username {
				t.Errorf("username = %q, want %q", gotUser, tc.username)
			}
			if gotPass != tc.password {
				t.Errorf("password = %q, want %q", gotPass, tc.password)
			}
		})
	}
}

func TestTlsConnectInfoVerify(t *testing.T) {
	valid := func() *tlsConnectInfo {
		return &tlsConnectInfo{
			Flags:   tlsFlagAmsAllowed | tlsFlagResponse,
			Version: tlsConnectInfoVersion,
		}
	}

	if err := valid().verify(true); err != nil {
		t.Errorf("valid response info: verify = %v, want nil", err)
	}
	if err := valid().verify(false); err != nil {
		t.Errorf("valid request info: verify = %v, want nil", err)
	}

	// A peer error of any kind is fatal.
	info := valid()
	info.Error = tlsErrUnknownCertificate
	if err := info.verify(true); err == nil {
		t.Error("peer error accepted, want rejection")
	}

	// An unsupported version is fatal.
	info = valid()
	info.Version = tlsConnectInfoVersion + 1
	if err := info.verify(true); err == nil {
		t.Error("wrong version accepted, want rejection")
	}

	// AMS traffic must be explicitly allowed.
	info = valid()
	info.Flags = tlsFlagResponse
	if err := info.verify(true); err == nil {
		t.Error("missing AMS-allowed flag accepted, want rejection")
	}

	// The response flag is only required on the reply the dialer reads.
	info = valid()
	info.Flags = tlsFlagAmsAllowed
	if err := info.verify(true); err == nil {
		t.Error("request info accepted as response, want rejection")
	}
	if err := info.verify(false); err != nil {
		t.Errorf("request info without response flag: verify = %v, want nil", err)
	}
}

// FuzzDecodeTlsConnectInfo feeds arbitrary bytes to the TlsConnectInfo
// decoder; it must never panic or read out of bounds, and inputs shorter than
// the fixed part must be rejected.
func FuzzDecodeTlsConnectInfo(f *testing.F) {
	info := &tlsConnectInfo{Flags: tlsFlagAmsAllowed, NetId: ams.NetId{1, 2, 3, 4, 5, 6}}
	data, err := encodeTlsConnectInfo(info, "host", "", "")
	if err != nil {
		f.Fatalf("encode seed: %v", err)
	}
	f.Add(data)
	f.Add(make([]byte, tlsConnectInfoFixed))
	f.Add(make([]byte, tlsConnectInfoFixed-1))
	f.Add([]byte(nil))

	f.Fuzz(func(t *testing.T, data []byte) {
		info, hostname, username, password, err := decodeTlsConnectInfo(data)
		if err != nil {
			if info != nil || hostname != "" || username != "" || password != "" {
				t.Fatalf("error path returned partial results: info=%v host=%q user=%q pass=%q", info, hostname, username, password)
			}
			return
		}
		if len(data) < tlsConnectInfoFixed {
			t.Fatalf("decoded %d bytes, want at least %d", len(data), tlsConnectInfoFixed)
		}
		// Decoded strings are NUL-terminated in the wire format, so a
		// successful decode must not yield interior NULs.
		if strings.ContainsRune(hostname, 0) || strings.ContainsRune(username, 0) || strings.ContainsRune(password, 0) {
			t.Fatalf("decoded strings contain NUL")
		}
	})
}

// TestReadTLSPacketSynthesizesHeader verifies the Secure ADS framing: a frame
// on a TLS link carries the AMS header only (no 6-byte AMS/TCP header), and
// readPacket must hand downstream code the same full-frame layout a plain
// connection produces.
func TestReadTLSPacketSynthesizesHeader(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := NewRouter()
	r.localNetId = ams.NetId{1, 1, 1, 1, 1, 1}

	conn, peer := net.Pipe()
	defer peer.Close()
	c := NewClient(conn, r)
	c.tls = true

	payload := "tls-frame"
	hdr := &ams.Header{
		TargetNetId: ams.NetId{2, 2, 2, 2, 2, 2}, TargetPort: 851,
		SourceNetId: r.localNetId, SourcePort: 1234,
		CommandID:  adsCmdRead,
		StateFlags: ams.AmsStateRequest,
		DataLength: uint32(len(payload)),
		InvokeID:   9,
	}
	wire := append(hdr.Encode(), payload...)

	go func() {
		_, _ = peer.Write(wire)
	}()

	command, frame, err := c.readPacket()
	if err != nil {
		t.Fatalf("readPacket: %v", err)
	}
	defer allocator.Default.Free(frame)

	if command != ams.AmsTcpCmdPacket {
		t.Errorf("command = 0x%04X, want 0x%04X", command, ams.AmsTcpCmdPacket)
	}
	wantLen := ams.TcpHeaderSize + ams.HeaderSize + len(payload)
	if len(frame) != wantLen {
		t.Fatalf("frame length = %d, want %d", len(frame), wantLen)
	}
	// The synthesized AMS/TCP header: command 0 and the total frame length.
	if got := binary.LittleEndian.Uint16(frame[0:2]); got != ams.AmsTcpCmdPacket {
		t.Errorf("synthesized command = 0x%04X, want 0x%04X", got, ams.AmsTcpCmdPacket)
	}
	if got := binary.LittleEndian.Uint32(frame[2:6]); got != uint32(ams.HeaderSize+len(payload)) {
		t.Errorf("synthesized length = %d, want %d", got, ams.HeaderSize+len(payload))
	}
	// The AMS header and payload must follow unchanged.
	decoded, err := ams.Decode(frame[ams.TcpHeaderSize : ams.TcpHeaderSize+ams.HeaderSize])
	if err != nil {
		t.Fatalf("decode AMS header: %v", err)
	}
	if decoded.DataLength != uint32(len(payload)) || decoded.TargetPort != 851 {
		t.Errorf("AMS header = %+v, want DataLength %d TargetPort %d", decoded, len(payload), 851)
	}
	if string(frame[ams.TcpHeaderSize+ams.HeaderSize:]) != payload {
		t.Errorf("payload = %q, want %q", frame[ams.TcpHeaderSize+ams.HeaderSize:], payload)
	}
}

// TestReadTLSPacketRejectsOversizedDataLength verifies that a malicious AMS
// header with a DataLength near 2^32 is rejected: the header-size addition
// must not wrap the sum below the packet limit.
func TestReadTLSPacketRejectsOversizedDataLength(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := NewRouter()
	r.localNetId = ams.NetId{1, 1, 1, 1, 1, 1}

	conn, peer := net.Pipe()
	defer peer.Close()
	c := NewClient(conn, r)
	c.tls = true

	hdr := make([]byte, ams.HeaderSize)
	binary.LittleEndian.PutUint32(hdr[20:24], ^uint32(0)) // DataLength = 2^32-1

	errc := make(chan error, 1)
	go func() {
		_, _, err := c.readPacket()
		errc <- err
	}()
	if _, err := peer.Write(hdr); err != nil {
		t.Fatalf("write header: %v", err)
	}
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("oversized DataLength accepted, want error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("readPacket did not reject the oversized frame")
	}
}

// TestSendTLSStripsTcpHeader verifies the write side of the Secure ADS
// framing: on a TLS link Send strips the 6-byte AMS/TCP header so the AMS
// header is what goes on the wire.
func TestSendTLSStripsTcpHeader(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := NewRouter()
	r.localNetId = ams.NetId{1, 1, 1, 1, 1, 1}

	conn, peer := net.Pipe()
	defer peer.Close()
	c := NewClient(conn, r)
	c.tls = true

	frame := amsTestFrame(ams.NetId{2, 2, 2, 2, 2, 2}, 851, r.localNetId, 1234, "payload")

	errc := make(chan error, 1)
	go func() {
		got := make([]byte, len(frame)-ams.TcpHeaderSize)
		if _, err := io.ReadFull(peer, got); err != nil {
			errc <- err
			return
		}
		if string(got) != string(frame[ams.TcpHeaderSize:]) {
			errc <- fmt.Errorf("wire bytes = %x, want AMS-header-only %x", got, frame[ams.TcpHeaderSize:])
			return
		}
		errc <- nil
	}()

	if err := c.Send(frame); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case err := <-errc:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not receive the stripped frame")
	}
}

// startSecurePair starts two routers whose remote routes are dialed over
// Secure ADS. pinForA is the fingerprint router A pins for B, pinForB the one
// B pins for A. Router B is started first and A comes up afterwards, so the
// pair converges on A's dial without a startup race. It returns the routers
// and their NetIds; use writeTestCertPair's fingerprints for the pins.
func startSecurePair(t *testing.T, certA, keyA, certB, keyB string, pinForA, pinForB string) (*Router, *Router, ams.NetId, ams.NetId) {
	t.Helper()

	netIdA, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid A: %v", err)
	}
	netIdB, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid B: %v", err)
	}

	portA, portB := freePort(t), freePort(t)
	tlsPortA, tlsPortB := freePort(t), freePort(t)

	origTLSAddr := remoteRouterTLSAddress
	remoteRouterTLSAddress = func(rc RemoteConnection) string {
		id, err := ams.ParseNetId(rc.NetId)
		if err == nil && id == netIdB {
			return fmt.Sprintf("127.0.0.1:%d", tlsPortB)
		}
		return fmt.Sprintf("127.0.0.1:%d", tlsPortA)
	}
	t.Cleanup(func() { remoteRouterTLSAddress = origTLSAddr })

	// Shorten the dial backoff so a peer that starts first and finds no
	// listener converges quickly once the other side comes up.
	origBackoff := initialRemoteBackoff
	initialRemoteBackoff = 10 * time.Millisecond
	t.Cleanup(func() { initialRemoteBackoff = origBackoff })

	startPair := func(netid ams.NetId, plainPort, tlsPort int, certFile, keyFile, peerFP string, peerNetId ams.NetId) *Router {
		r := NewRouter()
		cfg := &Config{}
		cfg.AmsRouter.Name = "TestRouter"
		cfg.AmsRouter.NetId = netid.String()
		cfg.AmsRouter.TcpPort = plainPort
		cfg.AmsRouter.ListenAddress = "127.0.0.1"
		cfg.AmsRouter.TLSEnabled = true
		cfg.AmsRouter.TLSCertFile = certFile
		cfg.AmsRouter.TLSKeyFile = keyFile
		cfg.AmsRouter.TLSPort = tlsPort
		cfg.AmsRouter.RemoteConnections = []RemoteConnection{{
			Name:           "peer",
			Address:        "127.0.0.1",
			NetId:          peerNetId.String(),
			Type:           "TCP_IP",
			TLSEnabled:     true,
			TLSFingerprint: peerFP,
		}}
		if err := r.start(cfg); err != nil {
			t.Fatalf("start: %v", err)
		}
		t.Cleanup(r.Stop)
		return r
	}

	rB := startPair(netIdB, portB, tlsPortB, certB, keyB, pinForB, netIdA)
	time.Sleep(200 * time.Millisecond)
	rA := startPair(netIdA, portA, tlsPortA, certA, keyA, pinForA, netIdB)
	return rA, rB, netIdA, netIdB
}

func waitRemoteAlive(t *testing.T, r *Router, netid ams.NetId, what string) {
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

// TestSecureRouterEndToEnd drives two Go routers over a Secure ADS TLS link:
// the router-to-router transport is TLS with fingerprint pinning, while the
// client-to-router and server-to-router connections stay plain AMS/TCP. AMS
// traffic crosses both routers and the TLS link in both directions.
func TestSecureRouterEndToEnd(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	certA, keyA, fpA := writeTestCertPair(t, "router-a")
	certB, keyB, fpB := writeTestCertPair(t, "router-b")

	// Each router pins the peer's real certificate fingerprint.
	rA, rB, netIdA, netIdB := startSecurePair(t, certA, keyA, certB, keyB, fpB, fpA)

	waitRemoteAlive(t, rA, netIdB, "router A")
	waitRemoteAlive(t, rB, netIdA, "router B")

	// Server on router B over a plain client connection.
	serverConn, serverPort := dialAndRegister(t, int(rB.tcpPort))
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

	// Two clients on router A (plain connections) read from the server in
	// parallel through the TLS link.
	connA1, portA1 := dialAndRegister(t, int(rA.tcpPort))
	connA2, portA2 := dialAndRegister(t, int(rA.tcpPort))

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
	readFrom("client 1", connA1, portA1, "tls-req-1")
	readFrom("client 2", connA2, portA2, "tls-req-2")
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
		tc.r.mu.RLock()
		n := len(tc.r.remotes)
		tc.r.mu.RUnlock()
		if n != 1 {
			t.Errorf("router %s: remotes = %d, want 1 (first-wins convergence)", tc.name, n)
		}
	}
}

// TestSecureRemoteWrongFingerprintRejected verifies that a peer whose
// certificate fingerprint does not match the pinned one is rejected at the
// handshake: neither router adopts a route. Both verification sides are
// covered — the dialer rejecting the peer's certificate and the listener
// rejecting the peer's certificate.
func TestSecureRemoteWrongFingerprintRejected(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	certA, keyA, fpA := writeTestCertPair(t, "router-a")
	certB, keyB, fpB := writeTestCertPair(t, "router-b")
	_, _, fpWrong := writeTestCertPair(t, "wrong")

	t.Run("dialer rejects peer certificate", func(t *testing.T) {
		// A pins the wrong fingerprint for B; B would accept A. A's dial
		// must fail at the handshake and no route may be adopted.
		rA, rB, netIdA, netIdB := startSecurePair(t, certA, keyA, certB, keyB, fpWrong, fpA)

		time.Sleep(500 * time.Millisecond)
		if rA.remoteAlive(netIdB) {
			t.Error("router A adopted a route despite the fingerprint mismatch")
		}
		if rB.remoteAlive(netIdA) {
			t.Error("router B adopted a route despite the fingerprint mismatch")
		}
	})

	t.Run("listener rejects peer certificate", func(t *testing.T) {
		// A pins B's real fingerprint, but B pins the wrong one for A: B's
		// listener must reject A's certificate during the handshake.
		rA, rB, netIdA, netIdB := startSecurePair(t, certA, keyA, certB, keyB, fpB, fpWrong)

		time.Sleep(500 * time.Millisecond)
		if rA.remoteAlive(netIdB) {
			t.Error("router A adopted a route despite the fingerprint mismatch")
		}
		if rB.remoteAlive(netIdA) {
			t.Error("router B adopted a route despite the fingerprint mismatch")
		}
	})
}

// TestSecureInboundBindsCertificateToNetId verifies the inbound trust
// binding: a peer must claim the NetId whose fingerprint matches the
// certificate it presented. A peer holding remote X's certificate but
// claiming remote Y's NetId must be rejected — otherwise it could take over
// Y's route. The same peer claiming X's NetId is adopted.
func TestSecureInboundBindsCertificateToNetId(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	certX, keyX, fpX := writeTestCertPair(t, "peer-x")
	_, _, fpY := writeTestCertPair(t, "peer-y")
	certB, keyB, fpB := writeTestCertPair(t, "router-b")

	certXPair, err := tls.LoadX509KeyPair(certX, keyX)
	if err != nil {
		t.Fatalf("load X key pair: %v", err)
	}

	// Keep the routers' own outbound TLS dials hermetic: they must not
	// reach a real listener on the default Secure ADS port.
	orig := remoteRouterTLSAddress
	remoteRouterTLSAddress = func(rc RemoteConnection) string { return "127.0.0.1:1" }
	t.Cleanup(func() { remoteRouterTLSAddress = orig })

	netIdX, err := ams.ParseNetId("10.0.0.1.1.1")
	if err != nil {
		t.Fatalf("parse netid X: %v", err)
	}
	netIdY, err := ams.ParseNetId("10.0.0.2.2.2")
	if err != nil {
		t.Fatalf("parse netid Y: %v", err)
	}

	tlsPort := freePort(t)
	r := NewRouter()
	cfg := &Config{}
	cfg.AmsRouter.Name = "TestRouter"
	cfg.AmsRouter.NetId = "10.0.0.9.1.1"
	cfg.AmsRouter.TcpPort = freePort(t)
	cfg.AmsRouter.ListenAddress = "127.0.0.1"
	cfg.AmsRouter.TLSEnabled = true
	cfg.AmsRouter.TLSCertFile = certB
	cfg.AmsRouter.TLSKeyFile = keyB
	cfg.AmsRouter.TLSPort = tlsPort
	cfg.AmsRouter.RemoteConnections = []RemoteConnection{
		{Name: "x", Address: "127.0.0.1", NetId: netIdX.String(), Type: "TCP_IP",
			TLSEnabled: true, TLSFingerprint: fpX},
		{Name: "y", Address: "127.0.0.1", NetId: netIdY.String(), Type: "TCP_IP",
			TLSEnabled: true, TLSFingerprint: fpY},
	}
	if err := r.start(cfg); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(r.Stop)

	// dialAs presents X's certificate (verified against B's fingerprint)
	// and claims claimNetId in its TlsConnectInfo, exactly as a router
	// dialing in over Secure ADS would.
	dialAs := func(claimNetId ams.NetId) (net.Conn, error) {
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", tlsPort))
		if err != nil {
			return nil, err
		}
		tlsConn := tls.Client(conn, newClientTLSConfig(certXPair, fpB))
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if err := tlsConn.Handshake(); err != nil {
			_ = conn.Close()
			return nil, err
		}
		_ = conn.SetDeadline(time.Time{})
		if _, err := exchangeTlsConnectInfoRequester(tlsConn, claimNetId); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return tlsConn, nil
	}

	// A peer claiming Y's NetId with X's certificate must be rejected:
	// the exchange fails (B closes without responding) and no route for Y
	// is adopted.
	if _, err := dialAs(netIdY); err == nil {
		t.Error("peer claiming Y's NetId with X's certificate completed the exchange, want rejection")
	}
	time.Sleep(200 * time.Millisecond)
	if r.remoteAlive(netIdY) {
		t.Error("peer claiming Y's NetId with X's certificate adopted Y's route")
	}

	// The same peer claiming X's NetId is adopted: the certificate matches
	// X's pin.
	tlsConn, err := dialAs(netIdX)
	if err != nil {
		t.Fatalf("peer claiming X's NetId with X's certificate: %v", err)
	}
	defer func() { _ = tlsConn.Close() }()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !r.remoteAlive(netIdX) {
		time.Sleep(20 * time.Millisecond)
	}
	if !r.remoteAlive(netIdX) {
		t.Error("peer claiming X's NetId with X's certificate was not adopted")
	}
}

// TestDialRemoteTLSRejectsSelfDial verifies the TLS path shares the plain
// path's self-dial guard: a TLS remote configured with this router's own TLS
// listener is refused before the handshake.
func TestDialRemoteTLSRejectsSelfDial(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := NewRouter()
	t.Cleanup(r.Stop)

	certFile, keyFile, _ := writeTestCertPair(t, "self")
	cert, err := loadTLSKeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("load key pair: %v", err)
	}
	r.tlsCert = cert

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	r.tlsListener = ln

	netid := ams.NetId{192, 168, 1, 22, 1, 1}
	orig := remoteRouterTLSAddress
	remoteRouterTLSAddress = func(rc RemoteConnection) string { return ln.Addr().String() }
	t.Cleanup(func() { remoteRouterTLSAddress = orig })

	err = r.dialRemote(RemoteConnection{
		Name: "self", Address: "127.0.0.1",
		NetId: netid.String(), Type: "TCP_IP",
		TLSEnabled:     true,
		TLSFingerprint: strings.Repeat("ab", 32),
	}, netid)
	if !errors.Is(err, errSelfRemote) {
		t.Fatalf("dialRemote err = %v, want errSelfRemote", err)
	}
	if r.remoteAlive(netid) {
		t.Error("self-dial adopted a route; route must stay free for inbound peers")
	}
}
