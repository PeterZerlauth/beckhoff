package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
)

/* ===================== CONNECT ======================== */
func (c *Client) Connect(netid string, port uint16) error {
	nid, err := ams.ParseNetId(netid)
	if err != nil {
		return err
	}
	return c.ConnectAddress(ams.Address{NetId: nid, Port: port})
}

// ConnectAddress establishes a connection to the given ADS device address.
func (c *Client) ConnectAddress(addr ams.Address) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn != nil {
		return errors.New("ads client: already connected")
	}

	routerAddr := c.routerAddr
	if routerAddr == "" {
		routerAddr = ams.DefaultRouterAddress
	}

	conn, err := net.DialTimeout("tcp", routerAddr, c.timeout)
	if err != nil {
		return fmt.Errorf("ads client: dial router: %w", err)
	}

	// The router assigns this client's AMS source port during registration
	// (register sends UNFIXEDPORT and adopts the assigned address), so
	// multiple clients on this host each get a distinct route.
	if err := c.register(conn); err != nil {
		_ = conn.Close()
		return err
	}

	// Clear the handshake read deadlines: operation timeouts are enforced
	// by do()'s select, not by connection deadlines.
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Time{})

	c.conn = conn
	c.addr = addr

	go c.readLoop(conn)

	return nil
}

// Read reads indexGroup/indexOffset into buf and returns the number of
// data bytes received. Short reads leave the remaining buffer untouched.
func (c *Client) Read(indexGroup, indexOffset uint32, buf []byte) error {
	payload := make([]byte, 12)
	binary.LittleEndian.PutUint32(payload[0:4], indexGroup)
	binary.LittleEndian.PutUint32(payload[4:8], indexOffset)
	binary.LittleEndian.PutUint32(payload[8:12], uint32(len(buf)))

	resp, err := c.do("read", ads.CmdRead, payload)
	if err != nil {
		return err
	}

	if err := statusFrom("read", resp); err != nil {
		return err
	}

	// Response body: error code (4 bytes) + data length (4 bytes) + data.
	if len(resp) < 8 {
		return fmt.Errorf("ads read: short response (%d bytes)", len(resp))
	}

	n := int(binary.LittleEndian.Uint32(resp[4:8]))

	if n > len(resp)-8 {
		return fmt.Errorf("ads read: invalid data length %d", n)
	}

	if n > len(buf) {
		return fmt.Errorf(
			"ads read: server returned %d bytes, buffer holds %d",
			n, len(buf),
		)
	}

	copy(buf, resp[8:8+n])

	return nil
}

// Write writes data to the device at indexGroup/indexOffset.
func (c *Client) Write(indexGroup, indexOffset uint32, data []byte) error {
	payload := make([]byte, 12+len(data))
	binary.LittleEndian.PutUint32(payload[0:4], indexGroup)
	binary.LittleEndian.PutUint32(payload[4:8], indexOffset)
	binary.LittleEndian.PutUint32(payload[8:12], uint32(len(data)))
	copy(payload[12:], data)

	resp, err := c.do("write", ads.CmdWrite, payload)
	if err != nil {
		return err
	}
	return statusFrom("write", resp)
}

// ReadDeviceInfo reads the identification and version number of the server.
func (c *Client) ReadDeviceInfo() (ams.DeviceInfo, error) {
	resp, err := c.do("readdeviceinfo", ads.CmdReadDeviceInfo, nil)
	if err != nil {
		return ams.DeviceInfo{}, err
	}
	if err := statusFrom("readdeviceinfo", resp); err != nil {
		return ams.DeviceInfo{}, err
	}

	// Response body: err(4) + major(1) + minor(1) + build(2) + name(16).
	if len(resp) < 8 {
		return ams.DeviceInfo{}, fmt.Errorf("ads readdeviceinfo: short response (%d bytes)", len(resp))
	}

	info := ams.DeviceInfo{
		Version: ams.Version{
			Major: resp[4],
			Minor: resp[5],
			Build: binary.LittleEndian.Uint16(resp[6:8]),
		},
	}
	if len(resp) >= 24 {
		info.Name = strings.TrimRight(string(resp[8:24]), "\x00")
	}
	return info, nil
}

// ReadState reads the ADS state and the device state from the server.
func (c *Client) ReadState() (ams.StateInfo, error) {
	resp, err := c.do("readstate", ads.CmdReadState, nil)
	if err != nil {
		return ams.StateInfo{}, err
	}
	if err := statusFrom("readstate", resp); err != nil {
		return ams.StateInfo{}, err
	}

	// Response body: err(4) + adsState(2) + deviceState(2).
	if len(resp) < 8 {
		return ams.StateInfo{}, fmt.Errorf("ads readstate: short response (%d bytes)", len(resp))
	}

	return ams.StateInfo{
		AdsState:    ads.ADSState(binary.LittleEndian.Uint16(resp[4:6])),
		DeviceState: binary.LittleEndian.Uint16(resp[6:8]),
	}, nil
}

// ReadWrite writes writeData to the device at indexGroup/indexOffset
// and reads the response into readBuf. Returns an error if the response
// is invalid or exceeds the read buffer. Short reads leave the tail untouched.
func (c *Client) ReadWrite(indexGroup, indexOffset uint32, readBuf, writeData []byte) error {
	payload := make([]byte, 16+len(writeData))
	binary.LittleEndian.PutUint32(payload[0:4], indexGroup)
	binary.LittleEndian.PutUint32(payload[4:8], indexOffset)
	binary.LittleEndian.PutUint32(payload[8:12], uint32(len(readBuf)))
	binary.LittleEndian.PutUint32(payload[12:16], uint32(len(writeData)))
	copy(payload[16:], writeData)

	resp, err := c.do("readwrite", ads.CmdReadWrite, payload)
	if err != nil {
		return err
	}

	if err := statusFrom("readwrite", resp); err != nil {
		return err
	}

	// Response body: error code (4 bytes) + data length (4 bytes) + data.
	if len(resp) < 8 {
		return fmt.Errorf("ads readwrite: short response (%d bytes)", len(resp))
	}

	n := int(binary.LittleEndian.Uint32(resp[4:8]))

	if n > len(resp)-8 {
		return fmt.Errorf("ads readwrite: invalid data length %d", n)
	}

	if n > len(readBuf) {
		return fmt.Errorf(
			"ads readwrite: server returned %d bytes, buffer holds %d",
			n, len(readBuf),
		)
	}

	copy(readBuf, resp[8:8+n])

	return nil
}

// StateChangeHandler is invoked with the new device state whenever the
// server pushes a state change. It runs on the client's reader goroutine.
type StateChangeHandler func(info ams.StateInfo)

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
		last ams.StateInfo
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
func parseStateInfo(data []byte) (ams.StateInfo, bool) {
	if len(data) < 4 {
		return ams.StateInfo{}, false
	}
	return ams.StateInfo{
		AdsState:    ads.ADSState(binary.LittleEndian.Uint16(data[0:2])),
		DeviceState: binary.LittleEndian.Uint16(data[2:4]),
	}, true
}
