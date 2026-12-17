package router

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// Secure ADS: router-to-router TLS (specifications/router_specs.md §3.8,
// specifications/undocumented_specs.md §8.2). Only the router-to-router link
// is secured — client→router and server→router connections stay plain
// AMS/TCP on the normal router port. The link uses a self-signed certificate
// on each side, with the peer pinned by the SHA-256 fingerprint of its
// certificate (the official self-signed mode); Go verifies it through
// InsecureSkipVerify plus a VerifyConnection that rejects a mismatch.
//
// After the TLS handshake both sides exchange a 64-byte TlsConnectInfo before
// any AMS frame. Frames inside TLS carry no 6-byte AMS/TCP header: they start
// with the 32-byte AMS header, whose DataLength delimits the data.

// Secure ADS constants: the TlsConnectInfo version and flag/error words
// (router_specs.md §3.8).
const (
	tlsConnectInfoVersion = 1

	tlsFlagResponse      uint16 = 0x01 // this info is a response
	tlsFlagAmsAllowed    uint16 = 0x02 // AMS traffic may follow
	tlsFlagServerInfo    uint16 = 0x04
	tlsFlagOwnFile       uint16 = 0x08
	tlsFlagSelfSigned    uint16 = 0x10 // self-signed certificate in use
	tlsFlagIPAddress     uint16 = 0x20
	tlsFlagIgnoreCN      uint16 = 0x40
	tlsFlagAddRemote     uint16 = 0x80
	tlsFlagForcePassword uint16 = 0x100

	// tlsConnectInfoFixed is the fixed prefix length; the hostname (first
	// part), username and password tails follow it.
	tlsConnectInfoFixed = 64
)

// TlsConnectInfo errors (router_specs.md §3.8).
const (
	tlsErrNone               = 0
	tlsErrVersion            = 1
	tlsErrHostnameMismatch   = 2
	tlsErrUnknownCertificate = 3
	tlsErrBadCredentials     = 4
)

// tlsHandshakeTimeout bounds the TLS handshake and the TlsConnectInfo
// exchange so a peer that stalls mid-handshake cannot hold a goroutine. A
// variable so tests can shorten it.
var tlsHandshakeTimeout = 10 * time.Second

// tlsConnectInfo is the decoded 64-byte fixed part of a TlsConnectInfo; the
// hostname remainder, username and password tails are returned separately by
// the decoder.
type tlsConnectInfo struct {
	TotalLength uint16
	Flags       uint16
	Version     uint8
	Error       uint8
	NetId       ams.NetId
	UsernameLen uint8  // incl. NUL; 0 when no username
	PasswordLen uint8  // incl. NUL; 0 when no password
	HostnameLen uint16 // incl. NUL; set only when the hostname exceeds 32 bytes
}

// verify applies the §3.8 acceptance rule to a peer's TlsConnectInfo: error 0
// and the AMS-allowed flag are required; expectResponse adds the response
// flag, which only the dialer's reply carries.
func (i *tlsConnectInfo) verify(expectResponse bool) error {
	if i.Error != tlsErrNone {
		return fmt.Errorf("ads tls: peer TlsConnectInfo error %d", i.Error)
	}
	if i.Version != tlsConnectInfoVersion {
		return fmt.Errorf("ads tls: peer TlsConnectInfo version %d, want %d", i.Version, tlsConnectInfoVersion)
	}
	if i.Flags&tlsFlagAmsAllowed == 0 {
		return errors.New("ads tls: peer TlsConnectInfo lacks the AMS-allowed flag")
	}
	if expectResponse && i.Flags&tlsFlagResponse == 0 {
		return errors.New("ads tls: peer TlsConnectInfo lacks the response flag")
	}
	return nil
}

// encodeTlsConnectInfo serialises the fixed part plus the tails (hostname
// remainder when it exceeds 32 bytes, then username, then password), each
// NUL-terminated. An empty hostname, username or password contributes only
// its length field.
func encodeTlsConnectInfo(info *tlsConnectInfo, hostname, username, password string) ([]byte, error) {
	hostLen := len(hostname) + 1 // incl. NUL
	if hostLen > 65535 {
		// The length field is uint16; refuse rather than wrap.
		return nil, fmt.Errorf("ads tls: hostname too long: %d bytes", hostLen)
	}
	host := zeroPadded(hostname, 32) // first 32 bytes live in the fixed part
	var hostTail, userBytes, passBytes []byte
	if hostLen > 32 {
		// The hostname is split: the fixed part holds the first 32 bytes and
		// the length field records the total, so the remainder is a tail.
		hostTail = append(hostTail, zeroPadded(hostname, hostLen)[32:]...)
	} else {
		hostLen = 0 // "only if it exceeds 32 bytes"
	}
	if username != "" {
		userBytes = append(userBytes, username...)
		userBytes = append(userBytes, 0)
	}
	if password != "" {
		passBytes = append(passBytes, password...)
		passBytes = append(passBytes, 0)
	}

	tail := append(hostTail, userBytes...)
	tail = append(tail, passBytes...)

	out := make([]byte, tlsConnectInfoFixed+len(tail))
	binary.LittleEndian.PutUint16(out[0:2], uint16(tlsConnectInfoFixed+len(tail)))
	binary.LittleEndian.PutUint16(out[2:4], info.Flags)
	out[4] = tlsConnectInfoVersion
	out[5] = info.Error
	copy(out[6:12], info.NetId[:])
	out[12] = uint8(len(userBytes))
	out[13] = uint8(len(passBytes))
	binary.LittleEndian.PutUint16(out[14:16], uint16(hostLen))
	copy(out[32:64], host)
	copy(out[tlsConnectInfoFixed:], tail)
	return out, nil
}

