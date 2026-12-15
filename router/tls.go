package router

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// TLS material file names, relative to the config directory (the working
// directory, next to settings.json).
const (
	tlsCertFile  = "router-tls.crt"
	tlsKeyFile   = "router-tls.key"
	tlsKnownFile = "router-tls.known"
)

// loadOrGenerateTlsCert returns the router's TLS certificate: loaded from
// router-tls.crt/router-tls.key when both exist, otherwise generated as a
// self-signed ECDSA P-256 certificate and written to those files (mode 0600
// — the private key stays on the host). cn identifies the certificate (the
// router's NetId); trust is established by fingerprint pinning, not by the
// name.
func loadOrGenerateTlsCert(cn string) (tls.Certificate, error) {
	if _, err := os.Stat(tlsCertFile); err == nil {
		cert, err := tls.LoadX509KeyPair(tlsCertFile, tlsKeyFile)
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("load %s/%s: %w", tlsCertFile, tlsKeyFile, err)
		}
		return cert, nil
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(tlsCertFile, certPEM, 0o600); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(tlsKeyFile, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(certPEM, keyPEM)
}

// fingerprint renders a DER certificate as the pinning format used in
// settings.json and router-tls.known: "sha256:<lowercase hex>".
func fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// parseFingerprint validates a configured fingerprint and normalises it to
// lowercase.
func parseFingerprint(s string) (string, error) {
	rest, ok := strings.CutPrefix(s, "sha256:")
	if !ok {
		return "", fmt.Errorf("fingerprint %q: missing \"sha256:\" prefix", s)
	}
	b, err := hex.DecodeString(rest)
	if err != nil || len(b) != sha256.Size {
		return "", fmt.Errorf("fingerprint %q: want %d hex bytes after the prefix", s, sha256.Size)
	}
	return "sha256:" + hex.EncodeToString(b), nil
}

// loadKnownFingerprints reads the TrustOnFirstUse store (router-tls.known):
// a JSON map of remote NetId to pinned fingerprint. A missing file yields an
// empty store; a corrupt file is an error — the store pins trust, so
// silently discarding it would downgrade verification.
func loadKnownFingerprints() (map[ams.NetId]string, error) {
	data, err := os.ReadFile(tlsKnownFile)
	if os.IsNotExist(err) {
		return map[ams.NetId]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var raw map[string]string
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", tlsKnownFile, err)
	}
	out := make(map[ams.NetId]string, len(raw))
	for k, v := range raw {
		netid, err := ams.ParseNetId(k)
		if err != nil {
			return nil, fmt.Errorf("parse %s: bad NetId %q: %w", tlsKnownFile, k, err)
		}
		pin, err := parseFingerprint(v)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", tlsKnownFile, err)
		}
		out[netid] = pin
	}
	return out, nil
}

// saveKnownFingerprints writes the store back. Fingerprints are not secret,
// so the file is world-readable; the private key file stays 0600.
func saveKnownFingerprints(store map[ams.NetId]string) error {
	raw := make(map[string]string, len(store))
	for k, v := range store {
		raw[k.String()] = v
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(tlsKnownFile, data, 0o644)
}

// loadCertPool loads a PEM CA file, or nil when no file is configured.
func loadCertPool(file string) (*x509.CertPool, error) {
	if file == "" {
		return nil, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("no certificates found in %s", file)
	}
	return pool, nil
}

// verifyPeerChain checks the peer certificate chain against the configured
// CA file, when one is set. Pinning already covers identity; the CA check is
// the customer-CA model of the official Secure ADS design.
func verifyPeerChain(leaf *x509.Certificate, rawIntermediates [][]byte, caFile string) error {
	if caFile == "" {
		return nil
	}
	roots, err := loadCertPool(caFile)
	if err != nil {
		return err
	}
	opts := x509.VerifyOptions{Roots: roots}
	if len(rawIntermediates) > 0 {
		inter := x509.NewCertPool()
		for _, raw := range rawIntermediates {
			c, err := x509.ParseCertificate(raw)
			if err != nil {
				return err
			}
			inter.AddCert(c)
		}
		opts.Intermediates = inter
	}
	if _, err := leaf.Verify(opts); err != nil {
		return fmt.Errorf("peer certificate chain: %w", err)
	}
	return nil
}

// tlsServerConfig is the listener-side TLS configuration: TLS 1.2+ with the
// router certificate, requesting (not requiring) client certificates — the
// pin enforcement happens once the router hello reveals the peer's NetId.
func tlsServerConfig(cert tls.Certificate) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
		ClientAuth:   tls.RequestClientCert,
	}
}

