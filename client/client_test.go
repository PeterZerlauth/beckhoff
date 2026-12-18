package client_test

import (
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/client"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
)

const (
	// testRouterNetId must match the NetId in client/settings.json.
	testRouterNetId = "192.168.1.20.1.1"
	testServerPort  = 25000
	testServerName  = "TestServer"
)

// setup starts a router, an ADS server with fixed test data and a connected
// client, and returns the client. Everything is torn down with the test.
func setup(t *testing.T) *client.Client {
	t.Helper()

	// Point the global logger at a temp dir so test runs do not drop log
	// files into the source tree.
	logger.GetLogger(t.TempDir(), 7)

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("start router: %v", err)
	}
	t.Cleanup(r.Stop)

	var written uint32
	var writtenStr [16]byte

	srv := server.NewServer(testServerPort, testServerName)

	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		switch {
		case indexGroup == 1000 && indexOffset == 1 && len(buf) >= 2:
			binary.LittleEndian.PutUint16(buf, 42)
			return ads.NoError
		case indexGroup == 1000 && indexOffset == 5 && len(buf) >= 4:
			binary.LittleEndian.PutUint32(buf, written)
			return ads.NoError
		case indexGroup == 1000 && indexOffset == 6 && len(buf) >= 16:
			copy(buf, writtenStr[:])
			return ads.NoError
		case indexGroup == 1000 && indexOffset == 11 && len(buf) >= 1:
			buf[0] = 7
			return ads.NoError
		case indexGroup == 1000 && indexOffset == 12 && len(buf) >= 8:
			binary.LittleEndian.PutUint64(buf, 0x0102030405060708)
			return ads.NoError
		case indexGroup == 1000 && indexOffset == 13 && len(buf) >= 4:
			binary.LittleEndian.PutUint32(buf, math.Float32bits(1.5))
			return ads.NoError
		case indexGroup == 1000 && indexOffset == 14 && len(buf) >= 8:
			binary.LittleEndian.PutUint64(buf, math.Float64bits(2.5))
			return ads.NoError
		default:
			return ads.DeviceSymbolNotFound
		}
	}
	srv.OnWrite = func(indexGroup, indexOffset uint32, data []byte) ads.ErrorCode {
		switch {
		case indexGroup == 1000 && indexOffset == 5 && len(data) >= 4:
			written = binary.LittleEndian.Uint32(data)
			return ads.NoError
		case indexGroup == 1000 && indexOffset == 6 && len(data) <= len(writtenStr):
			copy(writtenStr[:], data)
			return ads.NoError
		default:
			return ads.DeviceSymbolNotFound
		}
	}
	srv.OnReadWrite = func(indexGroup, indexOffset uint32, readData, writeData []byte) ads.ErrorCode {
		if indexGroup == 1000 && indexOffset == 3 && len(writeData) >= 2 && len(readData) >= 2 {
			binary.LittleEndian.PutUint16(readData, binary.LittleEndian.Uint16(writeData)*2)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}

	if err := srv.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(srv.Stop)

	c := client.NewClient()
	c.SetTimeout(3 * time.Second)
	if err := c.Connect(testRouterNetId, testServerPort); err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	return c
}

