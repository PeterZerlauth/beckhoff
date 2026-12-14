// Package client implements an ADS client for talking to ADS servers through
// a local AMS router.
//
// The API is modeled after Beckhoff's C# TcAdsClient (TwinCAT.Ads) and
// adapted to idiomatic Go:
//
//   - Connect / ConnectAddress / Close / IsConnected / Address / ClientAddress
//     mirror the C# connection members (Timeout is set via SetTimeout;
//     SetRouterAddress overrides the local router endpoint, the Go analogue
//     of the C# AmsConfiguration loopback settings).
//   - Read / Write / ReadWrite / ReadState / ReadDeviceInfo / WriteControl
//     mirror the C# data access methods. Go returns error instead of throwing,
//     so the C# Try* variants are unnecessary; inspect a *StatusError with
//     errors.As to obtain the ADS error code returned by the server.
//   - ReadAny / WriteAny / ReadAnyString / WriteAnyString mirror the C# "any"
//     access helpers (raw byte and string access without symbol type info);
//     the string helpers take the official length/encoding parameters
//     (StringEncoding: ANSI or UTF-16LE for WSTRING).
//   - Symbol access mirrors the C# name-based API (see symbol.go):
//     SymbolInfoByName / SymbolHandleByName / ReleaseSymbolHandle, the
//     Read*/Write*/ReadWrite* by-name and by-handle helpers, the typed
//     ReadValue / ReadValueAs / ReadValueByName / ReadValueByNameAs family,
//     and cached symbols with a cached value handle via NewSymbol.
//   - AddDeviceNotification / AddDeviceNotificationByName /
//     DeleteDeviceNotification mirror the C# IAdsNotifications methods: the
//     server pushes samples (command 0x0008) on value change or on a cycle,
//     and the handler runs on the client's reader goroutine.
//
// InvokeRpcMethod implements the C# PLC method-call API: the method is
// addressed by the official access path "symbolPath#methodName" and called
// with a Read/Write command on ADSIGRP_SYM_VALBYHND (see the method for the
// marshalling contract).
package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

const (
	// defaultRouterAddress is the local AMS router endpoint that every
	// client dials, unless SetRouterAddress overrides it (e.g. when the
	// router configuration uses a non-default TcpPort).
	defaultRouterAddress = "127.0.0.1:48898"

	// defaultTimeout is the default per-operation timeout.
	defaultTimeout = 5 * time.Second
)

// StateInfo mirrors the C# StateInfo: the ADS state and the device state of
// an ADS server.
type StateInfo struct {
	AdsState    ads.ADSState
	DeviceState uint16
}

// Version describes the version of an ADS server.
type Version struct {
	Major byte
	Minor byte
	Build uint16
}

// DeviceInfo mirrors the C# DeviceInfo: the identification and version
// number of an ADS server.
type DeviceInfo struct {
	Name    string
	Version Version
}

// StatusError is returned when the ADS server responds with a non-zero error
// code. Use errors.As to retrieve the code:
//
//	var se *client.StatusError
//	if errors.As(err, &se) && se.Code == ads.DeviceSymbolNotFound { ... }
type StatusError struct {
	Op   string
	Code ads.ErrorCode
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("ads %s: server error 0x%04X", e.Op, uint32(e.Code))
}

// ErrNotConnected is returned by operations on a client without an
// established router connection.
var ErrNotConnected = errors.New("ads client: not connected")