// tlsDialConfig builds the outbound TLS configuration for a secure remote:
// TLS 1.2+, the router certificate for mutual auth, and fingerprint-pinned
// peer verification — InsecureSkipVerify with a VerifyPeerCertificate that
// applies the pin rules (router/README.md, "Secure remote connections").
func (r *Router) tlsDialConfig(rc RemoteConnection, netid ams.NetId) (*tls.Config, error) {
	if _, err := loadCertPool(rc.Tls.CAFile); err != nil {
		return nil, err // fail fast on an unreadable CA file
	}
	return &tls.Config{
		Certificates:       []tls.Certificate{r.tlsCert},
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // pinning replaces CA/name trust
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return fmt.Errorf("peer presented no certificate")
			}
			leaf, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return err
			}
			if err := r.checkPeerPin(rc, netid, fingerprint(rawCerts[0])); err != nil {
				return err
			}
			return verifyPeerChain(leaf, rawCerts[1:], rc.Tls.CAFile)
		},
	}, nil
}

// checkPeerPin applies the pin rules for a peer claiming netid: an explicit
// fingerprint wins, else the TrustOnFirstUse store entry, else TOFU bootstrap
// records the observed fingerprint; a configured CA file is an identity
// check in its own right (the customer-CA model). A mismatch refuses the
// connection — no silent fallback to plaintext or to the new certificate.
func (r *Router) checkPeerPin(rc RemoteConnection, netid ams.NetId, fp string) error {
	if pin := r.resolvePin(rc, netid); pin != "" {
		if fp != pin {
			return fmt.Errorf("peer certificate fingerprint %s does not match the pin %s for %v", fp, pin, netid)
		}
		return nil
	}
	if rc.Tls.TrustOnFirstUse {
		r.rememberFingerprint(netid, fp)
		return nil
	}
	if rc.Tls.CAFile != "" {
		return nil // verifyPeerChain enforces the CA model
	}
	return fmt.Errorf("no fingerprint pinned for %v and TrustOnFirstUse is off", netid)
}

// resolvePin returns the fingerprint pin to enforce for netid: the explicit
// configuration pin, else the TrustOnFirstUse store entry, else "".
func (r *Router) resolvePin(rc RemoteConnection, netid ams.NetId) string {
	if rc.Tls.Fingerprint != "" {
		return rc.Tls.Fingerprint
	}
	pin, _ := r.knownFingerprint(netid)
	return pin
}

// verifyRemoteTls enforces the fingerprint pin of an inbound secure link
// once the hello reveals the peer's NetId — the TLS handshake alone cannot
// key the pin, because the identity arrives in the hello. Plain remotes pass
// through; a remote configured for TLS that arrives plaintext is refused (no
// silent downgrade).
func (c *Client) verifyRemoteTls(rc RemoteConnection, netId ams.NetId) error {
	if rc.Tls == nil {
		return nil
	}
	tc, ok := c.conn.(*tls.Conn)
	if !ok {
		return fmt.Errorf("remote %v is configured for TLS, but the inbound link is plaintext", netId)
	}
	peer := tc.ConnectionState().PeerCertificates
	if len(peer) == 0 {
		return fmt.Errorf("remote %v presented no certificate", netId)
	}
	if err := c.router.checkPeerPin(rc, netId, fingerprint(peer[0].Raw)); err != nil {
		return err
	}
	var rawInter [][]byte
	for _, cert := range peer[1:] {
		rawInter = append(rawInter, cert.Raw)
	}
	return verifyPeerChain(peer[0], rawInter, rc.Tls.CAFile)
}

// knownFingerprint returns the TrustOnFirstUse pin stored for netid.
func (r *Router) knownFingerprint(netid ams.NetId) (string, bool) {
	r.tlsMu.Lock()
	defer r.tlsMu.Unlock()
	pin, ok := r.knownFp[netid]
	return pin, ok
}

// rememberFingerprint records a TrustOnFirstUse bootstrap and persists the
// store (router-tls.known). Fingerprints are not secret; the file is
// world-readable and the private key stays 0600.
func (r *Router) rememberFingerprint(netid ams.NetId, pin string) {
	r.tlsMu.Lock()
	defer r.tlsMu.Unlock()
	if r.knownFp == nil {
		r.knownFp = make(map[ams.NetId]string)
	}
	if r.knownFp[netid] == pin {
		return
	}
	r.knownFp[netid] = pin
	if err := saveKnownFingerprints(r.knownFp); err != nil {
		r.log.Error("save TLS known fingerprints", "error", err)
	}
}