// decodeTlsConnectInfo parses the fixed part and returns it together with the
// hostname, username and password tails.
func decodeTlsConnectInfo(buf []byte) (*tlsConnectInfo, string, string, string, error) {
	if len(buf) < tlsConnectInfoFixed {
		return nil, "", "", "", fmt.Errorf("ads tls: TlsConnectInfo too short: %d bytes", len(buf))
	}
	info := &tlsConnectInfo{
		TotalLength: binary.LittleEndian.Uint16(buf[0:2]),
		Flags:       binary.LittleEndian.Uint16(buf[2:4]),
		Version:     buf[4],
		Error:       buf[5],
		UsernameLen: buf[12],
		PasswordLen: buf[13],
		HostnameLen: binary.LittleEndian.Uint16(buf[14:16]),
	}
	info.NetId.FromBytes(buf[6:12])

	// The hostname: the first 32 bytes live in the fixed part; a length over
	// 32 means the remainder follows the fixed part.
	var hostname string
	if info.HostnameLen > 32 {
		remainder := int(info.HostnameLen) - 32
		if len(buf) < tlsConnectInfoFixed+remainder {
			return nil, "", "", "", errors.New("ads tls: TlsConnectInfo hostname tail truncated")
		}
		hostname = trimNul(append(buf[32:64], buf[tlsConnectInfoFixed:tlsConnectInfoFixed+remainder]...))
	} else {
		hostname = trimNul(buf[32:64])
	}

	// Tails: hostname remainder (already consumed above), username, password.
	offset := tlsConnectInfoFixed
	if info.HostnameLen > 32 {
		offset += int(info.HostnameLen) - 32
	}
	var username, password string
	if int(info.UsernameLen) > 0 {
		if len(buf) < offset+int(info.UsernameLen) {
			return nil, "", "", "", errors.New("ads tls: TlsConnectInfo username tail truncated")
		}
		username = trimNul(buf[offset : offset+int(info.UsernameLen)])
		offset += int(info.UsernameLen)
	}
	if int(info.PasswordLen) > 0 {
		if len(buf) < offset+int(info.PasswordLen) {
			return nil, "", "", "", errors.New("ads tls: TlsConnectInfo password tail truncated")
		}
		password = trimNul(buf[offset : offset+int(info.PasswordLen)])
	}
	return info, hostname, username, password, nil
}

// zeroPadded returns s padded with NUL bytes to n bytes (truncated if longer).
func zeroPadded(s string, n int) []byte {
	out := make([]byte, n)
	copy(out, s)
	return out
}

// trimNul cuts a NUL-terminated string at its first NUL byte.
func trimNul(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// certFingerprint returns the lowercase hex SHA-256 fingerprint of a
// certificate's DER encoding — the value pinned in a remote's configuration.
func certFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// leafFingerprint fingerprints the leaf (first) certificate of a peer chain.
func leafFingerprint(chain []*x509.Certificate) (string, error) {
	if len(chain) == 0 {
		return "", errors.New("ads tls: peer presented no certificate")
	}
	return certFingerprint(chain[0]), nil
}

// verifyPinnedFingerprint rejects a peer chain whose leaf fingerprint is not
// the expected one — the self-signed-mode check that replaces the default
// chain verification disabled by InsecureSkipVerify.
func verifyPinnedFingerprint(chain []*x509.Certificate, want string) error {
	got, err := leafFingerprint(chain)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("ads tls: peer certificate fingerprint %s does not match the pinned %s", got, want)
	}
	return nil
}

// newServerTLSConfig builds the listener-side TLS configuration: it presents
// the router's own certificate and requires — but does not chain-verify — the
// client certificate, leaving the fingerprint check to verifyRemote.
func newServerTLSConfig(cert tls.Certificate, verify func(tls.ConnectionState) error) *tls.Config {
	return &tls.Config{
		Certificates:     []tls.Certificate{cert},
		ClientAuth:       tls.RequireAnyClientCert,
		MinVersion:       tls.VersionTLS12,
		MaxVersion:       tls.VersionTLS13,
		VerifyConnection: verify,
	}
}

