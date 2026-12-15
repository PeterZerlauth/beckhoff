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
		ListenAddress     string
		RemoteConnections []RemoteConnection
	}
}

type RemoteConnection struct {
	Name    string
	Address string
	NetId   string
	Type    string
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
