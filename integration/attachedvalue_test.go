package integration

import (
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/client"
	"github.com/PeterZerlauth/beckhoff/server"
)

// TestAttachedSymbolValueEndToEnd verifies the attached-value flow over the
// full stack: a symbol registered with its value attached serves handle-based
// reads, writes land in the caller's backing array, and on-change
// notifications fire for writes through the server.
func TestAttachedSymbolValueEndToEnd(t *testing.T) {
	startRouter(t)

	// The caller owns the backing array: no callbacks, no data area — the
	// attached value serves the symbol. Without an address the client's
	// typed-read fast path yields to the handle-based name flow.
	value := []byte{42, 0}
	ss := server.NewSymbolicServer(serverPort1, "PLC-1")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nValue", Size: 2, DataType: ads.DtInt16, Type: "INT",
		Value: value,
	})
	ss.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := ss.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(ss.Stop)

	c := connectClient(t, serverPort1)

	// Read by name goes through a symbol handle: the attached value answers.
	buf, err := c.ReadByNameAny("MAIN.nValue", 2)
	if err != nil {
		t.Fatalf("ReadByNameAny: %v", err)
	}
	if got := binary.LittleEndian.Uint16(buf); got != 42 {
		t.Errorf("read value = %d, want 42", got)
	}

	// Typed read: the info carries no address, so ReadValue uses the
	// handle-based name flow.
	v, err := client.ReadValueByNameAs[int16](c, "MAIN.nValue")
	if err != nil {
		t.Fatalf("ReadValueByNameAs[int16]: %v", err)
	}
	if v != 42 {
		t.Errorf("typed read value = %d, want 42", v)
	}

	// Write by name lands in the caller's buffer.
	if err := c.WriteByName("MAIN.nValue", []byte{0x34, 0x12}); err != nil {
		t.Fatalf("WriteByName: %v", err)
	}
	if got := binary.LittleEndian.Uint16(value); got != 0x1234 {
		t.Errorf("caller buffer = 0x%04X, want 0x1234 (write must land in place)", got)
	}

	// An on-change notification on the symbol fires for writes through the
	// server, carrying the fresh sample.
	notes := make(chan client.DeviceNotification, 4)
	if _, err := c.AddDeviceNotificationByName("MAIN.nValue",
		ads.AdsTransServerOnCha, 0, 0,
		func(n client.DeviceNotification) { notes <- n }); err != nil {
		t.Fatalf("AddDeviceNotificationByName: %v", err)
	}
	if err := c.WriteByName("MAIN.nValue", []byte{0x78, 0x56}); err != nil {
		t.Fatalf("WriteByName after subscribe: %v", err)
	}
	select {
	case n := <-notes:
		if len(n.Data) < 2 || binary.LittleEndian.Uint16(n.Data) != 0x5678 {
			t.Errorf("notification data = % X, want sample 0x5678", n.Data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after attached-value write")
	}
}
