package ams

import (
	"bytes"
	"testing"
)

// FuzzDecodeInto feeds arbitrary bytes as a candidate AMS header. Any input
// must parse without panicking; a successful parse must reproduce the first
// HeaderSize bytes exactly on re-encode (the decode copies the fields
// verbatim, so the round trip is lossless).
func FuzzDecodeInto(f *testing.F) {
	valid := make([]byte, HeaderSize)
	for i := range valid {
		valid[i] = byte(i * 7)
	}
	f.Add(valid)
	f.Add([]byte{})
	f.Add(make([]byte, HeaderSize-1))
	f.Add(make([]byte, HeaderSize+16))

	f.Fuzz(func(t *testing.T, data []byte) {
		h := &Header{}
		err := DecodeInto(data, h)
		if err != nil {
			if len(data) >= HeaderSize {
				t.Fatalf("DecodeInto rejected %d bytes: %v", len(data), err)
			}
			return
		}
		if len(data) < HeaderSize {
			t.Fatalf("DecodeInto accepted %d bytes", len(data))
		}
		if got := h.Encode(); !bytes.Equal(got, data[:HeaderSize]) {
			t.Fatalf("round trip differs: encoded %d bytes from a %d-byte header", len(got), HeaderSize)
		}
	})
}

// FuzzParseNetId feeds arbitrary strings as a candidate NetId. A successful
// parse must be idempotent: rendering the NetId and parsing the result again
// yields the same NetId (String renders the canonical six-decimal form, which
// ParseNetId always accepts).
func FuzzParseNetId(f *testing.F) {
	f.Add("192.168.1.20.1.1")
	f.Add("")
	f.Add("1.2.3.4.5")
	f.Add("1.2.3.4.5.6.7")
	f.Add("256.1.1.1.1.1")
	f.Add("not a netid")
	f.Add("+1.2.3.4.5.6")
	f.Add("001.002.003.004.005.006")

	f.Fuzz(func(t *testing.T, s string) {
		id, err := ParseNetId(s)
		if err != nil {
			return
		}
		again, err := ParseNetId(id.String())
		if err != nil {
			t.Fatalf("ParseNetId(%q) succeeded but canonical form %q re-parses with %v", s, id.String(), err)
		}
		if again != id {
			t.Fatalf("ParseNetId(%q) round trip differs: %v vs %v", s, again, id)
		}
	})
}