// Client is a point-to-point ADS connection to a device behind the local AMS
// router, modeled after the C# TcAdsClient. Create instances with NewClient;
// the zero value is not usable.
//
// All methods are safe for concurrent use; requests are serialized on the
// underlying connection. After Connect, a reader goroutine demultiplexes
// incoming frames: device notifications are dispatched to the handlers
// registered via AddDeviceNotification, everything else completes the
// in-flight request.
type Client struct {
	mu sync.Mutex

	conn       net.Conn
	addr       ams.Address
	routerAddr string // overrides defaultRouterAddress when non-empty
	localNetId ams.NetId
	localPort  uint16
	timeout    time.Duration
	invokeID   uint32

	// inflightMu guards the single in-flight request. Requests are
	// serialized on c.mu, so one slot is enough; the reader goroutine
	// routes responses to it.
	inflightMu sync.Mutex
	inflight   *inflightRequest

	// notifMu guards the notification handlers registered by this client,
	// keyed by the handle assigned by the server, and the symbol handles
	// held by by-name subscriptions (notification handle -> symbol handle):
	// official servers tear handle-based notifications down when the symbol
	// handle goes away, so those handles must outlive the registration.
	notifMu   sync.Mutex
	notifs    map[uint32]NotificationHandler
	notifSyms map[uint32]uint32

	// symCacheMu guards symCache, the symbol-name to symbol-handle cache
	// the by-name operations (ReadByName, WriteByName, ...) use to skip the
	// ADSIGRP_SYM_HNDBYNAME resolution round trip: a cached handle turns a
	// name-based read or write into the single ADSIGRP_SYM_VALBYHND request
	// a held handle needs. Entries go stale when the server's symbol table
	// changes; the operations re-resolve and retry once when the server
	// rejects a cached handle (see staleHandleErr).
	symCacheMu sync.Mutex
	symCache   map[string]uint32
}

// inflightRequest describes the request currently awaiting its response.
type inflightRequest struct {
	op       string
	cmd      uint16
	invokeID uint32
	ch       chan responseResult
}

// responseResult is what the reader goroutine delivers for one request.
type responseResult struct {
	body []byte
	err  error
}

// NotificationHandler is invoked whenever the server pushes a device
// notification for the handle it was registered with.
//
// It runs on the client's internal reader goroutine: the handler must not
// call client methods that wait for a response (Read, Write, ...), because
// blocking there would keep responses from being delivered.
//
// Pair notifications by (handle, value), not by arrival order: official
// servers may emit extra or out-of-band samples around registration and
// change detection, and a push can arrive before the response of the write
// that triggered it.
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

// NewClient creates a new, not yet connected ADS client.
//
// Following the official AMS/TCP protocol, the client's AMS source address
// (NetId and port) is assigned by the router during Connect: the client
// registers with UNFIXEDPORT and adopts the address from the router's reply.
// The placeholder NetId set here is replaced once the connection is
// registered.
func NewClient() *Client {
	return &Client{
		localNetId: ams.NetId{127, 0, 0, 1, 1, 1},
		timeout:    defaultTimeout,
		notifs:     make(map[uint32]NotificationHandler),
		notifSyms:  make(map[uint32]uint32),
		symCache:   make(map[string]uint32),
	}
}

// SetTimeout sets the timeout for individual ADS operations (connect, read,
// write, ...). The default is 5 seconds.
func (c *Client) SetTimeout(d time.Duration) {
	c.mu.Lock()
	c.timeout = d
	c.mu.Unlock()
}

// SetRouterAddress overrides the local AMS router endpoint (host:port) this
// client dials. Use it when the router is configured with a non-default
// TcpPort. The default is 127.0.0.1:48898, the standard AMS/TCP router port.
// Must be called before Connect.
func (c *Client) SetRouterAddress(addr string) {
	c.mu.Lock()
	c.routerAddr = addr
	c.mu.Unlock()
}

/* ===================== CONNECTION ===================== */

// Connect establishes a connection to the ADS device at the given NetId and
// port through the local AMS router, mirroring C# Connect(AmsNetId, int).
func (c *Client) Connect(netid string, port uint16) error {
	nid, err := ams.ParseNetId(netid)
	if err != nil {
		return err
	}
	return c.ConnectAddress(ams.Address{NetId: nid, Port: port})
}

// ConnectAddress establishes a connection to the given ADS device address,
// mirroring C# Connect(AmsAddress).
func (c *Client) ConnectAddress(addr ams.Address) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn != nil {
		return errors.New("ads client: already connected")
	}

	routerAddr := c.routerAddr
	if routerAddr == "" {
		routerAddr = defaultRouterAddress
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

	// register() bounded the handshake with a read deadline; clear it so
	// the reader goroutine can block indefinitely. Operation timeouts are
	// enforced by do()'s select, not by connection deadlines.
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Time{})

	c.conn = conn
	c.addr = addr

	// From here on, responses and unsolicited device notifications are
	// read by the reader goroutine; do() routes responses to it.
	go c.readLoop(conn)

	return nil
}

