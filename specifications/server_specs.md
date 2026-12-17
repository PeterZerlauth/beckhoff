# ADS Server Library in Go: Specification

The `server/` package of this repository: a library for programs that **answer** ADS requests. The wire format is defined in `router_specs.md` section 3. AdsLib contains no server code, so the behavior here is a design built on that protocol; de facto choices are documented here and in `undocumented_specs.md`.

## 1. Connection to the router

The server **always runs with a router**. `Start` dials the local AMS router (default `127.0.0.1:48898`; `SetRouterAddress` overrides and must be called before `Start`), registers the server's **fixed** ADS port with the official PortConnect handshake (`router_specs.md` 3.6) and receives its requests over that connection. It never listens on a port of its own.

- The router supplies the server's NetID from its configuration; routes and access from remote systems are the router's job.
- There is **no automatic reconnect**: if the router connection drops, the workers end and the application must restart the server (a fresh `Start` re-registers the port).
- Notifications survive a connection loss until they are deleted or the server is stopped; the router's handle tracking (`router_specs.md` 4.4) cleans up a subscriber client's registrations when *that client* disconnects, but a server-side connection loss leaves them in place.

## 2. Scope

- **Request handling:** ReadDeviceInfo, ReadState, Read, Write, ReadWrite, WriteControl (`Server`); symbol-group access (`SymbolicServer`); sum commands (`server/sum.go`).
- **Notifications:** device notifications on raw addresses, symbol handles and the device state; server-cycle and server-on-change modes.
- Not in scope: routing, PLC runtime, system service (port 10000), Secure ADS, client-driven notification modes (1 and 2 are rejected with `DeviceTransModeNotSupported`).

## 3. API

```go
s := server.NewServer(port, name)
s.SetRouterAddress("127.0.0.1:48898") // before Start
s.OnRead      = func(group, offset uint32, buf []byte) ads.ErrorCode { ... }
s.OnWrite     = func(group, offset uint32, data []byte) ads.ErrorCode { ... }
s.OnReadWrite = func(group, offset uint32, readBuf, writeData []byte) ads.ErrorCode { ... }
err := s.Start()

s.SetState(ads.STATE_RUN)  // state-change notifications on IndexGroupDeviceData fire
s.SetDeviceState(0)
s.NotifyChange(group, offset) // fire on-change notifications for an address
s.Stop()  // stop notifications, close the connection
s.Close() // close the connection
```

`SymbolicServer` (`NewSymbolicServer(port, name)`) adds symbol-table access: it answers the `ADSIGRP_SYM*` groups (handle-by-name, value-by-handle, upload, info) and serves symbol data through `OnReadSymbol`/`OnWriteSymbol`; symbol-handle notification samples are routed through the same hooks.

Hooks return an `ads.ErrorCode`; `ads.NoError` answers the request, any other code becomes the ADS result. The caller's `ams.Address` is available in the request header.

## 4. Request handling

- A response swaps source and target, sets the state flags `0x0005`, and keeps the command and invoke ID.
- Payload lengths are validated before the hook runs; a read larger than one packet is rejected with `DeviceInvalidSize` (`0x0705`) instead of allocating.
- Requests are dispatched to the connection's worker goroutines (four per connection): concurrent, with no fixed limit, no busy code and no panic-recovery wrapper — a panicking handler takes the process down.
- Unknown commands are logged and dropped (no response).

| Situation | Code |
|---|---|
| unsupported group (sum/symbol paths) | `0x0701` DeviceServiceNotSupported |
| wrong or missing payload size | `0x0705` DeviceInvalidSize |
| no read hook / unknown notification target | `0x0703` DeviceInvalidOffset |
| unsupported transmission mode | `0x0713` DeviceTransModeNotSupported |
| oversized notification | `0x0717` DeviceInvalidWatchsize |
| unknown notification handle | `0x0714` DeviceNotifyHandleInvalid |

## 5. Notifications

- `AddDeviceNotification` stores `(group, offset, length, mode, maxDelay, cycleTime)` and returns the handle. Validation: length 0 → `DeviceInvalidSize`; length above one packet → `DeviceInvalidWatchsize`; `IndexGroupDeviceData` requires exactly 4 bytes; modes 0, 3, 4 only; cycle mode requires a non-zero cycle time.
- On-change registration snapshots the current value as the comparison baseline and sends nothing; the first push happens on the first real change. Cycle mode starts a ticker goroutine that pushes every cycle time.
- On-change pushes compare against the baseline (`NotifyChange`, client writes, `SetState`/`SetDeviceState` trigger it); an unchanged sample is recycled immediately. Each push carries its own copy, so the baseline stays referenceable while a push is in flight.
- Samples are served by `OnRead` (raw address), the symbol hooks (`SymbolicServer`, symbol-handle registrations) or the state fields (`IndexGroupDeviceData`: `[adsState u16][deviceState u16]`). A failing sample read is logged and the sample skipped.
- Times are Windows FILETIME on the wire; `maxDelay`/`cycleTime` are `time.Duration` at the API and 100 ns ticks on the wire. The notification stream layout is `router_specs.md` 3.5.
- `DeleteNotification` removes the handle (unknown handle → `0x0714`). Releasing a symbol handle tears down the notifications registered against it (`SymbolicServer`). `Stop` tears down everything.
- Not implemented from the original proposal: per-subscriber and total handle limits, a minimum cycle time, and max-delay sample bundling.

## 6. Layout

```
server/     public API, dispatch, notifications, symbol server, sum commands
ams/        NetID, address, header, codec (shared with router and client)
ads/        shared ADS types, payloads, error codes
sum/        sum-command payloads (shared with the client)
symbol/     symbol records and upload encoding (shared with the client)
allocator/  recycling arena for sample and push buffers
```

## 7. Testing and acceptance

- Unit and golden-byte tests in `server/`: `notify_test.go`, `symbol_test.go`, `sum_test.go`, `state_test.go`, `attachedvalue_test.go`, `bench_test.go`.
- Cross-stack interop against the .NET `TwinCAT.Ads` clients: `compatibility/`; end-to-end flows: `integration/`. Race detector in the validation gate.

Done when: all request types and both notification modes work with the Go client and the .NET `TwinCAT.Ads` clients, and no sample is pushed to a deleted handle.

## 8. Open points

- The server exposes raw index group/offset through the hooks and named variables through `SymbolicServer`; both are implemented. Full type-description upload (serving typed metadata) is not.
- Server ports are fixed choices of the application. The router's dynamic client range is 32768–65534 (`router_specs.md` 4.3), and its allocator skips registered fixed ports, so a server port inside that range is safe.