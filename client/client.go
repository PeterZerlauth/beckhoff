// Package client implements an ADS client for talking to ADS servers through
// a local AMS router. The API mirrors Beckhoff's C# TcAdsClient (TwinCAT.Ads),
// with Go errors instead of exceptions: inspect a *StatusError with errors.As
// to obtain the ADS error code returned by the server. Symbol access is in
// symbol.go, device notifications and PLC method calls (InvokeRpcMethod) here.
package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/allocator"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

const (
	// defaultRouterAddress is the standard AMS/TCP router endpoint.
	defaultRouterAddress = "127.0.0.1:48898"

	defaultTimeout = 5 * time.Second
)

// StateInfo is the ADS state and the device state of an ADS server.
type StateInfo struct {
	AdsState    ads.ADSState
	DeviceState uint16
}

// Version is the version of an ADS server.
type Version struct {
	Major byte
	Minor byte
	Build uint16
}

// DeviceInfo is the identification and version number of an ADS server.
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
// router, modeled after the C# TcAdsClient. Create instances with NewClient.
// All methods are safe for concurrent use; requests are serialized on the
// underlying connection.
type Client struct {
	mu sync.Mutex

	conn       net.Conn
	addr       ams.Address
	routerAddr string // overrides defaultRouterAddress when non-empty
	localNetId ams.NetId
	localPort  uint16
	timeout    time.Duration
	invokeID   uint32

	// accessCaps holds the access-capability gates (see
	// AccessCapabilities); guarded by mu.
	accessCaps AccessCapabilities

	// cachedSymbols and cachedDataTypes hold the results of the last
	// UploadSymbols/UploadDataTypes call (the symbol-loader pattern):
	// Symbols()/DataTypes() return them without another round trip.
	// typeRegistry indexes cachedDataTypes for the typed-value codec
	// (ReadValue/WriteValue). Guarded by mu.
	cachedSymbols   []SymbolInfo
	cachedDataTypes []*symbol.DataTypeEntry
	typeRegistry    *symbol.TypeRegistry

	// inflightMu guards the single in-flight request; the reader goroutine
	// routes responses to it.
	inflightMu sync.Mutex
	inflight   *inflightRequest

	// notifMu guards the notification registrations, keyed by the
	// server-assigned handle, and the symbol handles held by by-name
	// subscriptions (notification handle -> symbol handle): official servers
	// tear handle-based notifications down when the symbol handle goes away.
	// The registration records outlive Close so Resurrect can re-apply them.
	notifMu      sync.Mutex
	notifs       map[uint32]*notification
	notifSymbols map[uint32]uint32

	// symbolCacheMu guards the symbol-name to symbol-handle cache the by-name
	// operations use to skip the HNDBYNAME round trip. Entries go stale when
	// the server's symbol table changes; the operations re-resolve and retry
	// once when the server rejects a cached handle.
	symbolCacheMu sync.Mutex
	symbolCache   map[string]uint32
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

// NewClient creates a new, not yet connected ADS client.
func NewClient() *Client {
	return &Client{
		localNetId:   ams.NetId{127, 0, 0, 1, 1, 1},
		timeout:      defaultTimeout,
		accessCaps:   AccessDefault,
		notifs:       make(map[uint32]*notification),
		notifSymbols: make(map[uint32]uint32),
		symbolCache:  make(map[string]uint32),
	}
}

// SetTimeout sets the timeout for individual ADS operations. The default is
// 5 seconds.
func (c *Client) SetTimeout(d time.Duration) {
	c.mu.Lock()
	c.timeout = d
	c.mu.Unlock()
}

// SetRouterAddress overrides the local AMS router endpoint (host:port) this
// client dials; default 127.0.0.1:48898. Must be called before Connect.
func (c *Client) SetRouterAddress(addr string) {
	c.mu.Lock()
	c.routerAddr = addr
	c.mu.Unlock()
}

/* ===================== CONNECTION ===================== */

// Connect establishes a connection to the ADS device at the given NetId and
// port through the local AMS router.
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

	// Clear the handshake read deadlines: operation timeouts are enforced
	// by do()'s select, not by connection deadlines.
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Time{})

	c.conn = conn
	c.addr = addr

	go c.readLoop(conn)

	return nil
}

