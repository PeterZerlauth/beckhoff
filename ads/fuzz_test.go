package ads

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// FuzzParseNotificationStream feeds arbitrary bytes as a candidate command
// 0x0008 stream. A malformed stream must return an error without panicking;
// a successful parse must yield complete samples (handle and payload are
// never truncated or extended by the decoder).
func FuzzParseNotificationStream(f *testing.F) {
	one := BuildNotificationStream(123456789,
		NotificationSample{Handle: 7, Data: []byte{1, 2, 3}},
		NotificationSample{Handle: 8, Data: nil})
	f.Add(one)
	f.Add(BuildNotificationStream(0))
	f.Add([]byte{})
	f.Add(make([]byte, 7))
	f.Add(make([]byte, 8))
	// Stream header claiming one stamp with a huge sample count.
	big := binary.LittleEndian.AppendUint32(nil, 12)
	big = binary.LittleEndian.AppendUint32(big, 1)
	big = append(big, 0, 0, 0, 0, 0, 0, 0, 0) // stamp time
	big = binary.LittleEndian.AppendUint32(big, 0xFFFFFFFF)
	f.Add(big)

	f.Fuzz(func(t *testing.T, payload []byte) {
		samples, err := ParseNotificationStream(payload)
		if err != nil {
			if samples != nil {
				t.Fatal("ParseNotificationStream returned samples together with an error")
			}
			return
		}
		// Round trip: rebuilding the parsed samples must decode back to
		// the same handles and payloads.
		rebuilt := BuildNotificationStream(0, samples...)
		again, err := ParseNotificationStream(rebuilt)
		if err != nil {
			t.Fatalf("rebuilt stream does not parse: %v", err)
		}
		if len(again) != len(samples) {
			t.Fatalf("rebuilt stream has %d samples, want %d", len(again), len(samples))
		}
		for i := range samples {
			if again[i].Handle != samples[i].Handle {
				t.Fatalf("sample %d handle = %d, want %d", i, again[i].Handle, samples[i].Handle)
			}
			if !bytes.Equal(again[i].Data, samples[i].Data) {
				t.Fatalf("sample %d data differs after rebuild", i)
			}
		}
	})
}
