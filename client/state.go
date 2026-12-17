package client

import (
	"encoding/binary"
	"errors"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// StateChangeHandler is invoked with the new device state whenever the
// server pushes a state change. It runs on the client's reader goroutine.
type StateChangeHandler func(info StateInfo)

// RegisterStateNotification subscribes to the server's device state changes
// (the official RegisterAdsStateChanged flow): it registers an on-change
// device notification on the reserved IndexGroupDeviceData group and calls handler
// with the new StateInfo whenever the server reports a change. The handler
// runs on the client's reader goroutine.
//
// Returns the server-assigned notification handle; pass it to
// DeleteDeviceNotification to unsubscribe. Like the official client, the
// handler only fires when the state actually changes — duplicate pushes are
// collapsed.
func (c *Client) RegisterStateNotification(handler StateChangeHandler) (uint32, error) {
	if handler == nil {
		return 0, errors.New("ads client: register state notification: nil handler")
	}

	// The subscription's change-detection state lives in the closure: each
	// registration dedupes independently.
	var (
		last StateInfo
		have bool
	)

	return c.AddDeviceNotification(uint32(ads.IndexGroupDeviceData), 0, 4,
		ads.AdsTransServerOnCha, 0, 0, func(n DeviceNotification) {
			info, ok := parseStateInfo(n.Data)
			if !ok {
				return
			}
			if have && last == info {
				return // duplicate push: the state did not change
			}
			last, have = info, true
			handler(info)
		})
}

// parseStateInfo decodes the 4-byte device-state payload
// [adsState u16][deviceState u16]. Short payloads are rejected.
func parseStateInfo(data []byte) (StateInfo, bool) {
	if len(data) < 4 {
		return StateInfo{}, false
	}
	return StateInfo{
		AdsState:    ads.ADSState(binary.LittleEndian.Uint16(data[0:2])),
		DeviceState: binary.LittleEndian.Uint16(data[2:4]),
	}, true
}
