package ams

import "encoding/binary"

const (
	TcpHeaderSize = 6
	HeaderSize    = 32

	// MaxPacketSize is the maximum accepted AMS packet payload length (10 MiB).
	MaxPacketSize = 10 * 1024 * 1024

	// RouterTcpPort is the standard AMS/TCP router port (0xBF02 = 48898).
	// The official TcpRouter listens on it unless configured otherwise.
	RouterTcpPort = 0xBF02

	// RouterTlsPort is the router-to-router TLS port of the official
	// Secure ADS model: secure remote links dial and listen here instead
	// of RouterTcpPort.
	RouterTlsPort = 8016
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

	// AmsTcpCmdPeerClosedNote carries the Go-stack peer-closed note; it
	// avoids 0x1001, whose fixed-size body desynchronises official stacks
	// (specs/README.md §3).
	AmsTcpCmdPeerClosedNote uint16 = 0x1004
)

// Router notes: the peer-closed announcement, carried on
// AmsTcpCmdPeerClosedNote frames (see specs/README.md §3). Official routers
// never send it; Go treats it as optional.
const (
	RouterNotePeerClosed uint16 = 1 // a peer AMS endpoint disconnected
)

// RouterNotePeerClosedSize is the payload size of a peer-closed note:
// note type (2) + AMS NetId (6) + AMS port (2).
const RouterNotePeerClosedSize = 10

// BuildRouterNotePeerClosed builds a peer-closed note payload for netId:port.
func BuildRouterNotePeerClosed(netId NetId, port uint16) []byte {
	payload := make([]byte, RouterNotePeerClosedSize)
	binary.LittleEndian.PutUint16(payload[0:2], RouterNotePeerClosed)
	copy(payload[2:8], netId[:])
	binary.LittleEndian.PutUint16(payload[8:10], port)
	return payload
}

// ParseRouterNotePeerClosed decodes a peer-closed note payload. ok is false
// when the payload is too short or carries a different note type.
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

// Router hello: the Go-stack identity announcement for router-to-router
// links. A router that dials a peer sends the hello carrying its own AMS
// NetId; the peer adopts the connection as a remote route. Official routers
// identify remote connections by source address instead and never send a
// hello; like the other notes it sits in the reserved router space
// (0x1000-0x100F) that official stacks consume and ignore (specs/README.md
// §3).
const (
	AmsTcpCmdRouterHello uint16 = 0x1005

	// RouterHelloSize is the payload size of a hello: AMS NetId (6).
	RouterHelloSize = 6
)

// BuildRouterHello builds a router-hello payload announcing netId.
func BuildRouterHello(netId NetId) []byte {
	payload := make([]byte, RouterHelloSize)
	copy(payload, netId[:])
	return payload
}

// ParseRouterHello decodes a router-hello payload. ok is false when the
// payload is too short.
func ParseRouterHello(payload []byte) (netId NetId, ok bool) {
	if len(payload) < RouterHelloSize {
		return NetId{}, false
	}
	copy(netId[:], payload[:RouterHelloSize])
	return netId, true
}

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
