package router

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

// chdirTemp moves the working directory to a fresh temp dir for the test's
// duration: the TLS material (router-tls.crt/.key, router-tls.known) is
// config-directory relative, next to settings.json.
func chdirTemp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
	return dir
}

func TestParseFingerprint(t *testing.T) {
	hex32 := strings.Repeat("ab", 32)
	got, err := parseFingerprint("sha256:" + hex32)
	if err != nil || got != "sha256:"+hex32 {
		t.Fatalf("valid fingerprint: got %q, %v", got, err)
	}
	// Uppercase hex digits normalise to lowercase.
	got, err = parseFingerprint("sha256:" + strings.ToUpper(hex32))
	if err != nil {
		t.Fatalf("uppercase hex: %v", err)
	}
	if got != "sha256:"+hex32 {
		t.Errorf("uppercase hex not normalised: %q", got)
	}
	for _, bad := range []string{hex32, "sha256:zz", "md5:" + hex32, "SHA256:" + hex32, "sha256:" + hex32[:62]} {
		if _, err := parseFingerprint(bad); err == nil {
			t.Errorf("parseFingerprint(%q): want error", bad)
		}
	}
}

func TestTlsCertGeneratedAndReloaded(t *testing.T) {
	chdirTemp(t)

	cert1, err := loadOrGenerateTlsCert("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	for _, f := range []string{tlsCertFile, tlsKeyFile} {
		info, err := os.Stat(f)
		if err != nil {
			t.Fatalf("stat %s: %v", f, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s mode = %o, want 600", f, perm)
		}
	}

	// A second load reads the same certificate back (no regeneration).
	cert2, err := loadOrGenerateTlsCert("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if string(cert1.Certificate[0]) != string(cert2.Certificate[0]) {
		t.Error("reloaded certificate differs from the generated one")
	}
}

func TestKnownFingerprintsRoundTrip(t *testing.T) {
	chdirTemp(t)

	netid, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	pin := "sha256:" + strings.Repeat("cd", 32)

	store := map[ams.NetId]string{netid: pin}
	if err := saveKnownFingerprints(store); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := loadKnownFingerprints()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded[netid] != pin {
		t.Errorf("loaded store = %v, want %v", loaded, pin)
	}

	// A corrupt store is an error, not an empty one — it pins trust.
	if err := os.WriteFile(tlsKnownFile, []byte("{"), 0o644); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	if _, err := loadKnownFingerprints(); err == nil {
		t.Error("corrupt store: want error")
	}

	// Bad entries are errors too: an unparseable NetId key or a malformed
	// pin value.
	for _, bad := range []string{
		`{"not-a-netid": "` + pin + `"}`,
		`{"192.168.1.20.1.1": "nope"}`,
	} {
		if err := os.WriteFile(tlsKnownFile, []byte(bad), 0o644); err != nil {
			t.Fatalf("write bad store: %v", err)
		}
		if _, err := loadKnownFingerprints(); err == nil {
			t.Errorf("bad store %s: want error", bad)
		}
	}

	// A directory where the store should be is an error too.
	if err := os.Remove(tlsKnownFile); err != nil {
		t.Fatalf("remove store: %v", err)
	}
	if err := os.Mkdir(tlsKnownFile, 0o755); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}
	if _, err := loadKnownFingerprints(); err == nil {
		t.Error("directory store: want error")
	}
}

func TestLoadOrGenerateTlsCertPartialFiles(t *testing.T) {
	chdirTemp(t)

	if _, err := loadOrGenerateTlsCert("192.168.1.20.1.1"); err != nil {
		t.Fatalf("generate: %v", err)
	}
	// A certificate without its key is a load error, not a regeneration:
	// the partial state must not be silently overwritten.
	if err := os.Remove(tlsKeyFile); err != nil {
		t.Fatalf("remove key: %v", err)
	}
	if _, err := loadOrGenerateTlsCert("192.168.1.20.1.1"); err == nil {
		t.Error("cert without key: want error")
	}
}

