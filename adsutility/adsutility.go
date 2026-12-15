// Package adsutility implements the AMS/UDP broadcast discovery protocol: the
// message codec exchanged on UDP port 48899 (the official UDPDISCO_PORT),
// used by TwinCAT tooling to find routers and targets on a subnet.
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
package adsutility

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// Port is the standard AMS/UDP discovery port (0xBF03 = 48899).
const Port = 48899

// Magic cookie variants accepted at the head of a discovery message.
const (
	MagicCookie  uint32 = 0x71146603
	MagicCookie2 uint32 = 0xDE40F297
)

// headerSize is the fixed part of a message: cookie + invoke ID +
// service/response word + address + tag count.
const headerSize = 24

// ServiceID identifies the discovery service (official EUDP_DISCO_SERVICEID).
type ServiceID uint32

// The official discovery services.
const (
	ServiceServerInfo  ServiceID = 1
	ServiceAddRoute    ServiceID = 6
	ServiceDeleteRoute ServiceID = 7
	ServiceReadRoutes  ServiceID = 8
)

// TagID identifies a typed field of a discovery message (official
// UDP_DISCO_TAGID).
type TagID uint16

// The official discovery tags.
const (
	TagResult        TagID = 1  // i32 error code
	TagPassword      TagID = 2  // string, incl. NUL
	TagTcVersion     TagID = 3  // 4 bytes: u8 version, u8 revision, u16 build
	TagTargetOs      TagID = 4  // OS version info blob
	TagComputerName  TagID = 5  // string, incl. NUL
	TagDescription   TagID = 6  // string, incl. NUL
	TagNetID         TagID = 7  // 6-byte AMS NetId
	TagIPAddress     TagID = 8  // IPv4 address as 4 raw bytes
	TagTemporary     TagID = 9  // u32 flag
	TagRouteIndex    TagID = 10 // route index
	TagRouteInfo     TagID = 11 // route blob
	TagRouteName     TagID = 12 // string, incl. NUL
	TagUserName      TagID = 13 // string, incl. NUL
	TagPasswordAes   TagID = 14 // string, incl. NUL, size multiple of 16
	TagUsernameAes   TagID = 15 // string, incl. NUL, size multiple of 16
	TagMaxFragment   TagID = 16 // u32
	TagSecurityFlags TagID = 17 // u32
	TagFingerprint   TagID = 18 // string
	TagSearchServer  TagID = 19 // search request
	TagFQDNName      TagID = 20 // string, incl. NUL
)

// Address is the AMS endpoint carried in every discovery message header.
type Address struct {
	NetID ams.NetId
	Port  uint16
}

// Tag is one typed field of a discovery message; Value is the raw payload.
type Tag struct {
	ID    TagID
	Value []byte
}

// Message is a discovery request or response.
type Message struct {
	InvokeID  int32
	ServiceID ServiceID
	Response  bool
	Address   Address
	Tags      []Tag
}

