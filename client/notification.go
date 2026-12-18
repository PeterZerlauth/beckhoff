package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// notification is one active device-notification registration: the handler
// plus the parameters it was registered with. Resurrect re-applies the
// records after a link loss, when the server has dropped the subscriptions
// and assigns fresh handles.
type notification struct {
	handler     NotificationHandler
	indexGroup  uint32
	indexOffset uint32
	length      uint32
	mode        ads.AdsTransMode
	maxDelay    time.Duration
	cycleTime   time.Duration

	// old is the server-assigned handle before a Resurrect; reRegister uses
	// it to build the old-to-new handle mapping.
	old uint32

	// symbolName is set for value registrations on a named symbol (see
	// AddDeviceNotificationByName): Resurrect re-resolves the symbol handle
	// by name instead of reusing the dead index offset.
	symbolName string
}

// NotificationHandler is invoked whenever the server pushes a device
// notification for the handle it was registered with.
//
// It runs on the client's reader goroutine: the handler must not call client
// methods that wait for a response (Read, Write, ...), because blocking there
// would keep responses from being delivered.
type NotificationHandler func(n DeviceNotification)

// DeviceNotification is one sample pushed by the server for a registered
// device notification (command 0x0008).
type DeviceNotification struct {
	// Handle is the notification handle assigned by the server.
	Handle uint32

	// Timestamp is the sample time reported by the server, converted from
	// the wire's Windows FILETIME format.
	Timestamp time.Time

	// Data is a copy of the sample payload.
	Data []byte
}

/* ===================== DEVICE NOTIFICATIONS ===================== */

// AddDeviceNotification registers a device notification on the connected
// device by index group/offset. To register by symbol name, use
// AddDeviceNotificationByName.
//
// The server pushes samples with command 0x0008 on value change
// (ads.AdsTransServerOnCha) or every cycleTime
// (ads.AdsTransServerCycle). maxDelay and cycleTime are sent as 100ns ticks
// on the wire; values below 100ns are sent as 0.
//
// Returns the notification handle assigned by the server; pass it to
// DeleteDeviceNotification. handler runs on the client's reader goroutine.
func (c *Client) AddDeviceNotification(indexGroup, indexOffset uint32, length uint32, mode ads.AdsTransMode, maxDelay, cycleTime time.Duration, handler NotificationHandler) (uint32, error) {
	if handler == nil {
		return 0, errors.New("ads client: add device notification: nil handler")
	}
	if length == 0 {
		return 0, errors.New("ads client: add device notification: zero length")
	}

	// Official request layout: group (4) + offset (4) + length (4) + mode
	// (4) + max delay (4) + cycle time (4) + 16 reserved zero bytes. The
	// two delays are 100ns ticks on the wire.
	payload := make([]byte, 40)
	binary.LittleEndian.PutUint32(payload[0:4], indexGroup)
	binary.LittleEndian.PutUint32(payload[4:8], indexOffset)
	binary.LittleEndian.PutUint32(payload[8:12], length)
	binary.LittleEndian.PutUint32(payload[12:16], uint32(mode))
	binary.LittleEndian.PutUint32(payload[16:20], durationTo100ns(maxDelay))
	binary.LittleEndian.PutUint32(payload[20:24], durationTo100ns(cycleTime))

	const op = "adddevicenotification"
	resp, err := c.do(op, ads.CmdAddNotification, payload)
	if err != nil {
		return 0, err
	}
	if err := statusFrom(op, resp); err != nil {
		return 0, err
	}
	if len(resp) < 8 {
		return 0, fmt.Errorf("ads %s: short response (%d bytes)", op, len(resp))
	}
	handle := binary.LittleEndian.Uint32(resp[4:8])

	c.notifMu.Lock()
	c.notifs[handle] = &notification{
		handler:     handler,
		indexGroup:  indexGroup,
		indexOffset: indexOffset,
		length:      length,
		mode:        mode,
		maxDelay:    maxDelay,
		cycleTime:   cycleTime,
	}
	c.notifMu.Unlock()

	return handle, nil
}

// DeleteDeviceNotification removes a notification registered with
// AddDeviceNotification: the server stops pushing samples and frees the
// handle.
func (c *Client) DeleteDeviceNotification(handle uint32) error {
	var payload [4]byte
	binary.LittleEndian.PutUint32(payload[:], handle)

	const op = "deletedevicenotification"
	resp, err := c.do(op, ads.CmdDeleteNotification, payload[:])
	if err != nil {
		return err
	}
	if err := statusFrom(op, resp); err != nil {
		return err
	}

	c.notifMu.Lock()
	delete(c.notifs, handle)
	symbolHandle, heldSymbol := c.notifSymbols[handle]
	delete(c.notifSymbols, handle)
	c.notifMu.Unlock()

	if heldSymbol {
		// By-name subscriptions hold a symbol handle; release it now.
		// Best effort: the deletion already succeeded, and the server
		// drops the handle with the connection anyway.
		_ = c.ReleaseSymbolHandle(symbolHandle)
	}

	return nil
}

// dispatchNotification parses and dispatches one pushed device notification
// (command 0x0008). It understands both wire formats: the official
// AdsNotificationStream stamp batch (ads.ParseNotificationStream) and the
// classic single-sample header [handle][FILETIME][cbSample][data] pushed by
// older versions of this library. The classic parse runs first and cannot be
// confused with the stream format: its sample-size field lands on the high
// half of a stream FILETIME and never fits in the payload.
func (c *Client) dispatchNotification(payload []byte) {
	// Classic single-sample format.
	if len(payload) >= 16 {
		handle := binary.LittleEndian.Uint32(payload[0:4])
		filetime := binary.LittleEndian.Uint64(payload[4:12])
		size := binary.LittleEndian.Uint32(payload[12:16])
		if uint64(size) <= uint64(len(payload)-16) {
			c.deliverNotification(handle, filetime, payload[16:16+int(size)])
			return
		}
	}

	// Official stamp-batch format; malformed streams are dropped.
	if samples, err := ads.ParseNotificationStream(payload); err == nil {
		for _, s := range samples {
			c.deliverNotification(s.Handle, s.Timestamp, s.Data)
		}
	}
}

// deliverNotification dispatches one sample to the handler registered for a
// notification handle; unknown handles are dropped.
func (c *Client) deliverNotification(handle uint32, filetime uint64, data []byte) {
	c.notifMu.Lock()
	n := c.notifs[handle]
	c.notifMu.Unlock()

	if n != nil {
		sample := make([]byte, len(data))
		copy(sample, data)
		n.handler(DeviceNotification{
			Handle:    handle,
			Timestamp: filetimeToTime(filetime),
			Data:      sample,
		})
	}
}