// register performs the official PortConnect handshake: [cmd=0x1000][len=2]
// [port (LE16)] with port 0 (UNFIXEDPORT) in, and the router-assigned source
// address [cmd=0x1000][len=8][netid (6)][port (LE16)] out.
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

// Close closes the router connection; the client can reconnect afterwards.
// Close first releases the AMS port with the router (official PortClose),
// then closes the connection.
func (c *Client) Close() error {
	c.mu.Lock()

	if c.conn == nil {
		c.mu.Unlock()
		return nil
	}

	conn := c.conn
	c.conn = nil
	c.mu.Unlock()

	// Release the AMS port with the router; best-effort — a failed release
	// is cleaned up when the connection drops.
	c.sendPortClose(conn)

	err := conn.Close()

	// The server drops the notifications when this client's route
	// disappears, and no samples can arrive without a connection. The
	// registration records themselves survive so Resurrect can re-apply
	// them after a reconnect; the symbol handles held by by-name
	// subscriptions died with the route and are dropped.
	c.notifMu.Lock()
	c.notifSymbols = make(map[uint32]uint32)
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

// markDisconnected drops conn as the client's connection when the reader
// loop dies on it (link loss): IsConnected then reports false and
// ConnectAddress/Resurrect can establish a fresh connection. A connection
// that was already replaced (a newer Connect) is left alone.
func (c *Client) markDisconnected(conn net.Conn) {
	c.mu.Lock()
	if c.conn == conn {
		c.conn = nil
	}
	c.mu.Unlock()
}

// Resurrect re-establishes the connection after a link loss and re-applies
// every active notification registration. Servers drop notifications when a
// route disappears, so the old server-assigned handles are invalid:
// Resurrect re-registers each subscription and returns the mapping from old
// to new handles — pass the new ones to DeleteDeviceNotification.
//
// If the client is disconnected, Resurrect re-dials the address of the last
// successful Connect. Symbol-handle caches are dropped; by-name operations
// re-resolve on next use. Calling Resurrect on a healthy connection
// re-registers the subscriptions a second time — it is meant for recovery
// after a link loss or a server restart, not as a refresh.
//
// Every registration is re-applied even if one fails; the first error is
// returned after the attempt, and the successfully re-registered handles are
// in the mapping.
func (c *Client) Resurrect() (map[uint32]uint32, error) {
	c.mu.Lock()
	connected := c.conn != nil
	addr := c.addr
	c.mu.Unlock()

	if !connected {
		if addr == (ams.Address{}) {
			return nil, errors.New("ads client: resurrect: not connected and no address to reconnect to")
		}
		if err := c.ConnectAddress(addr); err != nil {
			return nil, fmt.Errorf("ads client: resurrect: reconnect: %w", err)
		}
	}

	// Snapshot the registrations (copies: a concurrent Resurrect must not
	// observe half-updated records) and reset the live maps — the old
	// handles are dead even if a re-registration fails.
	c.notifMu.Lock()
	regs := make([]*notification, 0, len(c.notifs))
	for h, n := range c.notifs {
		cp := *n
		cp.old = h
		regs = append(regs, &cp)
	}
	c.notifs = make(map[uint32]*notification)
	c.notifSymbols = make(map[uint32]uint32)
	c.notifMu.Unlock()

	// Symbol handles died with the route; by-name operations re-resolve.
	c.symbolCacheMu.Lock()
	c.symbolCache = make(map[string]uint32)
	c.symbolCacheMu.Unlock()

	mapping := make(map[uint32]uint32, len(regs))
	var firstErr error
	for _, n := range regs {
		newH, err := c.reRegister(n)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("ads resurrect: %w", err)
			}
			continue
		}
		mapping[n.old] = newH
	}
	return mapping, firstErr
}