// register performs the official PortConnect handshake. It sends
// [cmd=0x1000][len=2][port (LE16)] with port 0 (UNFIXEDPORT), asking the
// router to assign this client an AMS port, and adopts the source address the
// router replies with in [cmd=0x1000][len=8][netid (6)][port (LE16)]. Like
// real TwinCAT clients, both the NetId and the port are determined by the
// router, not chosen by the client.
func (c *Client) register(conn net.Conn) error {
	var req [8]byte
	binary.LittleEndian.PutUint16(req[0:2], ams.AmsTcpCmdPortConnect)
	binary.LittleEndian.PutUint32(req[2:6], 2)
	binary.LittleEndian.PutUint16(req[6:8], ams.AmsPortUnfixed)

	deadline := time.Now().Add(c.timeout)
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if _, err := conn.Write(req[:]); err != nil {
		return fmt.Errorf("ads client: register: %w", err)
	}

	var res [14]byte
	if err := conn.SetReadDeadline(deadline); err != nil {
		return fmt.Errorf("ads client: register response: %w", err)
	}
	if _, err := io.ReadFull(conn, res[:]); err != nil {
		return fmt.Errorf("ads client: register response: %w", err)
	}
	if got := binary.LittleEndian.Uint16(res[0:2]); got != ams.AmsTcpCmdPortConnect {
		return fmt.Errorf("ads client: invalid register response (command 0x%04X)", got)
	}

	// Adopt the router-assigned source NetId and port.
	copy(c.localNetId[:], res[6:12])
	c.localPort = binary.LittleEndian.Uint16(res[12:14])

	return nil
}

// Close closes the router connection, mirroring C# Close/Dispose. The client
// can be reconnected afterwards with Connect. Close first releases the AMS
// port with the router (official PortClose), then waits for in-flight
// operations to finish (bounded by the operation timeout).
func (c *Client) Close() error {
	c.mu.Lock()

	if c.conn == nil {
		c.mu.Unlock()
		return nil
	}

	conn := c.conn
	c.conn = nil
	c.mu.Unlock()

	// Release the AMS port with the router. Best-effort: if this fails the
	// route is still cleaned up when the connection drops.
	c.sendPortClose(conn)

	err := conn.Close()

	// Notifications belong to this connection: the server drops them when
	// this client's route disappears, and no samples can arrive anymore.
	// The same goes for the symbol handles held by by-name subscriptions.
	c.notifMu.Lock()
	c.notifs = make(map[uint32]NotificationHandler)
	c.notifSyms = make(map[uint32]uint32)
	c.notifMu.Unlock()

	return err
}

// sendPortClose sends an official PortClose ([cmd=0x0001][len=2][port]) to
// deregister this client's AMS port from the router.
func (c *Client) sendPortClose(conn net.Conn) {
	var req [8]byte
	binary.LittleEndian.PutUint16(req[0:2], ams.AmsTcpCmdPortClose)
	binary.LittleEndian.PutUint32(req[2:6], 2)
	binary.LittleEndian.PutUint16(req[6:8], c.localPort)

	_ = conn.SetWriteDeadline(time.Now().Add(c.timeout))
	_, _ = conn.Write(req[:])
}

// IsConnected reports whether the client currently holds a router connection.
// Like the C# property it does not indicate whether the target port is
// available; use ReadState for that.
func (c *Client) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// Address returns the address of the connected ADS device (target side).
func (c *Client) Address() ams.Address {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.addr
}

// ClientAddress returns the client's own AMS address (source side).
func (c *Client) ClientAddress() ams.Address {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ams.Address{NetId: c.localNetId, Port: c.localPort}
}

/* ===================== DATA ACCESS ===================== */

