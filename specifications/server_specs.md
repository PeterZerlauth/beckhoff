# ADS Server Library in Go: Specification

A library for programs that **answer** ADS requests. The wire format is defined in `router_specs.md` section 3. AdsLib contains no server code, so the behavior here is a design proposal built on that protocol, not a port of existing C++.

## 1. Connection to the router

The server **always runs with a router**. It connects to the local router, registers a fixed ADS port and receives its requests over that connection. It never listens on a port of its own.

- The router supplies the server's NetID.
- Routes and access from remote systems are handled by the router.
- Port registration is not yet defined: the capture in `router_specs.md` 3.6 is required before the server can connect. Handlers and codecs can be built and tested earlier against a fake router.
- If the router connection drops, discard all subscriptions, reconnect with backoff (1 s to 30 s) and register the port again.

## 2. Scope

- **S1:** router connection and port registration, ReadDeviceInfo, ReadState, Read, Write, ReadWrite, WriteControl.
- **S2:** notifications.
- **Later:** symbol access by name, sum commands, Secure ADS.

Not in scope: routing, PLC runtime, system service (port 10000).

## 3. API

```go
type Config struct {
    Router string  // default "127.0.0.1:48898"
    Port   uint16  // ADS port of this server
}

type Handler interface {
    DeviceInfo(ctx context.Context) (DeviceInfo, error)
    State(ctx context.Context) (State, error)
    Read(ctx context.Context, group, offset, length uint32) ([]byte, error)
    Write(ctx context.Context, group, offset uint32, data []byte) error
    ReadWrite(ctx context.Context, group, offset, readLength uint32, data []byte) ([]byte, error)
    WriteControl(ctx context.Context, s State, data []byte) error
}

func NewServer(cfg Config, h Handler) (*Server, error)
func (s *Server) Serve(ctx context.Context) error
func (s *Server) Publish(group, offset uint32, data []byte) // value changed
func (s *Server) Close() error
```

Each request carries the caller's `ams.Addr` in the context.

## 4. Request handling

- A response swaps source and target, sets state flags `0x0005`, and keeps the command and invoke ID.
- Validate the payload length before calling the handler.
- Run handlers concurrently with a fixed limit. When it is full, answer `0x708` (busy).
- Recover from a handler panic and answer `0x700`.
- A handler result longer than the requested length is an error (`0x705`), never truncated silently.

| Situation | Code |
|---|---|
| command not supported | `0x701` |
| unknown index group | `0x702` |
| unknown index offset | `0x703` |
| wrong size | `0x705` |
| server busy | `0x708` |
| transmission mode not supported | `0x713` |
| unknown notification handle | `0x714` |
| no more handles | `0x716` |

## 5. Notifications

- AddNotification stores `(subscriber, handle, group, offset, length, mode, maxDelay, cycleTime)` and returns the handle.
- Send the Add response before the first sample.
- Mode 3 (server cycle) sends every `cycleTime`. Mode 4 (on change) sends the current value first, then on each change reported by `Publish`, checked at most once per `cycleTime`.
- `maxDelay` is how long samples may be collected into one frame (format in `router_specs.md` 3.5).
- Times are Windows FILETIME. `maxDelay` and `cycleTime` are in 100 ns units.
- Limit handles per subscriber and in total, and set a minimum cycle time.
- Remove handles on DeleteNotification, on server close, and when the router connection drops.
- The router deletes handles for subscribers that disappear (`router_specs.md` 4.4).

## 6. Layout

```
server/        public API, dispatch, subscriptions
ams/           NetID, header, codec (shared with router and client)
ads/           shared ADS types, payloads, error codes, router connection
```

## 7. Testing and acceptance

- Golden byte tests for every response and notification.
- Fuzzing of request decoders, race detector in CI.
- Interop with your Go client, AdsLib (`adstool`) and a `TwinCAT.Ads` client. Test a PLC as client if one is available.

Done when: all six request types and both notification modes work with those clients, and no subscription survives its subscriber.

## 8. Open points

- What should the server expose: raw index group and offset, or named variables?
- Which ADS port will it use? Avoid the ports listed in `AdsDef.h` and the router's range 30000 to 30127.
