package ams

const (
	TcpHeaderSize = 6
	HeaderSize    = 32

	// MaxPacketSize is the maximum accepted AMS packet payload length (10 MiB).
	MaxPacketSize = 10 * 1024 * 1024

	// RouterTcpPort is the standard AMS/TCP router port (0xBF02 = 48898).
	// The official Beckhoff TcpRouter listens on it unless the configuration
	// overrides it with a non-default "TcpPort".
	RouterTcpPort = 0xBF02
)

// AMS/TCP command words: the first 2 bytes of the 6-byte AMS/TCP header.
// Command 0 carries a normal AMS packet; the others are router control
// messages and have a small body instead of an AMS header.
const (
	AmsTcpCmdPacket      uint16 = 0x0000 // Carries an AMS packet
	AmsTcpCmdPortClose   uint16 = 0x0001 // Deregisters a registered AMS port
	AmsTcpCmdPortConnect uint16 = 0x1000 // Registers an AMS port with the router
	AmsTcpCmdRouterNote  uint16 = 0x1001 // Router state notification
	AmsTcpCmdGetLocalId  uint16 = 0x1002 // Requests the router's local AMS NetId
)

// AMS header state flags. Bit 2 (0x0004) marks an ADS command; bit 0
// (0x0001) distinguishes a response (1) from a request (0).
const (
	AmsStateRequest  uint16 = 0x0004 // ADS command request
	AmsStateResponse uint16 = 0x0005 // ADS command response
)

// AMS port values and ranges, from the Beckhoff AmsPort enumeration.
const (
	// AmsPortUnfixed (UNFIXEDPORT) is sent by ADS clients that want the
	// router to assign them a dynamic port during PortConnect.
	AmsPortUnfixed uint16 = 0

	// Dynamic port range reserved for ADS clients. The router assigns free
	// ports from this range when a client registers with AmsPortUnfixed;
	// 65535 is reserved (USEDEFAULT) and therefore excluded.
	AmsPortClientFirst uint16 = 32768 // 0x8000
	AmsPortClientLast  uint16 = 65534 // 0xFFFE
)

type NetId [6]byte

type Address struct {
	NetId NetId
	Port  uint16
}