func TestClient(t *testing.T) {
	c := setup(t)

	t.Run("ReadDeviceInfo", func(t *testing.T) {
		info, err := c.ReadDeviceInfo()
		if err != nil {
			t.Fatalf("ReadDeviceInfo: %v", err)
		}
		if info.Name != testServerName {
			t.Errorf("Name = %q, want %q", info.Name, testServerName)
		}
		if info.Version.Major != 1 || info.Version.Minor != 2 || info.Version.Build != 3 {
			t.Errorf("Version = %+v, want 1.2.3", info.Version)
		}
	})

	t.Run("ReadState", func(t *testing.T) {
		state, err := c.ReadState()
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		if state.AdsState != ads.STATE_RUN {
			t.Errorf("AdsState = %d, want STATE_RUN (%d)", state.AdsState, ads.STATE_RUN)
		}
	})

	t.Run("Read", func(t *testing.T) {
		buf := make([]byte, 2)
		if err := c.Read(1000, 1, buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got := binary.LittleEndian.Uint16(buf); got != 42 {
			t.Errorf("value = %d, want 42", got)
		}
	})

	t.Run("WriteReadRoundTrip", func(t *testing.T) {
		if err := c.Write(1000, 5, []byte{0x78, 0x56, 0x34, 0x12}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		buf := make([]byte, 4)
		if err := c.Read(1000, 5, buf); err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got := binary.LittleEndian.Uint32(buf); got != 0x12345678 {
			t.Errorf("value = 0x%08X, want 0x12345678", got)
		}
	})

	t.Run("ReadWrite", func(t *testing.T) {
		read := make([]byte, 2)
		write := []byte{0x15, 0x00} // 21
		if err := c.ReadWrite(1000, 3, read, write); err != nil {
			t.Fatalf("ReadWrite: %v", err)
		}
		if got := binary.LittleEndian.Uint16(read); got != 42 {
			t.Errorf("result = %d, want 42 (21 * 2)", got)
		}
	})

	t.Run("ReadUSINT", func(t *testing.T) {
		v, err := c.ReadUSINT(1000, 11)
		if err != nil {
			t.Fatalf("ReadUSINT: %v", err)
		}
		if v != 7 {
			t.Errorf("value = %d, want 7", v)
		}
	})

	t.Run("ReadUINT", func(t *testing.T) {
		v, err := c.ReadUINT(1000, 1)
		if err != nil {
			t.Fatalf("ReadUINT: %v", err)
		}
		if v != 42 {
			t.Errorf("value = %d, want 42", v)
		}
	})

	t.Run("ReadUDINT", func(t *testing.T) {
		if err := c.Write(1000, 5, []byte{0xEF, 0xBE, 0xAD, 0xDE}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		v, err := c.ReadUDINT(1000, 5)
		if err != nil {
			t.Fatalf("ReadUDINT: %v", err)
		}
		if v != 0xDEADBEEF {
			t.Errorf("value = 0x%08X, want 0xDEADBEEF", v)
		}
	})

	t.Run("ReadULINT", func(t *testing.T) {
		v, err := c.ReadULINT(1000, 12)
		if err != nil {
			t.Fatalf("ReadULINT: %v", err)
		}
		if v != 0x0102030405060708 {
			t.Errorf("value = 0x%016X, want 0x0102030405060708", v)
		}
	})

	t.Run("ReadREAL", func(t *testing.T) {
		v, err := c.ReadREAL(1000, 13)
		if err != nil {
			t.Fatalf("ReadREAL: %v", err)
		}
		if v != 1.5 {
			t.Errorf("value = %v, want 1.5", v)
		}
	})

	t.Run("ReadLREAL", func(t *testing.T) {
		v, err := c.ReadLREAL(1000, 14)
		if err != nil {
			t.Fatalf("ReadLREAL: %v", err)
		}
		if v != 2.5 {
			t.Errorf("value = %v, want 2.5", v)
		}
	})

	t.Run("TypedReadsErrorPath", func(t *testing.T) {
		cases := []struct {
			name string
			fn   func() error
		}{
			{"ReadUSINT", func() error { _, err := c.ReadUSINT(9999, 0); return err }},
			{"ReadUINT", func() error { _, err := c.ReadUINT(9999, 0); return err }},
			{"ReadUDINT", func() error { _, err := c.ReadUDINT(9999, 0); return err }},
			{"ReadULINT", func() error { _, err := c.ReadULINT(9999, 0); return err }},
			{"ReadREAL", func() error { _, err := c.ReadREAL(9999, 0); return err }},
			{"ReadLREAL", func() error { _, err := c.ReadLREAL(9999, 0); return err }},
		}
		for _, tc := range cases {
			if err := tc.fn(); err == nil {
				t.Errorf("%s on unknown address: want error", tc.name)
			}
		}
	})

	t.Run("StringRoundTrip", func(t *testing.T) {
		if err := c.WriteAnyString(1000, 6, "hello ads", 16, client.EncodingAnsi); err != nil {
			t.Fatalf("WriteAnyString: %v", err)
		}
		s, err := c.ReadAnyString(1000, 6, 16, client.EncodingAnsi)
		if err != nil {
			t.Fatalf("ReadAnyString: %v", err)
		}
		if s != "hello ads" {
			t.Errorf("string = %q, want %q", s, "hello ads")
		}
	})

	t.Run("ReadAny", func(t *testing.T) {
		data, err := c.ReadAny(1000, 1, 2)
		if err != nil {
			t.Fatalf("ReadAny: %v", err)
		}
		if got := binary.LittleEndian.Uint16(data); got != 42 {
			t.Errorf("value = %d, want 42", got)
		}
	})

	t.Run("WriteControl", func(t *testing.T) {
		if err := c.WriteControl(ams.StateInfo{AdsState: ads.STATE_STOP}); err != nil {
			t.Fatalf("WriteControl: %v", err)
		}
		state, err := c.ReadState()
		if err != nil {
			t.Fatalf("ReadState: %v", err)
		}
		if state.AdsState != ads.STATE_STOP {
			t.Errorf("AdsState = %d, want STATE_STOP (%d)", state.AdsState, ads.STATE_STOP)
		}
	})

	t.Run("ServerErrorCode", func(t *testing.T) {
		err := c.Read(9999, 0, make([]byte, 2))
		var se *client.StatusError
		if !errors.As(err, &se) {
			t.Fatalf("err = %v, want *client.StatusError", err)
		}
		if se.Code != ads.DeviceSymbolNotFound {
			t.Errorf("Code = 0x%04X, want DeviceSymbolNotFound (0x%04X)", uint32(se.Code), uint32(ads.DeviceSymbolNotFound))
		}
	})

	t.Run("Address", func(t *testing.T) {
		if !c.IsConnected() {
			t.Error("IsConnected = false, want true")
		}
		if addr := c.Address(); addr.Port != testServerPort {
			t.Errorf("Address().Port = %d, want %d", addr.Port, testServerPort)
		}
	})
}

func TestClientNotConnected(t *testing.T) {
	c := client.NewClient()

	if err := c.Read(1000, 1, make([]byte, 2)); !errors.Is(err, client.ErrNotConnected) {
		t.Errorf("Read err = %v, want ErrNotConnected", err)
	}
	if _, err := c.ReadState(); !errors.Is(err, client.ErrNotConnected) {
		t.Errorf("ReadState err = %v, want ErrNotConnected", err)
	}
	if c.IsConnected() {
		t.Error("IsConnected = true, want false")
	}
}

// TestMultipleServers verifies that one router can host several servers and
// several clients at once: each server is distinguished by its AMS port, and
// each client gets a distinct router-assigned AMS port back.
func TestMultipleServers(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("start router: %v", err)
	}
	t.Cleanup(r.Stop)

	newServer := func(port uint16, name string, value uint16) *server.Server {
		srv := server.NewServer(port, name)
		srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
			if indexGroup == 1 && indexOffset == 1 && len(buf) >= 2 {
				binary.LittleEndian.PutUint16(buf, value)
				return ads.NoError
			}
			return ads.DeviceSymbolNotFound
		}
		if err := srv.Start(); err != nil {
			t.Fatalf("start server %s: %v", name, err)
		}
		t.Cleanup(srv.Stop)
		return srv
	}

	newServer(25000, "Server1", 111)
	newServer(25001, "Server2", 222)

	dial := func(port uint16) *client.Client {
		c := client.NewClient()
		c.SetTimeout(3 * time.Second)
		if err := c.Connect(testRouterNetId, port); err != nil {
			t.Fatalf("connect client to port %d: %v", port, err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}

	c1 := dial(25000)
	c2 := dial(25001)

	// Each client must read its own server's value, not the other's.
	buf1 := make([]byte, 2)
	if err := c1.Read(1, 1, buf1); err != nil {
		t.Fatalf("c1 read: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf1); got != 111 {
		t.Errorf("c1 value = %d, want 111 (Server1)", got)
	}

	buf2 := make([]byte, 2)
	if err := c2.Read(1, 1, buf2); err != nil {
		t.Fatalf("c2 read: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf2); got != 222 {
		t.Errorf("c2 value = %d, want 222 (Server2)", got)
	}

	// Device info must also resolve to the correct server per client.
	info1, err := c1.ReadDeviceInfo()
	if err != nil {
		t.Fatalf("c1 ReadDeviceInfo: %v", err)
	}
	if info1.Name != "Server1" {
		t.Errorf("c1 device = %q, want Server1", info1.Name)
	}

	info2, err := c2.ReadDeviceInfo()
	if err != nil {
		t.Fatalf("c2 ReadDeviceInfo: %v", err)
	}
	if info2.Name != "Server2" {
		t.Errorf("c2 device = %q, want Server2", info2.Name)
	}
}