func TestTlsConfigValidation(t *testing.T) {
	netid := "192.168.1.20.1.1"
	base := func(tlsCfg *RemoteTlsConfig, officialPeer bool) *Config {
		cfg := &Config{}
		cfg.AmsRouter.Name = "TestRouter"
		cfg.AmsRouter.NetId = netid
		cfg.AmsRouter.TcpPort = 0
		cfg.AmsRouter.RemoteConnections = []RemoteConnection{{
			Name: "peer", Address: "127.0.0.1", NetId: "10.0.0.2.1.1",
			Type: "TCP_IP", OfficialPeer: officialPeer, Tls: tlsCfg,
		}}
		return cfg
	}

	cases := []struct {
		name string
		cfg  *Config
		want string
	}{
		{"official-peer-with-tls", base(&RemoteTlsConfig{TrustOnFirstUse: true}, true), "mutually exclusive"},
		{"empty-tls-block", base(&RemoteTlsConfig{}, false), "requires Fingerprint"},
		{"bad-fingerprint", base(&RemoteTlsConfig{Fingerprint: "nope"}, false), "sha256:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRouter()
			err := r.start(tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("start: got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

// tlsPairStarts brings up two Go routers linked over TLS. Both share the
// config directory (one generated certificate), so the pin for a peer is
// the certificate's fingerprint. The remoteRouterAddress seam points each
// dial at the peer's TLS listener.
func tlsPairStarts(t *testing.T, pinFor func(remoteNetId string) *RemoteTlsConfig) (*Router, *Router, ams.NetId, ams.NetId) {
	t.Helper()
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
	tlsPortA, tlsPortB := freePort(t), freePort(t)

	orig := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string {
		id, err := ams.ParseNetId(rc.NetId)
		if err == nil && id == netIdB {
			return fmt.Sprintf("127.0.0.1:%d", tlsPortB)
		}
		return fmt.Sprintf("127.0.0.1:%d", tlsPortA)
	}
	t.Cleanup(func() { remoteRouterAddress = orig })

	startPair := func(netid ams.NetId, port, tlsPort int, remoteNetId ams.NetId) *Router {
		r := NewRouter()
		cfg := &Config{}
		cfg.AmsRouter.Name = "TestRouter"
		cfg.AmsRouter.NetId = netid.String()
		cfg.AmsRouter.TcpPort = port
		cfg.AmsRouter.TlsPort = tlsPort
		cfg.AmsRouter.RemoteConnections = []RemoteConnection{{
			Name: "peer", Address: "127.0.0.1",
			NetId: remoteNetId.String(), Type: "TCP_IP",
			Tls: pinFor(remoteNetId.String()),
		}}
		if err := r.start(cfg); err != nil {
			t.Fatalf("start: %v", err)
		}
		t.Cleanup(r.Stop)
		return r
	}

	// Start B first: its initial dial fails and drops into backoff; starting
	// A second makes A's dial the uncontested winner (the convergence
	// pattern of TestTwoRouterEndToEnd).
	rB := startPair(netIdB, portB, tlsPortB, netIdA)
	time.Sleep(300 * time.Millisecond)
	rA := startPair(netIdA, portA, tlsPortA, netIdB)
	return rA, rB, netIdA, netIdB
}

func TestTlsLinkWithPinnedFingerprints(t *testing.T) {
	chdirTemp(t)

	// Generate the shared certificate up front so both routers pin its real
	// fingerprint (explicit pins — no TOFU on the wire).
	cert, err := loadOrGenerateTlsCert("pre-generated")
	if err != nil {
		t.Fatalf("pre-generate cert: %v", err)
	}
	pin := fingerprint(cert.Certificate[0])

	rA, rB, netIdA, netIdB := tlsPairStarts(t, func(string) *RemoteTlsConfig {
		return &RemoteTlsConfig{Fingerprint: pin}
	})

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

	// The link-level assertion is the point: TLS handshake + hello adoption
	// over the pinned channel. The data path over an adopted remote link is
	// shared with the plain case, covered by TestTwoRouterEndToEnd.
	t.Log("TLS link established with pinned fingerprints")
}

func TestTlsDialRejectedOnPinMismatch(t *testing.T) {
	chdirTemp(t)

	cert, err := loadOrGenerateTlsCert("pre-generated")
	if err != nil {
		t.Fatalf("pre-generate cert: %v", err)
	}
	realPin := fingerprint(cert.Certificate[0])
	wrongPin := "sha256:" + strings.Repeat("ab", 32)

	// pinFor receives the remote's NetId string: the config it returns
	// belongs to the router dialling that remote. Router A (netid
	// 192.168.1.20.1.1) dials B and pins B with the wrong fingerprint;
	// router B dials A with the correct pin — but A's handshake fails first,
	// so B never sees a hello.
	rA, rB, netIdA, netIdB := tlsPairStarts(t, func(remote string) *RemoteTlsConfig {
		if remote == "192.168.1.20.1.1" {
			return &RemoteTlsConfig{Fingerprint: realPin}
		}
		return &RemoteTlsConfig{Fingerprint: wrongPin}
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !rA.remoteAlive(netIdB) && !rB.remoteAlive(netIdA) {
			return // never adopted — the pin refused the link
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("pin mismatch did not prevent the TLS link")
}

// TestVerifyRemoteTlsInbound exercises the post-hello pin enforcement with
// an in-memory TLS pair: match, mismatch, TOFU bootstrap, stored-pin
// mismatch, missing pin and plaintext downgrade.
func TestVerifyRemoteTlsInbound(t *testing.T) {
	chdirTemp(t)
	logger.GetLogger(t.TempDir(), 7)

	cert, err := loadOrGenerateTlsCert("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("cert: %v", err)
	}
	pin := fingerprint(cert.Certificate[0])
	otherPin := "sha256:" + strings.Repeat("ef", 32)

	netIdA, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	// tlsPair hands back a client-side *tls.Conn whose peer certificate is
	// the shared cert.
	tlsPair := func(t *testing.T) (*tls.Conn, func()) {
		t.Helper()
		raw1, raw2 := net.Pipe()
		srv := tls.Server(raw1, tlsServerConfig(cert))
		cli := tls.Client(raw2, &tls.Config{
			Certificates:       []tls.Certificate{cert},
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // the test asserts pins, not name trust
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = srv.Handshake()
		}()
		if err := cli.Handshake(); err != nil {
			t.Fatalf("client handshake: %v", err)
		}
		return cli, func() { _ = raw1.Close(); _ = raw2.Close(); <-done }
	}

	r := NewRouter()
	rcFor := func(cfg *RemoteTlsConfig) RemoteConnection {
		return RemoteConnection{Name: "peer", NetId: netIdA.String(), Type: "TCP_IP", Tls: cfg}
	}

	t.Run("plain-remote-passes-through", func(t *testing.T) {
		cli, closeFn := tlsPair(t)
		defer closeFn()
		c := NewClient(cli, r)
		if err := c.verifyRemoteTls(RemoteConnection{Type: "TCP_IP"}, netIdA); err != nil {
			t.Errorf("plain remote: %v", err)
		}
	})

	t.Run("pin-match", func(t *testing.T) {
		cli, closeFn := tlsPair(t)
		defer closeFn()
		c := NewClient(cli, r)
		if err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{Fingerprint: pin}), netIdA); err != nil {
			t.Errorf("pin match: %v", err)
		}
	})

	t.Run("pin-mismatch", func(t *testing.T) {
		cli, closeFn := tlsPair(t)
		defer closeFn()
		c := NewClient(cli, r)
		err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{Fingerprint: otherPin}), netIdA)
		if err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Errorf("pin mismatch: got %v", err)
		}
	})

	t.Run("tofu-bootstraps-and-persists", func(t *testing.T) {
		cli, closeFn := tlsPair(t)
		defer closeFn()
		c := NewClient(cli, r)
		rc := rcFor(&RemoteTlsConfig{TrustOnFirstUse: true})
		if err := c.verifyRemoteTls(rc, netIdA); err != nil {
			t.Fatalf("tofu: %v", err)
		}
		stored, ok := r.knownFingerprint(netIdA)
		if !ok || stored != pin {
			t.Errorf("stored pin = %q (ok %v), want %q", stored, ok, pin)
		}
		if _, err := os.Stat(tlsKnownFile); err != nil {
			t.Errorf("known store not written: %v", err)
		}
		// Re-recording the same pin is a no-op.
		r.rememberFingerprint(netIdA, pin)
	})

	t.Run("stored-pin-mismatch-under-tofu", func(t *testing.T) {
		r2 := NewRouter()
		r2.rememberFingerprint(netIdA, otherPin)
		cli, closeFn := tlsPair(t)
		defer closeFn()
		c := NewClient(cli, r2)
		err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{TrustOnFirstUse: true}), netIdA)
		if err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Errorf("stored-pin mismatch: got %v", err)
		}
	})

	t.Run("no-pin-no-tofu-rejected", func(t *testing.T) {
		r2 := NewRouter()
		cli, closeFn := tlsPair(t)
		defer closeFn()
		c := NewClient(cli, r2)
		err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{CAFile: ""}), netIdA)
		if err == nil || !strings.Contains(err.Error(), "no fingerprint pinned") {
			t.Errorf("no pin: got %v", err)
		}
	})

	t.Run("peer-without-certificate", func(t *testing.T) {
		raw1, raw2 := net.Pipe()
		srv := tls.Server(raw1, tlsServerConfig(cert))
		cli := tls.Client(raw2, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // no client certificate presented
		})
		srvDone := make(chan struct{})
		go func() {
			defer close(srvDone)
			_ = srv.Handshake()
		}()
		if err := cli.Handshake(); err != nil {
			t.Fatalf("client handshake: %v", err)
		}
		<-srvDone // RequestClientCert: the handshake completes without a client cert
		defer func() { _ = raw1.Close(); _ = raw2.Close() }()

		// Verify from the server side: the peer presented no certificate.
		r2 := NewRouter()
		c := NewClient(srv, r2)
		err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{TrustOnFirstUse: true}), netIdA)
		if err == nil || !strings.Contains(err.Error(), "no certificate") {
			t.Errorf("peer without certificate: got %v", err)
		}
	})

	t.Run("plaintext-downgrade-rejected", func(t *testing.T) {
		raw1, raw2 := net.Pipe()
		defer raw1.Close()
		defer raw2.Close()
		r2 := NewRouter()
		c := NewClient(raw2, r2)
		err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{TrustOnFirstUse: true}), netIdA)
		if err == nil || !strings.Contains(err.Error(), "plaintext") {
			t.Errorf("plaintext downgrade: got %v", err)
		}
	})
}