// Read reads len(buf) bytes from the device at indexGroup/indexOffset into
// buf, mirroring C# Read(UInt32, UInt32, Byte, Int32, Int32).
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

	// Response body: err(4) + length(4) + data.
	n, err := dataFrom("read", resp, len(buf))
	if err != nil {
		return err
	}
	copy(buf, resp[8:8+n])
	return nil
}

// Write writes data to the device at indexGroup/indexOffset, mirroring C#
// Write(UInt32, UInt32, Byte, Int32, Int32).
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

// ReadWrite writes writeData to the device at indexGroup/indexOffset and
// reads the response into readBuf, mirroring C# ReadWrite(UInt32, UInt32,
// Byte, Int32, Int32, Byte, Int32, Int32).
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

	n, err := dataFrom("readwrite", resp, len(readBuf))
	if err != nil {
		return err
	}
	copy(readBuf, resp[8:8+n])
	return nil
}

/* ===================== STATE & DEVICE INFO ===================== */

// ReadState reads the ADS state and the device state from the server,
// mirroring C# ReadState.
func (c *Client) ReadState() (StateInfo, error) {
	resp, err := c.do("readstate", ads.CmdReadState, nil)
	if err != nil {
		return StateInfo{}, err
	}
	if err := statusFrom("readstate", resp); err != nil {
		return StateInfo{}, err
	}

	// Response body: err(4) + adsState(2) + deviceState(2).
	if len(resp) < 8 {
		return StateInfo{}, fmt.Errorf("ads readstate: short response (%d bytes)", len(resp))
	}

	return StateInfo{
		AdsState:    ads.ADSState(binary.LittleEndian.Uint16(resp[4:6])),
		DeviceState: binary.LittleEndian.Uint16(resp[6:8]),
	}, nil
}