// reRegister re-applies one recorded notification registration and returns
// the fresh server-assigned handle.
func (c *Client) reRegister(n *notification) (uint32, error) {
	if n.symbolName == "" {
		return c.AddDeviceNotification(n.indexGroup, n.indexOffset, n.length,
			n.mode, n.maxDelay, n.cycleTime, n.handler)
	}

	// Value registrations re-resolve the symbol handle by name.
	symbolHandle, err := c.SymbolHandleByName(n.symbolName)
	if err != nil {
		return 0, err
	}
	h, err := c.AddDeviceNotification(uint32(ads.IndexGroupSymbolValueByHandle), symbolHandle,
		n.length, n.mode, n.maxDelay, n.cycleTime, n.handler)
	if err != nil {
		// The subscription did not take: release the symbol handle.
		_ = c.ReleaseSymbolHandle(symbolHandle)
		return 0, err
	}

	c.notifMu.Lock()
	c.notifSymbols[h] = symbolHandle
	if rec, ok := c.notifs[h]; ok {
		rec.symbolName = n.symbolName // keep the name for a later Resurrect
	}
	c.notifMu.Unlock()
	return h, nil
}

// IsConnected reports whether the client currently holds a router connection.
// It does not indicate whether the target port is available; use ReadState
// for that.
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

// Read reads len(buf) bytes from the device at indexGroup/indexOffset.
func (c *Client) Read(indexGroup, indexOffset uint32, buf []byte) error {
	_, err := c.readInto(indexGroup, indexOffset, buf)
	return err
}