// newTestCert generates an ECDSA P-256 certificate for cn. When parent is
// set, the certificate is signed by it (parentKey its private key);
// otherwise it self-signs and parentKey is unused.
func newTestCert(t *testing.T, cn string, isCA bool, parent *tls.Certificate, parentKey *ecdsa.PrivateKey) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key for %s: %v", cn, err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(1, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  isCA,
	}
	signer, signerKey := &tmpl, key
	if parent != nil {
		signer, signerKey = parent.Leaf, parentKey
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatalf("sign %s: %v", cn, err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse %s: %v", cn, err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}
}

// writePemFile writes a certificate as PEM under the given name (in the
// working directory, a temp dir via chdirTemp) and returns the name.
func writePemFile(t *testing.T, name string, cert tls.Certificate) string {
	t.Helper()
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
	if err := os.WriteFile(name, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return name
}

func TestLoadCertPoolErrors(t *testing.T) {
	chdirTemp(t)

	pool, err := loadCertPool("")
	if pool != nil || err != nil {
		t.Errorf("empty file: got (%v, %v), want (nil, nil)", pool, err)
	}
	if _, err := loadCertPool("missing-ca.pem"); err == nil {
		t.Error("unreadable file: want error")
	}
	if err := os.WriteFile("garbage.pem", []byte("not a certificate"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := loadCertPool("garbage.pem"); err == nil {
		t.Error("file without certificates: want error")
	}
}

func TestVerifyPeerChain(t *testing.T) {
	chdirTemp(t)

	ca := newTestCert(t, "Test CA", true, nil, nil)
	leaf := newTestCert(t, "router", false, &ca, ca.PrivateKey.(*ecdsa.PrivateKey))
	otherCa := newTestCert(t, "Other CA", true, nil, nil)
	stranger := newTestCert(t, "stranger", false, &otherCa, otherCa.PrivateKey.(*ecdsa.PrivateKey))

	caFile := writePemFile(t, "ca.pem", ca)

	if err := verifyPeerChain(leaf.Leaf, nil, ""); err != nil {
		t.Errorf("no CA configured: %v", err)
	}
	if err := verifyPeerChain(leaf.Leaf, nil, caFile); err != nil {
		t.Errorf("trusted chain: %v", err)
	}
	err := verifyPeerChain(stranger.Leaf, nil, caFile)
	if err == nil || !strings.Contains(err.Error(), "peer certificate chain") {
		t.Errorf("untrusted chain: got %v", err)
	}
	if err := verifyPeerChain(leaf.Leaf, nil, "missing-ca.pem"); err == nil {
		t.Error("unreadable CA file: want error")
	}
}

func TestVerifyPeerChainIntermediate(t *testing.T) {
	chdirTemp(t)

	root := newTestCert(t, "Root CA", true, nil, nil)
	inter := newTestCert(t, "Intermediate CA", true, &root, root.PrivateKey.(*ecdsa.PrivateKey))
	leaf := newTestCert(t, "router", false, &inter, inter.PrivateKey.(*ecdsa.PrivateKey))

	rootFile := writePemFile(t, "root.pem", root)
	interDER := inter.Certificate[0]

	// The full chain (leaf ← intermediate ← root) verifies.
	if err := verifyPeerChain(leaf.Leaf, [][]byte{interDER}, rootFile); err != nil {
		t.Errorf("full chain: %v", err)
	}
	// A missing intermediate leaves the chain unverifiable.
	if err := verifyPeerChain(leaf.Leaf, nil, rootFile); err == nil {
		t.Error("incomplete chain: want error")
	}
	// A garbage intermediate fails at parse time.
	if err := verifyPeerChain(leaf.Leaf, [][]byte{[]byte("garbage")}, rootFile); err == nil {
		t.Error("garbage intermediate: want error")
	}
}

// TestVerifyRemoteTlsCaModel covers the customer-CA identity model: a CA
// file alone satisfies the identity requirement (no pin, no TOFU), an
// untrusted leaf is refused, and an explicit pin still wins over the CA.
func TestVerifyRemoteTlsCaModel(t *testing.T) {
	chdirTemp(t)
	logger.GetLogger(t.TempDir(), 7)

	ca := newTestCert(t, "Customer CA", true, nil, nil)
	leaf := newTestCert(t, "router", false, &ca, ca.PrivateKey.(*ecdsa.PrivateKey))
	otherCa := newTestCert(t, "Other CA", true, nil, nil)
	stranger := newTestCert(t, "stranger", false, &otherCa, otherCa.PrivateKey.(*ecdsa.PrivateKey))

	caFile := writePemFile(t, "ca.pem", ca)

	netIdA, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	// tlsPairWith hands back a client-side *tls.Conn whose server side
	// presents the given certificate.
	tlsPairWith := func(t *testing.T, srvCert tls.Certificate) (*tls.Conn, func()) {
		t.Helper()
		raw1, raw2 := net.Pipe()
		srv := tls.Server(raw1, tlsServerConfig(srvCert))
		cli := tls.Client(raw2, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // the test asserts pins, not name trust
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = srv.Handshake()
		}()
		if err := cli.Handshake(); err != nil {
			t.Fatalf("client handshake: %v", err)
		}
		return cli, func() { _ = raw1.Close(); _ = raw2.Close(); <-done }
	}

	r := NewRouter()
	rcFor := func(cfg *RemoteTlsConfig) RemoteConnection {
		return RemoteConnection{Name: "peer", NetId: netIdA.String(), Type: "TCP_IP", Tls: cfg}
	}

	t.Run("ca-only-config-accepts-trusted-leaf", func(t *testing.T) {
		cli, closeFn := tlsPairWith(t, leaf)
		defer closeFn()
		c := NewClient(cli, r)
		if err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{CAFile: caFile}), netIdA); err != nil {
			t.Errorf("trusted leaf under CA model: %v", err)
		}
	})

	t.Run("ca-config-rejects-untrusted-leaf", func(t *testing.T) {
		cli, closeFn := tlsPairWith(t, stranger)
		defer closeFn()
		c := NewClient(cli, r)
		err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{CAFile: caFile}), netIdA)
		if err == nil || !strings.Contains(err.Error(), "peer certificate chain") {
			t.Errorf("untrusted leaf under CA model: got %v", err)
		}
	})

	t.Run("pin-beats-ca", func(t *testing.T) {
		cli, closeFn := tlsPairWith(t, leaf)
		defer closeFn()
		c := NewClient(cli, r)
		otherPin := "sha256:" + strings.Repeat("12", 32)
		err := c.verifyRemoteTls(rcFor(&RemoteTlsConfig{Fingerprint: otherPin, CAFile: caFile}), netIdA)
		if err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Errorf("pin over CA: got %v", err)
		}
	})
}

