package ads

import (
	"encoding/binary"
	"fmt"
)

// NotificationSample is one sample of an ADS Device Notification stream
// (AdsNotificationSample in the TwinCAT ADS documentation): the payload a
// server pushes for a registered notification handle.
type NotificationSample struct {
	// Handle is the notification handle assigned by the server at
	// registration (command 0x0006).
	Handle uint32

	// Timestamp is the sample time as a Windows FILETIME: the number of
	// 100-nanosecond intervals since 1601-01-01 UTC. BuildNotificationStream
	// takes the timestamp per stamp and ignores this field;
	// ParseNotificationStream fills it from the stream.
	Timestamp uint64

	// Data is the sample payload.
	Data []byte
}

// BuildNotificationStream packs samples into the official
// AdsNotificationStream wire format of the ADS Device Notification push
// (command 0x0008), as documented by Beckhoff (AdsNotificationStream /
// AdsStampHeader / AdsNotificationSample) and used by the TwinCAT runtime
// and the official C# client:
//
//	Length      4 bytes   size of everything after this field, in bytes
//	Stamps      4 bytes   number of AdsStampHeader entries
//	per stamp:
//	  TimeStamp 8 bytes   Windows FILETIME
//	  Samples   4 bytes   number of AdsNotificationSample entries
//	  per sample:
//	    Handle  4 bytes   notification handle
//	    Size    4 bytes   sample size in bytes
//	    Data    n bytes   sample payload
//
// All samples share the single stamp: this server pushes one sample per
// event, so the common stream is one stamp with one sample. The format
// itself supports batching several stamped samples per frame — that is how
// the TwinCAT runtime flushes its notification buffer — and
// ParseNotificationStream accepts such streams as well.
func BuildNotificationStream(timestamp uint64, samples ...NotificationSample) []byte {
	size := 8 + 12 // stream header + one stamp header
	for i := range samples {
		size += 8 + len(samples[i].Data)
	}
	return BuildNotificationStreamInto(make([]byte, 0, size), timestamp, samples...)
}

// NotificationStreamSize returns the size of the stream BuildNotificationStream
// produces for samples with the given payload lengths: 20 header bytes plus,
// per sample, 8 header bytes and the payload. Servers build notifications
// straight into a pooled frame buffer with BuildNotificationStreamInto, so
// they need the exact size up front.
func NotificationStreamSize(sampleLens ...int) int {
	size := 8 + 12 // stream header (Length + Stamps) + one stamp header
	for _, l := range sampleLens {
		size += 8 + l
	}
	return size
}

// BuildNotificationStreamInto writes the stream into dst — which must have
// capacity for NotificationStreamSize of the given samples — and returns the
// written subslice. It is the zero-allocation counterpart of
// BuildNotificationStream: servers build the stream straight into their
// pooled frame buffer, no intermediate allocation.
func BuildNotificationStreamInto(dst []byte, timestamp uint64, samples ...NotificationSample) []byte {
	buf := dst[:0]
	buf = binary.LittleEndian.AppendUint32(buf, 0)                    // Length (patched below)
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
// entry per sample, each carrying its stamp's FILETIME timestamp. Malformed
// streams — a missing or implausible stamp count, truncated headers, sample
// data past the end of the payload — are reported as errors; callers can use
// that to fall back to another notification format. The Length field is
// advisory (reference clients walk the stream by its stamp/sample counts and
// ignore trailing bytes), so it is not validated.
func ParseNotificationStream(payload []byte) ([]NotificationSample, error) {
	// Sanity bounds: a valid stream carries far fewer stamps/samples than
	// these, so an implausible count means the payload is not a stream at
	// all (e.g. a classic-format packet misread as one).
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