// readInto reads indexGroup/indexOffset into buf and returns the number of
// data bytes the response carried; buf is filled with the response, short
// reads leave the tail untouched.
func (c *Client) readInto(indexGroup, indexOffset uint32, buf []byte) (int, error) {
	payload := make([]byte, 12)
	binary.LittleEndian.PutUint32(payload[0:4], indexGroup)
	binary.LittleEndian.PutUint32(payload[4:8], indexOffset)
	binary.LittleEndian.PutUint32(payload[8:12], uint32(len(buf)))

	resp, err := c.do("read", ads.CmdRead, payload)
	if err != nil {
		return 0, err
	}
	if err := statusFrom("read", resp); err != nil {
		return 0, err
	}

	// Response body: err(4) + length(4) + data.
	n, err := dataFrom("read", resp, len(buf))
	if err != nil {
		return 0, err
	}
	copy(buf, resp[8:8+n])
	return n, nil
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

// ReadWrite writes writeData to the device at indexGroup/indexOffset and
// reads the response into readBuf.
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

// ReadState reads the ADS state and the device state from the server.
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

// ReadDeviceInfo reads the identification and version number of the server.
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

// WriteControl changes the ADS state and the device state of the server. No
// device-specific data is sent, so the length is zero.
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

// ReadAny reads size bytes from the device at indexGroup/indexOffset.
func (c *Client) ReadAny(indexGroup, indexOffset uint32, size int) ([]byte, error) {
	buf := make([]byte, size)
	if err := c.Read(indexGroup, indexOffset, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// WriteAny writes data to the device at indexGroup/indexOffset.
func (c *Client) WriteAny(indexGroup, indexOffset uint32, data []byte) error {
	return c.Write(indexGroup, indexOffset, data)
}

// StringEncoding selects the wire encoding of the any-string helpers.
type StringEncoding int

const (
	// EncodingAnsi writes and reads single-byte characters; the encoding of
	// STRING(n) symbols.
	EncodingAnsi StringEncoding = iota

	// EncodingUnicode is UTF-16LE with a NUL code unit terminator; the wire
	// format of WSTRING(n) symbols. WSTRING(n) carries 2*n+2 bytes on the
	// wire: WSTRING(80) is 162 bytes.
	EncodingUnicode
)

// ReadAnyString reads size bytes from the device at indexGroup/indexOffset
// and returns them as a string. EncodingAnsi trims trailing NUL padding;
// EncodingUnicode decodes UTF-16LE terminated at the first NUL code unit.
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

// WriteAnyString writes value to the device at indexGroup/indexOffset.
// value is truncated to length characters — the PLC character count, the
// number a WSTRING(n) is declared with — and written as those characters
// plus a NUL terminator, without padding to the full symbol size.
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
		// length UTF-16 code units plus the NUL terminator code unit.
		data, err = symbol.EncodeWString(value, uint32(length)*2+2)
	default:
		return fmt.Errorf("ads writestringany: unknown encoding %d", encoding)
	}
	if err != nil {
		return err
	}
	return c.Write(indexGroup, indexOffset, data)
}

/* ===================== CODESYS TYPE READS ===================== */

// ReadUSINT reads a single byte (CODESYS USINT) from the given address.
func (c *Client) ReadUSINT(indexGroup, indexOffset uint32) (uint8, error) {
	var buf [1]byte
	if err := c.Read(indexGroup, indexOffset, buf[:]); err != nil {
		return 0, err
	}
	return buf[0], nil
}

// ReadUINT reads a 16-bit unsigned integer (CODESYS UINT) from the given
// address.
func (c *Client) ReadUINT(indexGroup, indexOffset uint32) (uint16, error) {
	var buf [2]byte
	if err := c.Read(indexGroup, indexOffset, buf[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint16(buf[:]), nil
}

// ReadUDINT reads a 32-bit unsigned integer (CODESYS UDINT) from the given
// address.
func (c *Client) ReadUDINT(indexGroup, indexOffset uint32) (uint32, error) {
	var buf [4]byte
	if err := c.Read(indexGroup, indexOffset, buf[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(buf[:]), nil
}

// ReadULINT reads a 64-bit unsigned integer (CODESYS ULINT) from the given
// address.
func (c *Client) ReadULINT(indexGroup, indexOffset uint32) (uint64, error) {
	var buf [8]byte
	if err := c.Read(indexGroup, indexOffset, buf[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(buf[:]), nil
}

// ReadREAL reads a 32-bit IEEE-754 float (CODESYS REAL) from the given
// address.
func (c *Client) ReadREAL(indexGroup, indexOffset uint32) (float32, error) {
	var buf [4]byte
	if err := c.Read(indexGroup, indexOffset, buf[:]); err != nil {
		return 0, err
	}
	return math.Float32frombits(binary.LittleEndian.Uint32(buf[:])), nil
}

// ReadLREAL reads a 64-bit IEEE-754 float (CODESYS LREAL) from the given
// address.
func (c *Client) ReadLREAL(indexGroup, indexOffset uint32) (float64, error) {
	var buf [8]byte
	if err := c.Read(indexGroup, indexOffset, buf[:]); err != nil {
		return 0, err
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(buf[:])), nil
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

// durationToMS converts d to milliseconds, clamped to the uint32 range.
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

// durationTo100ns converts d to 100ns ticks, the wire resolution of the
// AddDeviceNotification delay fields, clamped to the uint32 range.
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

// filetimeToTime converts a Windows FILETIME (100ns ticks since 1601-01-01
// UTC) to a time.Time.
func filetimeToTime(ft uint64) time.Time {
	const windowsToUnix = 116444736000000000 // 100ns ticks between 1601 and 1970
	return time.Unix(0, int64(ft-windowsToUnix)*100)
}

/* ===================== TRANSPORT ===================== */

// do sends one AMS command and returns the response payload (everything
// after the 32-byte AMS header), bounded by the operation timeout.
//
// c.mu is held for the whole call, so requests are serialized on the
// connection and one in-flight slot is enough.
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

	// Wire frame: [6-byte TCP header][32-byte AMS header][payload]. Pooled
	// buffer; the command word is written explicitly because pooled buffers
	// carry previous contents.
	frame := allocator.Default.Allocate(ams.TcpHeaderSize + ams.HeaderSize + len(payload))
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
		allocator.Default.Free(frame)
		c.clearInflight(inf)
		return nil, err
	}
	_, writeErr := c.conn.Write(frame)
	allocator.Default.Free(frame) // the write consumed the frame; recycle it
	if writeErr != nil {
		c.clearInflight(inf)
		return nil, fmt.Errorf("ads %s: write: %w", op, writeErr)
	}

	// NewTimer + Stop instead of time.After: a fresh timer per request
	// would otherwise pile up until it fires.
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

// readLoop reads frames from the router connection and demultiplexes them:
// device notifications (command 0x0008) are dispatched to the registered
// handlers, everything else completes the in-flight request. On connection
// loss the in-flight request is failed so callers do not hang, and the
// connection is marked dead so IsConnected reports false and Connect/
// Resurrect can establish a fresh one.
func (c *Client) readLoop(conn net.Conn) {
	defer c.markDisconnected(conn)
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

		// Read the body for every frame, including short ones: router
		// note frames (command 0x1001) are shorter than an AMS header, and
		// skipping their body would desynchronise the stream.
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
// and hands it over.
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
