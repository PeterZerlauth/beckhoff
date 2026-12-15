package router

import (
	"encoding/json"
	"os"
)

// Config is the router configuration. The layout matches the appsettings.json
// schema of the official Beckhoff.TwinCAT.Ads.TcpRouter, so the same file
// works with both routers.
type Config struct {
	AmsRouter struct {
		Name  string
		NetId string
		// TcpPort: 0 or absent selects the standard router port (48898).
		TcpPort int
		// ListenAddress: empty binds loopback only; set 0.0.0.0 to accept
		// other hosts (e.g. in a container). The official router ignores
		// this unknown field.
		ListenAddress string
		// TlsPort: port of the TLS router-to-router listener (0 selects
		// ams.RouterTlsPort, 8016 — the Secure ADS port). The listener
		// only comes up when a remote is configured with Tls. The official
		// router ignores this unknown field.
		TlsPort int
		// UdpDiscoveryPort: port of the AMS/UDP discovery responder
		// (official field; 0 or absent disables it). The responder
		// answers ServerInfo requests on UDP with the router's NetId.
		UdpDiscoveryPort  int
		RemoteConnections []RemoteConnection
	}
}

type RemoteConnection struct {
	Name    string
	Address string
	NetId   string
	Type    string
	// OfficialPeer marks a remote that runs the official Beckhoff stack.
	// Official routers adopt inbound links by source IP at accept time and
	// close connections carrying frames they do not know — the Go router
	// hello (0x1005) included — so dials to official peers stay hello-less.
	// The default (false) keeps the hello for Go↔Go links.
	OfficialPeer bool
	// Tls secures this remote link with fingerprint-pinned TLS 1.2+ on the
	// router TLS port (8016). Go↔Go only: the official TcpRouter package
	// carries no TLS endpoint, so official peers must not set it (rejected
	// together with OfficialPeer at start).
	Tls *RemoteTlsConfig
}

// RemoteTlsConfig is the Tls block of a remote connection: fingerprint
// pinning in the official Secure ADS self-signed model (router/README.md,
// "Secure remote connections").
type RemoteTlsConfig struct {
	// Fingerprint pins the peer certificate as "sha256:<hex>" (SHA-256
	// over the DER bytes). A mismatch refuses the connection — no silent
	// fallback to plaintext or to the new certificate.
	Fingerprint string
	// TrustOnFirstUse bootstraps the pin SSH-style: the first connection
	// records the peer fingerprint in router-tls.known; later connections
	// are checked against the stored pin.
	TrustOnFirstUse bool
	// CAFile additionally verifies the peer chain against a PEM CA file
	// (the customer-CA model); pinning still applies on top.
	CAFile string
}

func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	err = json.Unmarshal(data, &cfg)
	return &cfg, err
}
