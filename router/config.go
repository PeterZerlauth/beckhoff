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
		// UdpDiscoveryPort: port of the AMS/UDP discovery responder
		// (official field; 0 or absent disables it). The responder
		// answers ServerInfo requests on UDP with the router's NetId.
		UdpDiscoveryPort int
		// Secure ADS — router-to-router TLS (router_specs.md §3.8). This
		// is a Go extension: the official router ignores unknown fields.
		// TLSEnabled brings up a second TLS listener that other routers
		// connect to; TLSCertFile/TLSKeyFile are the router's self-signed
		// certificate and key; TLSPort defaults to the standard Secure ADS
		// port 8016. Client→router and server→router connections stay
		// plain AMS/TCP regardless.
		TLSEnabled        bool
		TLSCertFile       string
		TLSKeyFile        string
		TLSPort           int
		RemoteConnections []RemoteConnection
	}
}

type RemoteConnection struct {
	Name    string
	Address string
	NetId   string
	Type    string
	// TLSEnabled dials this remote over Secure ADS (TLS on port 8016)
	// instead of plain AMS/TCP. TLSFingerprint pins the peer's router
	// certificate by its lowercase hex SHA-256 fingerprint (the self-signed
	// Secure ADS mode); the handshake rejects a mismatch. Requires the
	// router's own TLSEnabled certificate to be configured.
	TLSEnabled     bool
	TLSFingerprint string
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