func TestTlsDialConfigFailsFast(t *testing.T) {
	chdirTemp(t)
	logger.GetLogger(t.TempDir(), 7)

	netIdA, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	r := NewRouter()
	r.tlsCert, err = loadOrGenerateTlsCert("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("cert: %v", err)
	}

	rc := RemoteConnection{
		Name: "peer", NetId: netIdA.String(), Type: "TCP_IP",
		Tls: &RemoteTlsConfig{TrustOnFirstUse: true},
	}
	if _, err := r.tlsDialConfig(rc, netIdA); err != nil {
		t.Errorf("valid config: %v", err)
	}

	// An unreadable CA file fails the config build — not the first dial.
	rc.Tls.CAFile = "missing-ca.pem"
	if _, err := r.tlsDialConfig(rc, netIdA); err == nil {
		t.Error("unreadable CA file: want error")
	}
}

// TestTlsHandshakeFailureClosesConnection covers the TLS listener's
// handshake-failure path: a plaintext client on the TLS port is rejected
// and the connection closed.
func TestTlsHandshakeFailureClosesConnection(t *testing.T) {
	chdirTemp(t)
	logger.GetLogger(t.TempDir(), 7)

	cfg := &Config{}
	cfg.AmsRouter.Name = "TestRouter"
	cfg.AmsRouter.NetId = "192.168.1.20.1.1"
	cfg.AmsRouter.TcpPort = freePort(t)
	cfg.AmsRouter.TlsPort = freePort(t)
	cfg.AmsRouter.RemoteConnections = []RemoteConnection{{
		Name: "peer", Address: "127.0.0.1", NetId: "10.0.0.2.1.1",
		Type: "TCP_IP", Tls: &RemoteTlsConfig{TrustOnFirstUse: true},
	}}

	r := NewRouter()
	if err := r.start(cfg); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(r.Stop)

	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.AmsRouter.TlsPort)))
	if err != nil {
		t.Fatalf("dial TLS port: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("not a TLS hello")); err != nil {
		t.Fatalf("write: %v", err)
	}
	// The router drops the connection on the failed handshake; the read
	// then sees EOF instead of blocking.
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("plaintext client on TLS port: connection stayed open")
	}
}
