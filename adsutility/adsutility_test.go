package adsutility

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ams"
)

func mustNetID(t *testing.T, s string) ams.NetId {
	t.Helper()
	n, err := ams.ParseNetId(s)
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	return n
}

// TestMarshalOfficialLayout pins the wire format: a ServerInfo request for
// NetId 192.168.1.20.1.1 with one ComputerName tag, byte for byte as the
// official native layout prescribes (little-endian, cookie 0x71146603).
func TestMarshalOfficialLayout(t *testing.T) {
	msg := &Message{
		InvokeID:  7,
		ServiceID: ServiceServerInfo,
		Address: Address{
			NetID: mustNetID(t, "192.168.1.20.1.1"),
			Port:  48898,
		},
		Tags: []Tag{StringTag(TagComputerName, "TC-PC")},
	}

	want, err := hex.DecodeString(
		// cookie
		"03661471" +
			// invoke id
			"07000000" +
			// service id 1, response bit clear
			"01000000" +
			// address: netid + port 0xBF02
			"c0a801140101" + "02bf" +
			// tag count 1
			"01000000" +
			// tag: id 5 (ComputerName), len 6, "TC-PC\0"
			"0500" + "0600" + "54432d504300")
	if err != nil {
		t.Fatalf("test vector: %v", err)
	}

	got, err := Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("marshal mismatch:\n got %x\nwant %x", got, want)
	}

	// And the bytes decode back to the same message.
	back, err := Unmarshal(got)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.InvokeID != msg.InvokeID || back.ServiceID != msg.ServiceID || back.Response != msg.Response {
		t.Errorf("header mismatch: %+v", back)
	}
	if back.Address != msg.Address {
		t.Errorf("address mismatch: %+v", back.Address)
	}
	if len(back.Tags) != 1 || back.Tags[0].ID != TagComputerName || string(back.Tags[0].Value) != "TC-PC\x00" {
		t.Errorf("tag mismatch: %+v", back.Tags)
	}
}

func TestRoundTrip(t *testing.T) {
	netID := mustNetID(t, "10.0.0.2.1.1")
	msg := &Message{
		InvokeID:  -3,
		ServiceID: ServiceReadRoutes,
		Response:  true,
		Address:   Address{NetID: netID, Port: 8016},
		Tags: []Tag{
			ResultTag(0),
			NetIDTag(netID),
			StringTag(TagRouteName, "plant-a"),
			{ID: TagRouteInfo, Value: []byte{1, 2, 3, 4, 5}},
			{ID: TagFingerprint, Value: []byte("sha256:deadbeef")},
		},
	}

	data, err := Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	back, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.InvokeID != msg.InvokeID || back.ServiceID != msg.ServiceID || !back.Response {
		t.Errorf("header mismatch: %+v", back)
	}
	if back.Address != msg.Address {
		t.Errorf("address mismatch: %+v", back.Address)
	}
	if len(back.Tags) != len(msg.Tags) {
		t.Fatalf("tag count = %d, want %d", len(back.Tags), len(msg.Tags))
	}
	for i := range msg.Tags {
		if back.Tags[i].ID != msg.Tags[i].ID || !bytes.Equal(back.Tags[i].Value, msg.Tags[i].Value) {
			t.Errorf("tag %d mismatch: %+v", i, back.Tags[i])
		}
	}
}

func TestUnmarshalRejects(t *testing.T) {
	netID := mustNetID(t, "10.0.0.2.1.1")
	valid := func() []byte {
		data, err := Marshal(&Message{
			InvokeID: 1, ServiceID: ServiceServerInfo,
			Address: Address{NetID: netID},
			Tags:    []Tag{ResultTag(0)},
		})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return data
	}

	cases := []struct {
		name string
		mut  func([]byte) []byte
	}{
		{"too-short", func(d []byte) []byte { return d[:20] }},
		{"bad-cookie", func(d []byte) []byte {
			d = append([]byte(nil), d...)
			d[0] ^= 0xFF
			return d
		}},
		{"negative-tag-count", func(d []byte) []byte {
			d = append([]byte(nil), d...)
			binary.LittleEndian.PutUint32(d[20:], 0xFFFFFFFF) // -1 as int32
			return d
		}},
		{"tag-count-exceeds-size", func(d []byte) []byte {
			d = append([]byte(nil), d...)
			binary.LittleEndian.PutUint32(d[20:], 100)
			return d
		}},
		{"truncated-tag-header", func(d []byte) []byte {
			d = append([]byte(nil), d...)
			binary.LittleEndian.PutUint32(d[20:], 2) // claims two tags; the second header no longer fits
			return d
		}},
		{"truncated-tag-payload", func(d []byte) []byte {
			d = append([]byte(nil), d...)
			binary.LittleEndian.PutUint16(d[26:], 100) // tag length beyond the message
			return d
		}},
		{"trailing-bytes", func(d []byte) []byte { return append(append([]byte(nil), d...), 0x00) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Unmarshal(tc.mut(valid())); err == nil {
				t.Error("want error")
			}
		})
	}
}

func TestUnmarshalCookie2Accepted(t *testing.T) {
	data, err := Marshal(&Message{InvokeID: 2, ServiceID: ServiceServerInfo})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	binary.LittleEndian.PutUint32(data, MagicCookie2)
	m, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("unmarshal with cookie2: %v", err)
	}
	if m.InvokeID != 2 {
		t.Errorf("invoke id = %d, want 2", m.InvokeID)
	}
}

func TestAccessors(t *testing.T) {
	netID := mustNetID(t, "192.168.1.20.1.1")
	m := &Message{
		ServiceID: ServiceServerInfo,
		Response:  true,
		Tags: []Tag{
			ResultTag(0),
			NetIDTag(netID),
			StringTag(TagComputerName, "TC-PC"),
			{ID: TagTcVersion, Value: []byte{3, 1, 0x38, 0x0a}},
		},
	}

	gotNetID, ok := m.NetID()
	if !ok || gotNetID != netID {
		t.Errorf("NetID = (%v, %v), want (%v, true)", gotNetID, ok, netID)
	}
	code, ok := m.ResultCode()
	if !ok || code != 0 {
		t.Errorf("ResultCode = (%d, %v), want (0, true)", code, ok)
	}
	name, ok := m.StringTag(TagComputerName)
	if !ok || name != "TC-PC" {
		t.Errorf("ComputerName = (%q, %v), want (TC-PC, true)", name, ok)
	}
	if _, ok := m.StringTag(TagDescription); ok {
		t.Error("missing tag: want false")
	}
	// A wrong-sized NetId tag does not decode.
	bad := &Message{Tags: []Tag{{ID: TagNetID, Value: []byte{1, 2, 3}}}}
	if _, ok := bad.NetID(); ok {
		t.Error("short NetId tag: want false")
	}
}

func TestStringTagEncoding(t *testing.T) {
	tag := StringTag(TagDescription, "glühweih") // UTF-8 multibyte
	want := append([]byte("glühweih"), 0)
	if !bytes.Equal(tag.Value, want) {
		t.Errorf("StringTag value = %x, want %x", tag.Value, want)
	}
}
