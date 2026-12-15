// Package sum implements the ADS sum-command wire format: a batch of symbol
// or memory accesses bundled into a single Read/Write request to the
// reserved index groups ADSIGRP_SUMUP_READ (0xF080) and ADSIGRP_SUMUP_WRITE
// (0xF081).
//
// A sum request carries the entry count in indexOffset and, as write data,
// a list of 12-byte entry headers — [indexGroup u32][indexOffset u32]
// [length i32] — followed, for writes, by the concatenated entry data blocks
// in entry order. An index group of ADSIGRP_SYM_VALBYHND addresses a symbol
// by handle (indexOffset = handle); any other index group addresses raw
// memory at indexGroup/indexOffset.
//
// A sum read answers with the per-entry result codes (4 bytes each, in entry
// order) followed by every entry's data block — failed entries keep their
// slot — so the response always carries one data block per entry. A sum
// write answers with the result codes only. The client and server packages
// share this codec.
package sum

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// HeaderSize is the size of one entry header: indexGroup(4) + indexOffset(4)
// + length(4).
const HeaderSize = 12

// ErrShortPayload reports a request or response that does not carry the
// promised entries.
var ErrShortPayload = errors.New("sum: short payload")

// ReadEntry is one sub-operation of a batch read request.
type ReadEntry struct {
	IndexGroup  uint32
	IndexOffset uint32
	Length      int // bytes to read
}

// WriteEntry is one sub-operation of a batch write request. The data blocks
// travel concatenated after all headers, in entry order; ParseWriteHeaders
// slices them back out per entry.
type WriteEntry struct {
	IndexGroup  uint32
	IndexOffset uint32
	Data        []byte
}

// MarshalReadHeaders lays out the entry headers of a batch read request.
func MarshalReadHeaders(entries []ReadEntry) []byte {
	out := make([]byte, len(entries)*HeaderSize)
	for i, e := range entries {
		p := out[i*HeaderSize:]
		binary.LittleEndian.PutUint32(p[0:4], e.IndexGroup)
		binary.LittleEndian.PutUint32(p[4:8], e.IndexOffset)
		binary.LittleEndian.PutUint32(p[8:12], uint32(e.Length))
	}
	return out
}

// BuildWritePayload lays out the complete write data of a batch write
// request: the entry headers followed by the concatenated entry data blocks.
func BuildWritePayload(entries []WriteEntry) []byte {
	size := len(entries) * HeaderSize
	for _, e := range entries {
		size += len(e.Data)
	}
	out := make([]byte, 0, size)
	for _, e := range entries {
		var hdr [HeaderSize]byte
		binary.LittleEndian.PutUint32(hdr[0:4], e.IndexGroup)
		binary.LittleEndian.PutUint32(hdr[4:8], e.IndexOffset)
		binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(e.Data)))
		out = append(out, hdr[:]...)
	}
	for _, e := range entries {
		out = append(out, e.Data...)
	}
	return out
}

// ParseReadHeaders parses count entry headers from the start of payload. It
// reports false when fewer headers fit or a length field is negative.
func ParseReadHeaders(payload []byte, count int) ([]ReadEntry, bool) {
	if count < 0 || len(payload) < count*HeaderSize {
		return nil, false
	}
	entries := make([]ReadEntry, count)
	for i := range entries {
		p := payload[i*HeaderSize:]
		e := ReadEntry{
			IndexGroup:  binary.LittleEndian.Uint32(p[0:4]),
			IndexOffset: binary.LittleEndian.Uint32(p[4:8]),
			Length:      int(int32(binary.LittleEndian.Uint32(p[8:12]))),
		}
		if e.Length < 0 {
			return nil, false
		}
		entries[i] = e
	}
	return entries, true
}

// ParseWriteHeaders parses count entry headers from the start of payload and
// slices the concatenated data blocks that follow them, in entry order. It
// reports false when the headers or the data do not fit the payload.
func ParseWriteHeaders(payload []byte, count int) ([]WriteEntry, bool) {
	if count < 0 || len(payload) < count*HeaderSize {
		return nil, false
	}
	entries := make([]WriteEntry, count)
	for i := range entries {
		p := payload[i*HeaderSize:]
		entries[i] = WriteEntry{
			IndexGroup:  binary.LittleEndian.Uint32(p[0:4]),
			IndexOffset: binary.LittleEndian.Uint32(p[4:8]),
		}
	}
	// Walk the data region: each header's length field sizes one block.
	data := payload[count*HeaderSize:]
	for i := range entries {
		n := int(int32(binary.LittleEndian.Uint32(payload[i*HeaderSize+8 : i*HeaderSize+12])))
		if n < 0 || n > len(data) {
			return nil, false
		}
		entries[i].Data = data[:n]
		data = data[n:]
	}
	return entries, true
}

// ParseReadResponse splits the payload of a sum read response: count result
// codes followed by one data block per entry, sized by sizes, in entry order.
// It fails when the payload does not carry all result codes and data blocks.
func ParseReadResponse(payload []byte, count int, sizes []int) (codes []ads.ErrorCode, data [][]byte, err error) {
	if count < 0 || len(sizes) != count || len(payload) < count*4 {
		return nil, nil, ErrShortPayload
	}
	codes = make([]ads.ErrorCode, count)
	for i := range codes {
		codes[i] = ads.ErrorCode(binary.LittleEndian.Uint32(payload[i*4:]))
	}
	body := payload[count*4:]
	data = make([][]byte, count)
	for i, n := range sizes {
		if n < 0 || n > len(body) {
			return nil, nil, fmt.Errorf("sum: data block %d does not fit the response: %w", i, ErrShortPayload)
		}
		data[i] = body[:n]
		body = body[n:]
	}
	return codes, data, nil
}

// ParseWriteResults parses the payload of a sum write response: count result
// codes and nothing else.
func ParseWriteResults(payload []byte, count int) ([]ads.ErrorCode, error) {
	if count < 0 || len(payload) < count*4 {
		return nil, ErrShortPayload
	}
	codes := make([]ads.ErrorCode, count)
	for i := range codes {
		codes[i] = ads.ErrorCode(binary.LittleEndian.Uint32(payload[i*4:]))
	}
	return codes, nil
}
