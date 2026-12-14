package ams

import "encoding/binary"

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

// Router notes: payloads of AmsTcpCmdRouterNote (0x1001) frames. The
// official router's note format is not publicly documented; this stack
// defines one note — a peer-closed announcement the Go router sends to the
// endpoints a disconnecting client talked to — so servers can clean up
// per-client state (orphaned device notifications, lifecycle hooks).
// Real TwinCAT routers never send these notes, and Go servers treat them
// as optional: everything works without them.
const (
	RouterNotePeerClosed uint16 = 1 // a peer AMS endpoint disconnected
)

// RouterNotePeerClosedSize is the payload size of a peer-closed note:
// note type (2) + AMS NetId (6) + AMS port (2).
const RouterNotePeerClosedSize = 10

// BuildRouterNotePeerClosed builds the payload of a peer-closed note for
// the endpoint identified by netId and port.
func BuildRouterNotePeerClosed(netId NetId, port uint16) []byte {
	payload := make([]byte, RouterNotePeerClosedSize)
	binary.LittleEndian.PutUint16(payload[0:2], RouterNotePeerClosed)
	copy(payload[2:8], netId[:])
	binary.LittleEndian.PutUint16(payload[8:10], port)
	return payload
}

// ParseRouterNotePeerClosed decodes a peer-closed note payload and reports
// the endpoint it announces; ok is false when the payload is too short or
// carries a different note type.
func ParseRouterNotePeerClosed(payload []byte) (netId NetId, port uint16, ok bool) {
	if len(payload) < RouterNotePeerClosedSize {
		return NetId{}, 0, false
	}
	if binary.LittleEndian.Uint16(payload[0:2]) != RouterNotePeerClosed {
		return NetId{}, 0, false
	}
	copy(netId[:], payload[2:8])
	return netId, binary.LittleEndian.Uint16(payload[8:10]), true
}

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
