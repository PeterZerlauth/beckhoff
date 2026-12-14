package ads

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestBuildParseNotificationStreamRoundTrip(t *testing.T) {
	const ft = uint64(1765680000+11644473600) * 10_000_000

	samples := []NotificationSample{
		{Handle: 7, Data: []byte{0x2A, 0x00}},
		{Handle: 8, Data: []byte{1, 2, 3, 4, 5}},
		{Handle: 9, Data: nil}, // empty sample (e.g. the invalid-handle notice)
	}

	got, err := ParseNotificationStream(BuildNotificationStream(ft, samples...))
	if err != nil {
		t.Fatalf("ParseNotificationStream: %v", err)
	}
	if len(got) != len(samples) {
		t.Fatalf("parsed %d samples, want %d", len(got), len(samples))
	}
	for i := range samples {
		if got[i].Handle != samples[i].Handle {
			t.Errorf("sample %d handle = %d, want %d", i, got[i].Handle, samples[i].Handle)
		}
		if got[i].Timestamp != ft {
			t.Errorf("sample %d timestamp = %d, want %d", i, got[i].Timestamp, ft)
		}
		if len(got[i].Data) != len(samples[i].Data) {
			t.Errorf("sample %d data = % X, want % X", i, got[i].Data, samples[i].Data)
		}
	}
}

func TestBuildNotificationStreamLayout(t *testing.T) {
	// The exact wire layout of one sample: verify the official
	// AdsNotificationStream field order and the Length semantics.
	ft := uint64(0x01CE_9C4D_0000_0000)
	buf := BuildNotificationStream(ft, NotificationSample{Handle: 5, Data: []byte{0xAA, 0xBB}})

	want := []byte{
		0x1A, 0x00, 0x00, 0x00, // Length: everything after this field (26)
		0x01, 0x00, 0x00, 0x00, // Stamps: 1
		0x00, 0x00, 0x00, 0x00, 0x4D, 0x9C, 0xCE, 0x01, // TimeStamp (FILETIME)
		0x01, 0x00, 0x00, 0x00, // Samples: 1
		0x05, 0x00, 0x00, 0x00, // Handle
		0x02, 0x00, 0x00, 0x00, // Sample size
		0xAA, 0xBB, // Data
	}
	if len(buf) != len(want) {
		t.Fatalf("stream = % X (%d bytes), want % X (%d bytes)", buf, len(buf), want, len(want))
	}
	for i := range want {
		if buf[i] != want[i] {
			t.Fatalf("stream = % X, want % X (byte %d differs)", buf, want, i)
		}
	}
	if got := binary.LittleEndian.Uint32(buf[0:4]); int(got) != len(buf)-4 {
		t.Errorf("Length = %d, want %d (bytes after the field)", got, len(buf)-4)
	}
}

func TestParseNotificationStreamMultipleStamps(t *testing.T) {
	// Reference clients (and the TwinCAT runtime) may batch several stamps
	// per frame; build one by hand and verify the walk.
	ft1 := uint64(1000)
	ft2 := uint64(2000)
	buf := []byte{
		0x00, 0x00, 0x00, 0x00, // Length (advisory, ignored)
		0x02, 0x00, 0x00, 0x00, // Stamps: 2
	}
	buf = append(buf, le(ft1, 8)...)
	buf = append(buf, le(1, 4)...) // stamp 1: 1 sample
	buf = append(buf, le(11, 4)...)
	buf = append(buf, le(1, 4)...)
	buf = append(buf, 0xA1)
	buf = append(buf, le(ft2, 8)...)
	buf = append(buf, le(2, 4)...) // stamp 2: 2 samples
	buf = append(buf, le(22, 4)...)
	buf = append(buf, le(1, 4)...)
	buf = append(buf, 0xA2)
	buf = append(buf, le(23, 4)...)
	buf = append(buf, le(2, 4)...)
	buf = append(buf, 0xB1, 0xB2)

	got, err := ParseNotificationStream(buf)
	if err != nil {
		t.Fatalf("ParseNotificationStream: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("parsed %d samples, want 3", len(got))
	}
	want := []struct {
		handle uint32
		ft     uint64
		data   []byte
	}{
		{11, ft1, []byte{0xA1}},
		{22, ft2, []byte{0xA2}},
		{23, ft2, []byte{0xB1, 0xB2}},
	}
	for i, w := range want {
		if got[i].Handle != w.handle || got[i].Timestamp != w.ft ||
			len(got[i].Data) != len(w.data) || !bytes.Equal(got[i].Data, w.data) {
			t.Errorf("sample %d = %+v, want handle %d ft %d data % X", i, got[i], w.handle, w.ft, w.data)
		}
	}
}

func TestParseNotificationStreamMalformed(t *testing.T) {
	valid := BuildNotificationStream(1234, NotificationSample{Handle: 1, Data: []byte{9}})

	tests := []struct {
		name string
		mut  func(buf []byte) []byte
	}{
		{"too short", func([]byte) []byte { return valid[:4] }},
		{"zero stamps", func(buf []byte) []byte {
			b := append([]byte(nil), buf...)
			binary.LittleEndian.PutUint32(b[4:8], 0)
			return b
		}},
		{"implausible stamp count", func(buf []byte) []byte {
			b := append([]byte(nil), buf...)
			binary.LittleEndian.PutUint32(b[4:8], 1<<20)
			return b
		}},
		{"truncated stamp header", func(buf []byte) []byte {
			return valid[:14] // stream header + 6 of the 12 stamp bytes
		}},
		{"sample size past the end", func(buf []byte) []byte {
			b := append([]byte(nil), valid...)
			binary.LittleEndian.PutUint32(b[24:28], 100) // sample size field
			return b
		}},
		{"truncated sample data", func(buf []byte) []byte {
			return valid[:len(valid)-1]
		}},
		{"implausible sample count in stamp", func(buf []byte) []byte {
			b := append([]byte(nil), buf...)
			binary.LittleEndian.PutUint32(b[16:20], 1<<20) // stamp's sample count
			return b
		}},
		{"truncated sample header", func(buf []byte) []byte {
			// Stream header (8) + stamp header (12) fits, but the sample
			// header inside the stamp does not.
			return valid[:20]
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseNotificationStream(tt.mut(valid)); err == nil {
				t.Error("ParseNotificationStream err = nil, want error")
			}
		})
	}
}

func TestParseNotificationStreamRejectsClassicFormat(t *testing.T) {
	// The classic AdsNotificationHeader format ([handle][FILETIME][size]
	// [data]) must not parse as a stream: its second field (the FILETIME's
	// low half) is an implausible stamp count, which is what keeps the
	// client's format detection unambiguous.
	classic := make([]byte, 16+2)
	binary.LittleEndian.PutUint32(classic[0:4], 7)
	binary.LittleEndian.PutUint64(classic[4:12], 134_000_000_000_000_000)
	binary.LittleEndian.PutUint32(classic[12:16], 2)
	copy(classic[16:], []byte{0xAA, 0xBB})

	if _, err := ParseNotificationStream(classic); err == nil {
		t.Error("ParseNotificationStream(classic) err = nil, want error")
	}
}

// le renders v as little-endian with the given width.
func le(v uint64, width int) []byte {
	b := make([]byte, width)
	switch width {
	case 4:
		binary.LittleEndian.PutUint32(b, uint32(v))
	case 8:
		binary.LittleEndian.PutUint64(b, v)
	default:
		panic("unsupported width")
	}
	return b
}
