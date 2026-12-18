package ams

import "time"

const (
	TcpHeaderSize = 6
	HeaderSize    = 32

	// MaxPacketSize is the maximum accepted AMS packet payload length (10 MiB).
	MaxPacketSize = 10 * 1024 * 1024

	// RouterTcpPort is the standard AMS/TCP router port (0xBF02 = 48898).
	// The official TcpRouter listens on it unless configured otherwise.
	RouterTcpPort = 0xBF02

	// SecureRouterTcpPort is the standard Secure ADS router-to-router TLS
	// port (Beckhoff specifies TLS 1.2 between routers on TCP 8016,
	// TwinCAT 3.1 Build 4024.0+). See specifications/router_specs.md §3.8.
	SecureRouterTcpPort = 8016
	// defaultRouterAddress is the standard AMS/TCP router endpoint.
	DefaultRouterAddress = "127.0.0.1:48898"

	DefaultTimeout = 5 * time.Second
)

// AMS/TCP command words: the first 2 bytes of the 6-byte AMS/TCP header.
// Command 0 carries a normal AMS packet; the others are router control
// messages with a small body instead of an AMS header.
const (
	AmsTcpCmdPacket      uint16 = 0x0000 // Carries a normal AMS packet
	AmsTcpCmdPortClose   uint16 = 0x0001 // Deregisters a registered AMS port
	AmsTcpCmdPortConnect uint16 = 0x1000 // Registers an AMS port with the router
	AmsTcpCmdRouterNote  uint16 = 0x1001 // Router state notification
	AmsTcpCmdGetLocalId  uint16 = 0x1002 // Requests the router's local AMS NetId
)

// AMS header state flags: bit 2 marks an ADS command; bit 0 tells a
// response from a request.
const (
	AmsStateRequest  uint16 = 0x0004 // ADS command request
	AmsStateResponse uint16 = 0x0005 // ADS command response
)

// AMS port values and ranges, from the Beckhoff AmsPort enumeration.
const (
	// AmsPortUnfixed (UNFIXEDPORT): the client asks the router to assign a
	// dynamic port during PortConnect.
	AmsPortUnfixed uint16 = 0

	// Dynamic port range for ADS clients; 65535 is reserved (USEDEFAULT).
	AmsPortClientFirst uint16 = 32768 // 0x8000
	AmsPortClientLast  uint16 = 65534 // 0xFFFE
)

type NetId [6]byte

type Address struct {
	NetId NetId
	Port  uint16
}
