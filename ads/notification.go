package ads

import (
	"encoding/binary"
	"fmt"
)

// NotificationSample is one sample of an ADS device notification push.
type NotificationSample struct {
	// Handle is the notification handle assigned at registration.
	Handle uint32

	// Timestamp is the sample time as a Windows FILETIME (100ns ticks
	// since 1601). BuildNotificationStream takes the timestamp per stamp
	// and ignores this field; ParseNotificationStream fills it.
	Timestamp uint64

	Data []byte
}

// BuildNotificationStream packs samples into the official
// AdsNotificationStream wire format (the command 0x0008 push):
//
//	Length      4 bytes   size of everything after this field
//	Stamps      4 bytes   number of stamp entries
//	per stamp:
//	  TimeStamp 8 bytes   Windows FILETIME
//	  Samples   4 bytes   number of samples
//	  per sample:
//	    Handle  4 bytes   notification handle
//	    Size    4 bytes   sample size
//	    Data    n bytes   sample payload
//
// All samples share the single stamp; this stack pushes one sample per
// event. The format also allows batched stamped samples, which
// ParseNotificationStream accepts.
func BuildNotificationStream(timestamp uint64, samples ...NotificationSample) []byte {
	size := 8 + 12 // stream header + one stamp header
	for i := range samples {
		size += 8 + len(samples[i].Data)
	}
	return BuildNotificationStreamInto(make([]byte, 0, size), timestamp, samples...)
}

// NotificationStreamSize returns the stream size for the given sample
// lengths: 20 header bytes, plus 8 header bytes and the payload per sample.
func NotificationStreamSize(sampleLens ...int) int {
	size := 8 + 12 // stream header (Length + Stamps) + one stamp header
	for _, l := range sampleLens {
		size += 8 + l
	}
	return size
}

// BuildNotificationStreamInto writes the stream into dst (which must have
// capacity for NotificationStreamSize) and returns the written subslice —
// the zero-allocation counterpart of BuildNotificationStream.
func BuildNotificationStreamInto(dst []byte, timestamp uint64, samples ...NotificationSample) []byte {
	buf := dst[:0]
	buf = binary.LittleEndian.AppendUint32(buf, 0)                    // Length, patched below
	buf = binary.LittleEndian.AppendUint32(buf, 1)                    // Stamps
	buf = binary.LittleEndian.AppendUint64(buf, timestamp)            // TimeStamp
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(samples))) // Samples
	for i := range samples {
		buf = binary.LittleEndian.AppendUint32(buf, samples[i].Handle)
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(samples[i].Data)))
		buf = append(buf, samples[i].Data...)
	}
	binary.LittleEndian.PutUint32(buf[0:4], uint32(len(buf)-4))
	return buf
}

// ParseNotificationStream decodes an official AdsNotificationStream into one
// entry per sample. Malformed streams are errors. The Length field is
// advisory and not validated; reference clients walk the stream by its
// stamp/sample counts and ignore trailing bytes.
func ParseNotificationStream(payload []byte) ([]NotificationSample, error) {
	// An implausible stamp/sample count means the payload is not a stream.
	const (
		maxStamps  = 1 << 16
		maxSamples = 1 << 16
	)

	if len(payload) < 8 {
		return nil, fmt.Errorf("ads: notification stream too short (%d bytes)", len(payload))
	}
	stamps := int(binary.LittleEndian.Uint32(payload[4:8]))
	if stamps < 1 || stamps > maxStamps {
		return nil, fmt.Errorf("ads: notification stream has an implausible stamp count (%d)", stamps)
	}

	pos := 8
	out := make([]NotificationSample, 0, 4)
	for i := 0; i < stamps; i++ {
		if pos+12 > len(payload) {
			return nil, fmt.Errorf("ads: notification stream truncated in stamp %d of %d", i, stamps)
		}
		timestamp := binary.LittleEndian.Uint64(payload[pos : pos+8])
		samples := int(binary.LittleEndian.Uint32(payload[pos+8 : pos+12]))
		if samples < 0 || samples > maxSamples {
			return nil, fmt.Errorf("ads: notification stamp %d has an implausible sample count (%d)", i, samples)
		}
		pos += 12

		for j := 0; j < samples; j++ {
			if pos+8 > len(payload) {
				return nil, fmt.Errorf("ads: notification stream truncated in stamp %d sample %d", i, j)
			}
			n := int(binary.LittleEndian.Uint32(payload[pos+4 : pos+8]))
			if n < 0 || pos+8+n > len(payload) {
				return nil, fmt.Errorf("ads: notification stamp %d sample %d size %d exceeds the stream", i, j, n)
			}
			data := make([]byte, n)
			copy(data, payload[pos+8:pos+8+n])
			out = append(out, NotificationSample{
				Handle:    binary.LittleEndian.Uint32(payload[pos : pos+4]),
				Timestamp: timestamp,
				Data:      data,
			})
			pos += 8 + n
		}
	}
	return out, nil
}
