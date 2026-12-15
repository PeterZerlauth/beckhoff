package integration

import (
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/client"
)

// TestStateNotificationEndToEnd verifies the device state-change notification
// through the full stack: the client registers on the reserved device state
// group, WriteControl changes push the new state, unchanged states push
// nothing and deletion stops the stream.
func TestStateNotificationEndToEnd(t *testing.T) {
	startRouter(t)
	startServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	states := make(chan client.StateInfo, 8)
	handle, err := c.RegisterStateNotification(func(info client.StateInfo) { states <- info })
	if err != nil {
		t.Fatalf("RegisterStateNotification: %v", err)
	}
	if handle == 0 {
		t.Fatal("notification handle = 0, want non-zero")
	}

	// A state change through WriteControl pushes the new state and device
	// word.
	if err := c.WriteControl(client.StateInfo{AdsState: ads.STATE_STOP, DeviceState: 0x1234}); err != nil {
		t.Fatalf("WriteControl: %v", err)
	}
	select {
	case info := <-states:
		if info.AdsState != ads.STATE_STOP || info.DeviceState != 0x1234 {
			t.Errorf("state = %+v, want STATE_STOP/0x1234", info)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no state notification after WriteControl")
	}

	// The same state again must not push (on-change semantics).
	if err := c.WriteControl(client.StateInfo{AdsState: ads.STATE_STOP, DeviceState: 0x1234}); err != nil {
		t.Fatalf("WriteControl (same): %v", err)
	}
	select {
	case info := <-states:
		t.Fatalf("unexpected state notification for unchanged state: %+v", info)
	case <-time.After(300 * time.Millisecond):
	}

	// Deleting the notification stops the stream.
	if err := c.DeleteDeviceNotification(handle); err != nil {
		t.Fatalf("DeleteDeviceNotification: %v", err)
	}
	if err := c.WriteControl(client.StateInfo{AdsState: ads.STATE_RUN}); err != nil {
		t.Fatalf("WriteControl (after delete): %v", err)
	}
	select {
	case info := <-states:
		t.Fatalf("state notification after delete: %+v", info)
	case <-time.After(300 * time.Millisecond):
	}

	// The server's state actually changed even without a notification.
	state, err := c.ReadState()
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if state.AdsState != ads.STATE_RUN {
		t.Errorf("AdsState = %d, want STATE_RUN (%d)", state.AdsState, ads.STATE_RUN)
	}
}