// Marshal encodes m; the magic cookie is always MagicCookie.
func Marshal(m *Message) ([]byte, error) {
	if len(m.Tags) > math.MaxUint16 {
		return nil, fmt.Errorf("too many tags: %d", len(m.Tags))
	}
	size := headerSize
	for _, t := range m.Tags {
		if len(t.Value) > math.MaxUint16 {
			return nil, fmt.Errorf("tag %d payload too long: %d bytes", t.ID, len(t.Value))
		}
		size += 4 + len(t.Value)
	}

	out := make([]byte, 0, size)
	out = binary.LittleEndian.AppendUint32(out, MagicCookie)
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

// Unmarshal decodes a discovery message. Both magic cookie variants are
// accepted; trailing bytes after the last tag are an error.
func Unmarshal(data []byte) (*Message, error) {
	if len(data) < headerSize {
		return nil, fmt.Errorf("discovery message too short: %d bytes", len(data))
	}
	cookie := binary.LittleEndian.Uint32(data)
	if cookie != MagicCookie && cookie != MagicCookie2 {
		return nil, fmt.Errorf("bad discovery cookie: 0x%08X", cookie)
	}

	m := &Message{}
	m.InvokeID = int32(binary.LittleEndian.Uint32(data[4:]))
	svc := binary.LittleEndian.Uint32(data[8:12])
	m.ServiceID = ServiceID(svc & 0x7FFFFFFF)
	m.Response = svc&(1<<31) != 0
	copy(m.Address.NetID[:], data[12:18])
	m.Address.Port = binary.LittleEndian.Uint16(data[18:20])
	tagCount := int32(binary.LittleEndian.Uint32(data[20:24]))
	if tagCount < 0 {
		return nil, fmt.Errorf("negative tag count: %d", tagCount)
	}
	// Every tag needs at least its 4-byte header; anything more cannot fit.
	if int64(tagCount) > int64(len(data)-headerSize)/4 {
		return nil, fmt.Errorf("tag count %d exceeds message size", tagCount)
	}

	pos := headerSize
	m.Tags = make([]Tag, 0, tagCount)
	for i := int32(0); i < tagCount; i++ {
		if pos+4 > len(data) {
			return nil, fmt.Errorf("truncated tag header at offset %d", pos)
		}
		id := TagID(binary.LittleEndian.Uint16(data[pos:]))
		length := int(binary.LittleEndian.Uint16(data[pos+2:]))
		pos += 4
		if pos+length > len(data) {
			return nil, fmt.Errorf("truncated tag %d payload at offset %d", id, pos)
		}
		m.Tags = append(m.Tags, Tag{ID: id, Value: data[pos : pos+length]})
		pos += length
	}
	if pos != len(data) {
		return nil, fmt.Errorf("%d trailing bytes after last tag", len(data)-pos)
	}
	return m, nil
}

// ResultTag builds a result tag carrying the error code (0 = OK).
func ResultTag(code int32) Tag {
	return Tag{ID: TagResult, Value: binary.LittleEndian.AppendUint32(nil, uint32(code))}
}

// NetIDTag builds a NetId tag carrying the six NetId bytes.
func NetIDTag(n ams.NetId) Tag {
	return Tag{ID: TagNetID, Value: append([]byte(nil), n[:]...)}
}

// StringTag builds a string tag: UTF-8 payload with a trailing NUL, the
// official FixedLengthZeroTerminated encoding (tag length includes it).
func StringTag(id TagID, s string) Tag {
	b := append([]byte(s), 0)
	return Tag{ID: id, Value: b}
}

// Tag returns the tag with the given ID.
func (m *Message) Tag(id TagID) (Tag, bool) {
	for _, t := range m.Tags {
		if t.ID == id {
			return t, true
		}
	}
	return Tag{}, false
}

// NetID returns the NetId tag, if present.
func (m *Message) NetID() (ams.NetId, bool) {
	t, ok := m.Tag(TagNetID)
	if !ok || len(t.Value) != 6 {
		return ams.NetId{}, false
	}
	var n ams.NetId
	copy(n[:], t.Value)
	return n, true
}

// ResultCode returns the result tag's error code, if present.
func (m *Message) ResultCode() (int32, bool) {
	t, ok := m.Tag(TagResult)
	if !ok || len(t.Value) != 4 {
		return 0, false
	}
	return int32(binary.LittleEndian.Uint32(t.Value)), true
}

// StringTag decodes a string tag: UTF-8 with trailing NUL bytes trimmed.
// Missing or malformed tags yield ok = false.
func (m *Message) StringTag(id TagID) (string, bool) {
	t, ok := m.Tag(id)
	if !ok {
		return "", false
	}
	v := t.Value
	for len(v) > 0 && v[len(v)-1] == 0 {
		v = v[:len(v)-1]
	}
	return string(v), true
}
