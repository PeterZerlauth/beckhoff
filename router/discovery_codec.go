package router

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// AMS/UDP discovery codec, moved here from the removed adsutility package so
// the router's ServerInfo responder stays self-contained. It implements the
// official discovery datagram exchanged on UDP 48899 (UDPDISCO_PORT). Only the
// services and tags this router touches are named; Unmarshal parses any tag
// generically, so full-protocol requests still decode.
//
// Message layout (little-endian, mirrors the official native struct):
//
//	u32 magic cookie (0x71146603, or 0xDE40F297)
//	i32 invoke ID
//	u32 service ID (low 31 bits) | response flag (bit 31)
//	AmsAddress: NetId (6 bytes) + port (u16)
//	i32 tag count
//	tags: { u16 tag ID, u16 length, payload } × count
//
// String payloads are UTF-8 with a trailing NUL (tag length included).

// Magic cookie variants accepted at the head of a discovery message.
const (
	discoCookie  uint32 = 0x71146603
	discoCookie2 uint32 = 0xDE40F297
)

// discoHeaderSize is the fixed part of a message: cookie + invoke ID +
// service/response word + address + tag count.
const discoHeaderSize = 24

// discoServiceID identifies the discovery service (official
// EUDP_DISCO_SERVICEID).
type discoServiceID uint32

// The official discovery services.
const (
	svcServerInfo  discoServiceID = 1
	svcAddRoute    discoServiceID = 6
	svcDeleteRoute discoServiceID = 7
	svcReadRoutes  discoServiceID = 8
)

// discoTagID identifies a typed field of a discovery message (official
// UDP_DISCO_TAGID). Only the tags this stack uses are named.
type discoTagID uint16

const (
	tagResult       discoTagID = 1  // i32 error code
	tagComputerName discoTagID = 5  // string, incl. NUL
	tagDescription  discoTagID = 6  // string, incl. NUL
	tagNetID        discoTagID = 7  // 6-byte AMS NetId
	tagIPAddress    discoTagID = 8  // IPv4 address as 4 raw bytes
	tagRouteName    discoTagID = 12 // string, incl. NUL
)

// discoAddress is the AMS endpoint carried in every discovery message header.
type discoAddress struct {
	NetID ams.NetId
	Port  uint16
}

// discoTag is one typed field of a discovery message; Value is the raw payload.
type discoTag struct {
	ID    discoTagID
	Value []byte
}

// discoMessage is a discovery request or response.
type discoMessage struct {
	InvokeID  int32
	ServiceID discoServiceID
	Response  bool
	Address   discoAddress
	Tags      []discoTag
}

// discoMarshal encodes m; the magic cookie is always discoCookie.
func discoMarshal(m *discoMessage) ([]byte, error) {
	if len(m.Tags) > math.MaxUint16 {
		return nil, fmt.Errorf("too many tags: %d", len(m.Tags))
	}
	size := discoHeaderSize
	for _, t := range m.Tags {
		if len(t.Value) > math.MaxUint16 {
			return nil, fmt.Errorf("tag %d payload too long: %d bytes", t.ID, len(t.Value))
		}
		size += 4 + len(t.Value)
	}

	out := make([]byte, 0, size)
	out = binary.LittleEndian.AppendUint32(out, discoCookie)
	out = binary.LittleEndian.AppendUint32(out, uint32(m.InvokeID))
	// service ID in the low 31 bits, response flag in bit 31
	svc := uint32(m.ServiceID)
	if m.Response {
		svc |= 1 << 31
	}
	out = binary.LittleEndian.AppendUint32(out, svc)
	out = append(out, m.Address.NetID[:]...)
	out = binary.LittleEndian.AppendUint16(out, m.Address.Port)
	out = binary.LittleEndian.AppendUint32(out, uint32(int32(len(m.Tags))))
	for _, t := range m.Tags {
		out = binary.LittleEndian.AppendUint16(out, uint16(t.ID))
		out = binary.LittleEndian.AppendUint16(out, uint16(len(t.Value)))
		out = append(out, t.Value...)
	}
	return out, nil
}