// newClientTLSConfig builds the dialer-side TLS configuration: it presents the
// router's own certificate and pins the peer by fingerprint. InsecureSkipVerify
// disables the default chain/hostname check; VerifyConnection enforces the pin
// and must reject a mismatch (the §3.8 self-signed mode).
func newClientTLSConfig(cert tls.Certificate, pinnedFingerprint string) *tls.Config {
	return &tls.Config{
		Certificates:       []tls.Certificate{cert},
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
		MaxVersion:         tls.VersionTLS13,
		VerifyConnection: func(cs tls.ConnectionState) error {
			return verifyPinnedFingerprint(cs.PeerCertificates, pinnedFingerprint)
		},
	}
}

// loadTLSKeyPair reads the router's certificate and private key from PEM
// files.
func loadTLSKeyPair(certFile, keyFile string) (tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("ads tls: load key pair: %w", err)
	}
	return cert, nil
}

// exchangeTlsConnectInfoRequester performs the requester half of the
// TlsConnectInfo exchange (§3.8): it sends this router's info, then reads the
// peer's response, which must carry the response and AMS-allowed flags and
// error 0. It returns the peer's NetId.
func exchangeTlsConnectInfoRequester(conn net.Conn, localNetId ams.NetId) (ams.NetId, error) {
	if err := writeLocalTlsConnectInfo(conn, localNetId, false); err != nil {
		return ams.NetId{}, err
	}
	peerInfo, _, _, _, err := readTlsConnectInfo(conn)
	if err != nil {
		return ams.NetId{}, err
	}
	if err := peerInfo.verify(true); err != nil {
		return ams.NetId{}, err
	}
	return peerInfo.NetId, nil
}

// exchangeTlsConnectInfoResponder performs the responder half: it reads the
// peer's request, verifies it, runs validate — which may inspect the decoded
// info and reject the link — and only then sends the response, so a rejected
// peer never receives an acknowledgement. It returns the peer's NetId.
func exchangeTlsConnectInfoResponder(conn net.Conn, localNetId ams.NetId, validate func(*tlsConnectInfo) error) (ams.NetId, error) {
	peerInfo, _, _, _, err := readTlsConnectInfo(conn)
	if err != nil {
		return ams.NetId{}, err
	}
	if err := peerInfo.verify(false); err != nil {
		return ams.NetId{}, err
	}
	if validate != nil {
		if err := validate(peerInfo); err != nil {
			return ams.NetId{}, err
		}
	}
	if err := writeLocalTlsConnectInfo(conn, localNetId, true); err != nil {
		return ams.NetId{}, err
	}
	return peerInfo.NetId, nil
}

// writeLocalTlsConnectInfo sends this router's TlsConnectInfo; response marks
// the reply half of the exchange.
func writeLocalTlsConnectInfo(conn net.Conn, localNetId ams.NetId, response bool) error {
	hostname, _ := os.Hostname()

	// Local flags mark a self-signed link that allows AMS traffic; the
	// responder also sets the response flag.
	flags := tlsFlagSelfSigned | tlsFlagAmsAllowed
	if response {
		flags |= tlsFlagResponse
	}
	info := &tlsConnectInfo{Flags: flags, NetId: localNetId}
	data, err := encodeTlsConnectInfo(info, hostname, "", "")
	if err != nil {
		return err
	}
	if _, err := conn.Write(data); err != nil {
		return fmt.Errorf("ads tls: send TlsConnectInfo: %w", err)
	}
	return nil
}

// readTlsConnectInfo reads one fixed-size TlsConnectInfo block. The exchange
// uses the fixed 64-byte form (no username/password and a short hostname), so
// the read is a single fixed-size frame; the tails are parsed for completeness.
func readTlsConnectInfo(conn net.Conn) (*tlsConnectInfo, string, string, string, error) {
	fixed := make([]byte, tlsConnectInfoFixed)
	if _, err := readFull(conn, fixed); err != nil {
		return nil, "", "", "", fmt.Errorf("ads tls: read TlsConnectInfo: %w", err)
	}
	info, hostname, username, password, err := decodeTlsConnectInfo(fixed)
	if err != nil {
		return nil, "", "", "", err
	}
	// Read the tails when the fixed part declares them (long hostname,
	// username or password).
	tailLen := tailLength(info)
	if tailLen > 0 {
		tail := make([]byte, tailLen)
		if _, err := readFull(conn, tail); err != nil {
			return nil, "", "", "", fmt.Errorf("ads tls: read TlsConnectInfo tail: %w", err)
		}
		// Re-decode with the tails appended so the strings are complete.
		full := append(fixed, tail...)
		return decodeTlsConnectInfo(full)
	}
	return info, hostname, username, password, nil
}

// tailLength returns how many tail bytes follow the fixed part, derived from
// the declared hostname/username/password lengths.
func tailLength(info *tlsConnectInfo) int {
	n := 0
	if info.HostnameLen > 32 {
		n += int(info.HostnameLen) - 32
	}
	n += int(info.UsernameLen) + int(info.PasswordLen)
	return n
}

// readFull reads exactly len(buf) bytes from conn.
func readFull(conn net.Conn, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := conn.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
