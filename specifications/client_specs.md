# ADS Client Library in Go: Specification

A separate project from the router. It is based on your C++ AdsLib files and Beckhoff/ADS. The wire format is defined in `router_specs.md` section 3 and is not repeated here.

## 1. Connection modes

| Mode | How it works | Needs | Status |
|---|---|---|---|
| Direct | TCP to the PLC on 48898, like AdsLib | a local NetID, and a route on the PLC back to the client | can be built now |
| Router | TCP to the local router, port assigned by the router | port registration | blocked by the capture in `router_specs.md` 3.6 |

- A PLC allows one connection per client IP. On a machine running the router, use router mode, otherwise the two replace each other's connection.
- Until router mode exists, a client may use direct mode against your router. It then needs a route entry in `settings.json`.
- In direct mode the client picks its source port, starting at 30000.

## 2. Scope

- **C1:** direct mode, the basic requests, timeouts, errors.
- **C2:** notifications.
- **C3:** access by symbol name.
- **C4:** router mode.
- **Later:** sum commands, symbol and data type upload, Secure ADS (`router_specs.md` 3.8).

Not in scope: acting as an ADS server, routing.

## 3. API

```go
type Config struct {
    Host           string        // PLC or router address
    Target         ams.Addr      // e.g. 192.168.1.21.1.1, port 851
    LocalNetID     ams.NetID     // direct mode
    ConnectTimeout time.Duration // default 20 s
    Timeout        time.Duration // default 5 s
}

func Open(ctx context.Context, cfg Config) (*Client, error)
func (c *Client) Close() error

func (c *Client) Read(ctx context.Context, group, offset uint32, p []byte) (n int, err error)
func (c *Client) Write(ctx context.Context, group, offset uint32, data []byte) error
func (c *Client) ReadWrite(ctx context.Context, group, offset uint32, p, data []byte) (n int, err error)
func (c *Client) ReadState(ctx context.Context) (State, error)
func (c *Client) WriteControl(ctx context.Context, s State, data []byte) error
func (c *Client) ReadDeviceInfo(ctx context.Context) (DeviceInfo, error)

func (c *Client) AddDeviceNotification(ctx context.Context, group, offset uint32,
    a NotificationAttrib) (*Notification, error)
func (c *Client) DeleteDeviceNotification(ctx context.Context, n *Notification) error

type State struct{ ADS, Device uint16 }
type DeviceInfo struct{ Major, Minor uint8; Build uint16; Name string }
type NotificationAttrib struct {
    Length    uint32
    Mode      TransMode     // e.g. server cycle 3, server on change 4
    MaxDelay  time.Duration // sent in 100 ns units
    CycleTime time.Duration // sent in 100 ns units
}
type Sample struct{ Time time.Time; Data []byte }
type Notification struct{ C <-chan Sample /* handle, error */ }
func (n *Notification) Err() error
```

## 4. Behavior

### Requests

- Safe for concurrent use. Match responses by invoke ID, never 0.
- Check the AMS header error first, then the ADS `result`.
- `p` sets the requested length. A longer response is an invalid size error (`0x705`).
- A timed-out request is removed. A late response is read and discarded.
- The context deadline applies; without one, use `Config.Timeout`.

### Notifications

- Register the handle in the reader goroutine before reading the next frame, so the first sample is not lost.
- Each notification has a buffered channel. A slow consumer must not block the reader: drop the oldest sample and count it.
- `Time` is converted from Windows FILETIME.
- `Close` deletes all handles on the PLC, then closes the connection gracefully (`router_specs.md` 4.5).

### Connection loss

- Fail pending requests at once.
- Close all notification channels and set `Err()`.
- No automatic reconnect in the first release. The application calls `Open` again and resubscribes.

### Errors

```go
type Error uint32 // ADS return code, see specs.md section 7
```

Callers test with `errors.Is(err, ads.ErrTimeout)`.

## 5. Access by symbol name (C3)

Index groups are from `AdsDef.h`.

| Step | Request | Group | Offset | Data |
|---|---|---|---|---|
| Get handle | ReadWrite | `0xF003` | 0 | write the name, read 4 bytes |
| Read value | Read | `0xF005` | handle | value |
| Write value | Write | `0xF005` | handle | value |
| Release | Write | `0xF006` | 0 | handle |

After a PLC online change a handle can become invalid (`0x711`). Get a new handle and retry once.

## 6. Layout

```
client/        public API, direct and router connection
ams/           NetID, header, codec (shared with router and server)
ads/           shared ADS types, payloads, error codes, router connection
```

## 7. Testing and acceptance

- Unit tests against a fake PLC: timeout, late response, short and oversized frames, disconnect.
- Race detector in CI, fuzzing of the decoders.
- Interop with a PLC or TwinCAT VM for every request type and both notification modes.

Done when: 100 concurrent requests all match their responses; `Close` leaves no handles on the PLC; a pulled cable is reported to every waiting caller and subscription.

## 8. Open points

- Is Go the right language for the client, as assumed here?
- Which data do you need: raw bytes only, or typed values and structs?
- Is symbol access needed in the first release?