// ReadDeviceInfo reads the identification and version number of the server,
// mirroring C# ReadDeviceInfo.
func (c *Client) ReadDeviceInfo() (DeviceInfo, error) {
	resp, err := c.do("readdeviceinfo", ads.CmdReadDeviceInfo, nil)
	if err != nil {
		return DeviceInfo{}, err
	}
	if err := statusFrom("readdeviceinfo", resp); err != nil {
		return DeviceInfo{}, err
	}

	// Response body: err(4) + major(1) + minor(1) + build(2) + name(16).
	if len(resp) < 8 {
		return DeviceInfo{}, fmt.Errorf("ads readdeviceinfo: short response (%d bytes)", len(resp))
	}

	info := DeviceInfo{
		Version: Version{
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

// WriteControl changes the ADS state and the device state of the server,
// mirroring C# WriteControl(StateInfo). The official request layout is
// adsState (2) + deviceState (2) + data length (4) + data; no device-specific
// data is sent here, so the length is zero.
func (c *Client) WriteControl(state StateInfo) error {
	payload := make([]byte, 8)
	binary.LittleEndian.PutUint16(payload[0:2], uint16(state.AdsState))
	binary.LittleEndian.PutUint16(payload[2:4], state.DeviceState)
	binary.LittleEndian.PutUint32(payload[4:8], 0)

	resp, err := c.do("writecontrol", ads.CmdWriteControl, payload)
	if err != nil {
		return err
	}
	return statusFrom("writecontrol", resp)
}

/* ===================== ANY ACCESS HELPERS ===================== */

// ReadAny reads size bytes from the device at indexGroup/indexOffset into a
// new buffer, mirroring C# ReadAny(UInt32, UInt32, Type) without type
// conversion.
func (c *Client) ReadAny(indexGroup, indexOffset uint32, size int) ([]byte, error) {
	buf := make([]byte, size)
	if err := c.Read(indexGroup, indexOffset, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// WriteAny writes data to the device at indexGroup/indexOffset, mirroring
// C# WriteAny(UInt32, UInt32, Object) for raw byte data.
func (c *Client) WriteAny(indexGroup, indexOffset uint32, data []byte) error {
	return c.Write(indexGroup, indexOffset, data)
}

// StringEncoding selects the wire encoding of the any-string helpers,
// mirroring the Encoding parameter of the official C# WriteAnyString /
// ReadAnyString.
type StringEncoding int

const (
	// EncodingAnsi writes and reads single-byte characters — the official
	// DefaultValueEncoding is the system ANSI code page, and for ASCII that
	// is the raw bytes. This is the encoding of STRING(n) symbols.
	EncodingAnsi StringEncoding = iota

	// EncodingUnicode is UTF-16LE with a NUL code unit terminator — the
	// wire format of WSTRING(n) symbols. A WSTRING(n) symbol carries
	// 2*n+2 bytes on the wire (n UTF-16 code units plus the terminator
	// code unit): WSTRING(80) is 162 bytes.
	EncodingUnicode
)

// ReadAnyString reads size bytes from the device at indexGroup/indexOffset
// and returns them as a string, mirroring C# ReadAnyString(UInt32, UInt32,
// Int32, Encoding). EncodingAnsi trims trailing NUL padding; EncodingUnicode
// decodes UTF-16LE terminated at the first NUL code unit (WSTRING).
func (c *Client) ReadAnyString(indexGroup, indexOffset uint32, size int, encoding StringEncoding) (string, error) {
	buf, err := c.ReadAny(indexGroup, indexOffset, size)
	if err != nil {
		return "", err
	}
	switch encoding {
	case EncodingAnsi:
		return strings.TrimRight(string(buf), "\x00"), nil
	case EncodingUnicode:
		return symbol.DecodeWString(buf), nil
	default:
		return "", fmt.Errorf("ads readanystring: unknown encoding %d", encoding)
	}
}

// WriteAnyString writes value to the device at indexGroup/indexOffset,
// mirroring C# WriteAnyString(UInt32, UInt32, String, Int32, Encoding):
// value is truncated to length characters — the PLC character count, the
// number a WSTRING(n) is declared with (write WSTRING(80) with length 80,
// even though its wire size is 162 bytes) — and written as those characters
// plus a NUL terminator, without padding up to the full symbol size.
// EncodingAnsi writes the truncated value plus a NUL byte; EncodingUnicode
// writes UTF-16LE plus a NUL code unit (truncation never splits a surrogate
// pair). For raw, unencoded writes use WriteAny.
func (c *Client) WriteAnyString(indexGroup, indexOffset uint32, value string, length int, encoding StringEncoding) error {
	if length < 0 {
		return fmt.Errorf("ads writestringany: negative length %d", length)
	}

	var data []byte
	var err error
	switch encoding {
	case EncodingAnsi:
		// length characters plus the NUL terminator byte.
		data, err = symbol.EncodeString(ads.DtString, value, uint32(length)+1)
	case EncodingUnicode:
		// length UTF-16 code units plus the NUL terminator code unit:
		// 2*length+2 wire bytes, the WSTRING(n) convention.
		data, err = symbol.EncodeWString(value, uint32(length)*2+2)
	default:
		return fmt.Errorf("ads writestringany: unknown encoding %d", encoding)
	}
	if err != nil {
		return err
	}
	return c.Write(indexGroup, indexOffset, data)
}

/* ===================== DEVICE NOTIFICATIONS ===================== */

// AddDeviceNotification registers a device notification on the connected
// device by index group/offset, mirroring the C# AddDeviceNotification
// (indexGroup, indexOffset, ...) overload. To register by symbol name, use
// AddDeviceNotificationByName.
//
// The server pushes samples with command 0x0008 whenever the monitored data
// changes (ads.AdsTransServerOnCha, checked after every successful write to
// it) or every cycleTime (ads.AdsTransServerCycle). maxDelay and cycleTime
// are sent as 100-nanosecond ticks on the wire (the official resolution);
// values below 100ns are sent as 0.
//
// Returns the notification handle assigned by the server; pass it to
// DeleteDeviceNotification to stop the stream. handler runs on the client's
// reader goroutine and must not block on client calls that await responses.
func (c *Client) AddDeviceNotification(indexGroup, indexOffset uint32, length uint32, mode ads.AdsTransMode, maxDelay, cycleTime time.Duration, handler NotificationHandler) (uint32, error) {
	if handler == nil {
		return 0, errors.New("ads client: add device notification: nil handler")
	}
	if length == 0 {
		return 0, errors.New("ads client: add device notification: zero length")
	}

	// Official request layout: index group (4) + index offset (4) + length
	// (4) + transmission mode (4) + max delay (4) + cycle time (4) +
	// 16 reserved bytes (zero). Max delay and cycle time are 100-nanosecond
	// ticks on the wire (the official client sends ms * 10000).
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
	c.notifs[handle] = handler
	c.notifMu.Unlock()

	return handle, nil
}

// DeleteDeviceNotification removes a notification registered with
// AddDeviceNotification, mirroring C# DeleteDeviceNotification. The request
// carries the notification handle; the server stops pushing samples and
// frees the handle.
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
	symHandle, heldSym := c.notifSyms[handle]
	delete(c.notifSyms, handle)
	c.notifMu.Unlock()

	if heldSym {
		// By-name subscriptions hold a symbol handle (the official
		// handle-based flow); release it now that the notification is gone.
		// Best effort: the deletion itself already succeeded, and the
		// server drops the handle with the connection anyway.
		_ = c.ReleaseSymbolHandle(symHandle)
	}

	return nil
}

// dispatchNotification parses and dispatches one pushed device notification
// (command 0x0008). It understands both notification wire formats:
//
//   - the classic AdsNotificationHeader format — [handle][FILETIME][cbSample]
//     [data], one sample per packet — pushed by older versions of this
//     library, kept as the Go-to-Go compatibility path;
//   - the official TwinCAT 3 AdsNotificationStream stamp format — see
//     ads.ParseNotificationStream — pushed by the TwinCAT runtime and the
//     official C# client, and by current servers of this library.
//
// The classic parse runs first and cannot be confused with the stamp format:
// the classic sample-size field lands on the high half of a stream FILETIME
// (tens of millions of bytes), so it never fits in the payload and the
// official format is parsed instead.
//
// Notifications for unknown handles (e.g. deleted, or registered by another
// client on the same connection) are dropped; malformed payloads are ignored.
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

// deliverNotification looks up the handler registered for a notification
// handle and dispatches one sample on it (as a copy of data); unknown handles
// are dropped without a panic.
func (c *Client) deliverNotification(handle uint32, filetime uint64, data []byte) {
	c.notifMu.Lock()
	handler := c.notifs[handle]
	c.notifMu.Unlock()

	if handler != nil {
		sample := make([]byte, len(data))
		copy(sample, data)
		handler(DeviceNotification{
			Handle:    handle,
			Timestamp: filetimeToTime(filetime),
			Data:      sample,
		})
	}
}

// durationToMS converts d to the wire's millisecond resolution, clamped to
// the uint32 range.
func durationToMS(d time.Duration) uint32 {
	if d <= 0 {
		return 0
	}
	const maxMS = uint64(^uint32(0))
	if ms := uint64(d.Milliseconds()); ms <= maxMS {
		return uint32(ms)
	}
	return ^uint32(0)
}

// durationTo100ns converts d to the official wire resolution of the
// AddDeviceNotification max-delay/cycle-time fields: 100-nanosecond ticks
// (the official client marshals its millisecond settings as value * 10000),
// clamped to the uint32 range.
func durationTo100ns(d time.Duration) uint32 {
	if d <= 0 {
		return 0
	}
	const maxTicks = uint64(^uint32(0))
	if ticks := uint64(d.Nanoseconds()) / 100; ticks <= maxTicks {
		return uint32(ticks)
	}
	return ^uint32(0)
}

// filetimeToTime converts a Windows FILETIME (100-nanosecond intervals since
// 1601-01-01 UTC, the AdsNotificationHeader timestamp format) to a
// time.Time.
func filetimeToTime(ft uint64) time.Time {
	const windowsToUnix = 116444736000000000 // 100ns ticks between 1601 and 1970
	return time.Unix(0, int64(ft-windowsToUnix)*100)
}

/* ===================== TRANSPORT ===================== */

// do sends one AMS command and returns the response payload (everything
// after the 32-byte AMS header). Requests are serialized on the connection:
// the request frame is written and the response is awaited on the channel
// the reader goroutine (readLoop) delivers it to, bounded by the operation
// timeout.
func (c *Client) do(op string, cmd uint16, payload []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn == nil {
		return nil, ErrNotConnected
	}

	c.invokeID++
	invokeID := c.invokeID

	h := &ams.Header{
		TargetNetId: c.addr.NetId,
		TargetPort:  c.addr.Port,
		SourceNetId: c.localNetId,
		SourcePort:  c.localPort,
		CommandID:   cmd,
		StateFlags:  ams.AmsStateRequest,
		DataLength:  uint32(len(payload)),
		InvokeID:    invokeID,
	}

	// Wire frame: [6-byte TCP header][32-byte AMS header][payload], where
	// the TCP header carries the AMS data command word and the LE32 length
	// of everything that follows. Pooled buffer, header written straight
	// into it; recycled once the write is done — conn.Write consumes it
	// synchronously. The command word is written explicitly: pooled
	// buffers carry previous contents.
	frame := ams.GetBuffer(ams.TcpHeaderSize + ams.HeaderSize + len(payload))
	binary.LittleEndian.PutUint16(frame[0:2], ams.AmsTcpCmdPacket)
	binary.LittleEndian.PutUint32(frame[2:6], uint32(ams.HeaderSize+len(payload)))
	h.EncodeTo(frame[ams.TcpHeaderSize:])
	copy(frame[ams.TcpHeaderSize+ams.HeaderSize:], payload)

	// Register the in-flight request before writing, so a fast response
	// can never be missed by the reader.
	inf := &inflightRequest{
		op:       op,
		cmd:      cmd,
		invokeID: invokeID,
		ch:       make(chan responseResult, 1),
	}
	c.inflightMu.Lock()
	c.inflight = inf
	c.inflightMu.Unlock()

	if err := c.conn.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
		ams.PutBuffer(frame)
		c.clearInflight(inf)
		return nil, err
	}
	_, writeErr := c.conn.Write(frame)
	ams.PutBuffer(frame) // the write consumed the frame; recycle it
	if writeErr != nil {
		c.clearInflight(inf)
		return nil, fmt.Errorf("ads %s: write: %w", op, writeErr)
	}

	// NewTimer + Stop instead of time.After: a fresh timer per request would
	// otherwise pile up in the runtime heap until it fires.
	timer := time.NewTimer(c.timeout)
	defer timer.Stop()
	select {
	case res := <-inf.ch:
		return res.body, res.err
	case <-timer.C:
		c.clearInflight(inf)
		return nil, fmt.Errorf("ads %s: read: %w", op, errTimeout)
	}
}

// errTimeout is reported when no response arrives within the operation
// timeout.
var errTimeout = errors.New("timeout waiting for response")

// readLoop reads frames from the router connection for as long as it is
// open and demultiplexes them: device notifications (command 0x0008) are
// dispatched to the registered handlers, everything else completes the
// in-flight request. On connection loss the in-flight request is failed so
// callers do not hang until their timeout.
func (c *Client) readLoop(conn net.Conn) {
	defer c.failInflight(func(op string, err error) error {
		return fmt.Errorf("ads %s: read: %w", op, err)
	})

	for {
		var tcp [ams.TcpHeaderSize]byte
		if _, err := io.ReadFull(conn, tcp[:]); err != nil {
			c.failInflight(func(op string, cause error) error {
				return fmt.Errorf("ads %s: read: %w", op, err)
			})
			return
		}

		length := binary.LittleEndian.Uint32(tcp[2:6])
		if length > ams.MaxPacketSize {
			c.failInflight(func(op string, _ error) error {
				return fmt.Errorf("ads %s: response too large: %d bytes", op, length)
			})
			return
		}

		// Read the body for every frame, including short ones: router note
		// frames (command 0x1001) are shorter than an AMS header, and
		// skipping their body would desynchronise the stream — the next
		// header read would consume note payload bytes.
		buf := make([]byte, length)
		if _, err := io.ReadFull(conn, buf); err != nil {
			c.failInflight(func(op string, cause error) error {
				return fmt.Errorf("ads %s: read payload: %w", op, err)
			})
			return
		}

		if length < ams.HeaderSize {
			continue // too short for an AMS header (a router note): discard
		}

		// Stack header: deliverResponse only reads fields to validate the
		// response, so the header never escapes to the heap.
		var h ams.Header
		if err := ams.DecodeInto(buf[:ams.HeaderSize], &h); err != nil {
			continue // undecodable frame: ignore and keep reading
		}

		if h.CommandID == ads.CmdNotification {
			c.dispatchNotification(buf[ams.HeaderSize:])
			continue
		}

		c.deliverResponse(&h, buf[ams.HeaderSize:])
	}
}

// deliverResponse validates one response frame against the in-flight request
// and hands it over. Validation errors keep the historical readResponse
// messages ("ams error", "unexpected command", "invoke id mismatch").
func (c *Client) deliverResponse(h *ams.Header, body []byte) {
	c.inflightMu.Lock()
	inf := c.inflight
	if inf != nil {
		c.inflight = nil
	}
	c.inflightMu.Unlock()

	if inf == nil {
		return // stray or late response: nothing is waiting
	}

	var res responseResult
	switch {
	case h.ErrorCode != 0:
		res.err = fmt.Errorf("ads %s: ams error 0x%08X", inf.op, h.ErrorCode)
	case h.CommandID != inf.cmd:
		res.err = fmt.Errorf("ads %s: unexpected command 0x%04X (want 0x%04X)", inf.op, h.CommandID, inf.cmd)
	case h.InvokeID != inf.invokeID:
		res.err = fmt.Errorf("ads %s: invoke id mismatch (got %d, want %d)", inf.op, h.InvokeID, inf.invokeID)
	default:
		res.body = body
	}

	select {
	case inf.ch <- res:
	default: // buffered(1): a result was already delivered
	}
}

// failInflight fails the in-flight request (if any) with the error built by
// errFn, e.g. because the connection broke mid-read.
func (c *Client) failInflight(errFn func(op string, cause error) error) {
	c.inflightMu.Lock()
	inf := c.inflight
	c.inflight = nil
	c.inflightMu.Unlock()

	if inf == nil {
		return
	}
	select {
	case inf.ch <- responseResult{err: errFn(inf.op, nil)}:
	default:
	}
}

// clearInflight removes inf as the in-flight request, unless it was already
// replaced or consumed (e.g. by a timeout that the reader beat).
func (c *Client) clearInflight(inf *inflightRequest) {
	c.inflightMu.Lock()
	if c.inflight == inf {
		c.inflight = nil
	}
	c.inflightMu.Unlock()
}

/* ===================== RESPONSE HELPERS ===================== */

// statusFrom checks the leading 4-byte error code of a response body.
func statusFrom(op string, body []byte) error {
	if len(body) < 4 {
		return fmt.Errorf("ads %s: short response (%d bytes)", op, len(body))
	}
	if code := ads.ErrorCode(binary.LittleEndian.Uint32(body[0:4])); code != ads.NoError {
		return &StatusError{Op: op, Code: code}
	}
	return nil
}

// dataFrom validates the length field of a read-style response body and
// returns the number of data bytes available.
func dataFrom(op string, body []byte, bufLen int) (int, error) {
	if len(body) < 8 {
		return 0, fmt.Errorf("ads %s: short response (%d bytes)", op, len(body))
	}
	n := int(binary.LittleEndian.Uint32(body[4:8]))
	if n < 0 || n > len(body)-8 {
		return 0, fmt.Errorf("ads %s: invalid data length %d", op, n)
	}
	if n > bufLen {
		return 0, fmt.Errorf("ads %s: server returned %d bytes, buffer holds %d", op, n, bufLen)
	}
	return n, nil
}