// discoUnmarshal decodes a discovery message. Both magic cookie variants are
// accepted; trailing bytes after the last tag are an error.
func discoUnmarshal(data []byte) (*discoMessage, error) {
	if len(data) < discoHeaderSize {
		return nil, fmt.Errorf("discovery message too short: %d bytes", len(data))
	}
	cookie := binary.LittleEndian.Uint32(data)
	if cookie != discoCookie && cookie != discoCookie2 {
		return nil, fmt.Errorf("bad discovery cookie: 0x%08X", cookie)
	}

	m := &discoMessage{}
	m.InvokeID = int32(binary.LittleEndian.Uint32(data[4:]))
	svc := binary.LittleEndian.Uint32(data[8:12])
	m.ServiceID = discoServiceID(svc & 0x7FFFFFFF)
	m.Response = svc&(1<<31) != 0
	copy(m.Address.NetID[:], data[12:18])
	m.Address.Port = binary.LittleEndian.Uint16(data[18:20])
	tagCount := int32(binary.LittleEndian.Uint32(data[20:24]))
	if tagCount < 0 {
		return nil, fmt.Errorf("negative tag count: %d", tagCount)
	}
	// Every tag needs at least its 4-byte header; anything more cannot fit.
	if int64(tagCount) > int64(len(data)-discoHeaderSize)/4 {
		return nil, fmt.Errorf("tag count %d exceeds message size", tagCount)
	}

	pos := discoHeaderSize
	m.Tags = make([]discoTag, 0, tagCount)
	for i := int32(0); i < tagCount; i++ {
		if pos+4 > len(data) {
			return nil, fmt.Errorf("truncated tag header at offset %d", pos)
		}
		id := discoTagID(binary.LittleEndian.Uint16(data[pos:]))
		length := int(binary.LittleEndian.Uint16(data[pos+2:]))
		pos += 4
		if pos+length > len(data) {
			return nil, fmt.Errorf("truncated tag %d payload at offset %d", id, pos)
		}
		m.Tags = append(m.Tags, discoTag{ID: id, Value: data[pos : pos+length]})
		pos += length
	}
	if pos != len(data) {
		return nil, fmt.Errorf("%d trailing bytes after last tag", len(data)-pos)
	}
	return m, nil
}

// discoResultTag builds a result tag carrying the error code (0 = OK).
func discoResultTag(code int32) discoTag {
	return discoTag{ID: tagResult, Value: binary.LittleEndian.AppendUint32(nil, uint32(code))}
}

// discoNetIDTag builds a NetId tag carrying the six NetId bytes.
func discoNetIDTag(n ams.NetId) discoTag {
	return discoTag{ID: tagNetID, Value: append([]byte(nil), n[:]...)}
}

// discoStringTag builds a string tag: UTF-8 payload with a trailing NUL, the
// official FixedLengthZeroTerminated encoding (tag length includes it).
func discoStringTag(id discoTagID, s string) discoTag {
	b := append([]byte(s), 0)
	return discoTag{ID: id, Value: b}
}

// tag returns the tag with the given ID.
func (m *discoMessage) tag(id discoTagID) (discoTag, bool) {
	for _, t := range m.Tags {
		if t.ID == id {
			return t, true
		}
	}
	return discoTag{}, false
}

// allTags returns every tag with the given ID, in order; repeated tags
// carry repeated records (one set per route in a ReadRoutes answer).
func (m *discoMessage) allTags(id discoTagID) []discoTag {
	var out []discoTag
	for _, t := range m.Tags {
		if t.ID == id {
			out = append(out, t)
		}
	}
	return out
}

// netID returns the NetId tag, if present.
func (m *discoMessage) netID() (ams.NetId, bool) {
	t, ok := m.tag(tagNetID)
	if !ok || len(t.Value) != 6 {
		return ams.NetId{}, false
	}
	var n ams.NetId
	copy(n[:], t.Value)
	return n, true
}

// resultCode returns the result tag's error code, if present.
func (m *discoMessage) resultCode() (int32, bool) {
	t, ok := m.tag(tagResult)
	if !ok || len(t.Value) != 4 {
		return 0, false
	}
	return int32(binary.LittleEndian.Uint32(t.Value)), true
}

// stringTag decodes a string tag: UTF-8 with trailing NUL bytes trimmed.
// Missing or malformed tags yield ok = false.
func (m *discoMessage) stringTag(id discoTagID) (string, bool) {
	t, ok := m.tag(id)
	if !ok {
		return "", false
	}
	v := t.Value
	for len(v) > 0 && v[len(v)-1] == 0 {
		v = v[:len(v)-1]
	}
	return string(v), true
}
