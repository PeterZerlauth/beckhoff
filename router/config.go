package router

import (
	"encoding/json"
	"os"
)

// Configuration. The layout matches the appsettings.json schema of the
// official Beckhoff.TwinCAT.Ads.TcpRouter package, so the same file works
// with both routers. Unknown official sections (e.g. "Logging") are ignored.
type Config struct {
	AmsRouter struct {
		Name  string
		NetId string
		// TcpPort is the port the router listens on for AMS/TCP traffic.
		// Optional; 0 or absent selects the standard port (ams.RouterTcpPort,
		// 48898), matching the official router default.
		TcpPort           int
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
