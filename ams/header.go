package ams

import (
	"encoding/binary"
	"fmt"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// Header is the 32-byte AMS packet header.
type Header struct {
	TargetNetId NetId
	TargetPort  uint16

	SourceNetId NetId
	SourcePort  uint16

	CommandID  uint16
	StateFlags uint16

	DataLength uint32
	ErrorCode  uint32
	InvokeID   uint32
}

// Encode writes the header into a fresh 32-byte buffer. Prefer EncodeTo to
// avoid the allocation.
func (h *Header) Encode() []byte {
	buf := make([]byte, HeaderSize)
	h.EncodeTo(buf)
	return buf
}

// EncodeTo writes the header into dst, which must be at least HeaderSize
// bytes.
func (h *Header) EncodeTo(dst []byte) {
	copy(dst[0:6], h.TargetNetId[:])
	binary.LittleEndian.PutUint16(dst[6:8], h.TargetPort)

	copy(dst[8:14], h.SourceNetId[:])
	binary.LittleEndian.PutUint16(dst[14:16], h.SourcePort)

	binary.LittleEndian.PutUint16(dst[16:18], h.CommandID)
	binary.LittleEndian.PutUint16(dst[18:20], h.StateFlags)
	binary.LittleEndian.PutUint32(dst[20:24], h.DataLength)
	binary.LittleEndian.PutUint32(dst[24:28], h.ErrorCode)
	binary.LittleEndian.PutUint32(dst[28:32], h.InvokeID)
}

// Decode parses a 32-byte AMS header, allocating a Header. Prefer DecodeInto
// to avoid the allocation.
func Decode(data []byte) (*Header, error) {
	h := &Header{}
	if err := DecodeInto(data, h); err != nil {
		return nil, err
	}
	return h, nil
}

// DecodeInto parses a 32-byte AMS header from data into h.
func DecodeInto(data []byte, h *Header) error {
	if len(data) < HeaderSize {
		return fmt.Errorf("invalid AMS header size: %d", len(data))
	}

	copy(h.TargetNetId[:], data[0:6])
	h.TargetPort = binary.LittleEndian.Uint16(data[6:8])

	copy(h.SourceNetId[:], data[8:14])
	h.SourcePort = binary.LittleEndian.Uint16(data[14:16])

	h.CommandID = binary.LittleEndian.Uint16(data[16:18])
	h.StateFlags = binary.LittleEndian.Uint16(data[18:20])
	h.DataLength = binary.LittleEndian.Uint32(data[20:24])
	h.ErrorCode = binary.LittleEndian.Uint32(data[24:28])
	h.InvokeID = binary.LittleEndian.Uint32(data[28:32])

	return nil
}

// StateInfo is the ADS state and the device state of an ADS server.
type StateInfo struct {
	AdsState    ads.ADSState
	DeviceState uint16
}

// Version is the version of an ADS server.
type Version struct {
	Major byte
	Minor byte
	Build uint16
}

// DeviceInfo is the identification and version number of an ADS server.
type DeviceInfo struct {
	Name    string
	Version Version
}
