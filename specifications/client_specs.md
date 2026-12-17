# ADS Client Library in Go: Specification

The `client/` package of this repository: a point-to-point ADS client modeled after the C# `TcAdsClient`, built on your C++ AdsLib files and Beckhoff/ADS. The wire format is defined in `router_specs.md` section 3 and is not repeated here. De facto behaviors are labeled in `undocumented_specs.md`.

## 1. Connection

The client connects to the **local AMS router** (default `127.0.0.1:48898`; `SetRouterAddress` overrides) and registers with the official PortConnect handshake (`router_specs.md` 3.6): it requests UNFIXEDPORT (0), the router assigns a source NetID and a dynamic AMS port, and the client adopts both. The target — any NetID the router can reach, including a PLC — is set per connection call.

There is no direct-to-PLC mode. A machine running the Go router funnels every client through it: a PLC allows one connection per client IP, so two direct clients would replace each other's route, while router-mode clients each get a distinct registered port.

- `Connect(netid, port)` / `ConnectAddress(addr)` — dial the router, register, start the reader goroutine.
- `Close()` — releases the AMS port with the router (official PortClose), then closes. Notification registration records survive so `Resurrect` can re-apply them; by-name subscriptions' symbol handles died with the route and are dropped.
- `Resurrect()` — recovery after a link loss or server restart: reconnects and re-registers subscriptions (returns the old→new handle mapping). Symbol-handle caches are dropped; by-name operations re-resolve on next use.
- `IsConnected()`, `Address()` (target), `ClientAddress()` (assigned local address).

## 2. Scope

- **Requests:** Read, Write, ReadWrite, ReadState, ReadDeviceInfo, WriteControl, plus any-typed and string conveniences and typed scalar readers (`ReadUSINT` … `ReadLREAL`).
- **Notifications:** device notifications on raw addresses and symbol handles, state notifications, `SubscribeAll`/`UnsubscribeAll` for whole symbol tables.
- **Symbol access:** info by name, handle cache, by-name read/write, RPC method invocation, symbol upload/download.
- **Sum commands:** `SumRead`/`SumWrite` (and map variants) with per-entry results and packet-splitting.
- Not in scope: acting as an ADS server, routing, typed notification delivery (`AdsNotificationEx`/`AnyType`), Secure ADS (`router_specs.md` 3.8).

## 3. API

```go
c := client.NewClient()
c.SetTimeout(5 * time.Second)           // operation timeout; default 5 s
c.SetRouterAddress("127.0.0.1:48898")   // default

err := c.Connect("192.168.1.21.1.1", 851)
defer c.Close()

err = c.Read(group, offset, buf)
err = c.Write(group, offset, data)
err = c.ReadWrite(group, offset, readBuf, writeData)
state, err := c.ReadState()             // StateInfo{ADS, Device uint16}
info, err := c.ReadDeviceInfo()
err = c.WriteControl(state)

handler := func(n client.DeviceNotification) { /* n.Handle, n.Timestamp, n.Data (copy) */ }
handle, err := c.AddDeviceNotification(group, offset, length, mode, maxDelay, cycleTime, handler)
err = c.DeleteDeviceNotification(handle)
handle, err := c.RegisterStateNotification(handler)
handles, err := c.SubscribeAll(mode, maxDelay, cycleTime, handler)
err = c.UnsubscribeAll(handles)

info, err := c.SymbolInfoByName("MAIN.x")        // *SymbolInfo (= symbol.Symbol)
handle, err := c.SymbolHandleByName("MAIN.x")
err = c.ReleaseSymbolHandle(handle)
err = c.ReadByName("MAIN.x", buf)
val, err := c.ReadValueByName("MAIN.x")          // any, for basic types
err = c.InvokeRpcMethod(symbolPath, methodName, readBuf, writeData)
symbols, err := c.UploadSymbols()                // []SymbolInfo
err = c.DownloadSymbols(symbols)

result, err := c.SumRead(symbols...)             // per-entry results
```

Errors: a non-zero ADS result comes back as `*client.StatusError{Op, Code}` (use `errors.As`; `Code` is an `ads.ErrorCode`). AMS-header errors and transport failures are plain errors. Operations on a closed client return `client.ErrNotConnected`.

## 4. Behavior

### Requests

- Safe for concurrent use. Responses are matched by invoke ID (never 0); a mismatch fails the request.
- Check the AMS header error first, then the ADS `result` code.
- `SetTimeout` bounds operations, the dial and the PortConnect registration. A timed-out request is removed; a late response is read and discarded.
- `ReadAny` grows its buffer past `DeviceInvalidSize` (`0x0705`) responses; see `undocumented_specs.md` for the sizing strategy.

### Notifications

- The handle is registered before the reader processes the next frame, so the first sample is not lost (the C++ router's early-notification bug, `router_specs.md` 8).
- Handlers run on the client's reader goroutine with a **copy** of the sample bytes; a slow handler delays subsequent samples.
- `Timestamp` is converted from the wire's Windows FILETIME format.
- The notification stream layout is `router_specs.md` 3.5; a classic single-sample layout is accepted for compatibility. A zero-size sample is treated as handle invalidation.
- `SubscribeAll` enumerates the server's symbol table and registers one notification per eligible symbol (RPC method entries are skipped); a partway failure rolls back the registrations already made. Raw-address registration is intended for Go servers — official servers may reject it (`undocumented_specs.md`).

### Connection loss

- The reader goroutine ends; pending requests fail at once and notification handlers stop.
- No automatic reconnect: the application calls `Connect`/`Resurrect` again. `Resurrect` re-applies the surviving registration records.

## 5. Access by symbol name

Index groups are the `ads.IndexGroupSymbol*` family (`router_specs.md` 3.4; official `ADSIGRP_SYM*` names in `undocumented_specs.md`):

| Step | Request | Group | Offset | Data |
|---|---|---|---|---|
| Get handle | ReadWrite | `0xF003` | 0 | write the name, read 4 bytes |
| Read value | Read | `0xF005` | handle | value |
| Write value | Write | `0xF005` | handle | value |
| Release | Write | `0xF006` | 0 | handle |

The Go client caches `name → handle` per client (official clients resolve and release per operation). On stale-handle/symbol-version errors (`0x0703`, `0x0710`, `0x0711`) the cache drops and reacquires the handle and retries once. `SymbolHandleByName`/`ReleaseSymbolHandle` give explicit lifecycle control; by-name notification registration retains its own handle until deleted. Names are matched case-sensitively.

`InvokeRpcMethod` follows the `<symbolPath>#<methodName>` convention; properties use the observed `__get`/`__set` naming. `DownloadSymbols` accepts the symbol-table upload-record format and replaces same-name entries — a Go-stack convention, not a guaranteed TwinCAT behavior (`undocumented_specs.md`).

## 6. Layout

```
client/    public API
ams/       NetID, address, header, codec (shared with router and server)
ads/       shared ADS types, payloads, error codes
sum/       sum-command payloads (shared with the server)
symbol/    symbol records and upload encoding (shared with the server)
```

## 7. Testing and acceptance

- Unit tests against a fake router/PLC: `client/transport_test.go`, `register_test.go`, `lifecycle_test.go`, `resurrect_test.go`, `reuse_test.go`, `capabilities_test.go`, `symbol_test.go`, `sum_test.go`, `state_test.go`.
- Cross-stack interop against the .NET `TwinCAT.Ads` harnesses: `compatibility/`; end-to-end flows: `integration/`. Race detector in the validation gate.
- Performance: `client/bench_test.go` and the `benchmark/` suite (C#/Go/C++ comparison in the root README).

Done when: 100 concurrent requests all match their responses; a pulled connection fails every waiting caller and stops every subscription; by-name access recovers from a stale handle without application help.

## 8. Open points

- Typed value support covers basic types via symbol info; full typed marshalling from uploaded data-type descriptions is not implemented (unsupported values stay raw byte slices). See `undocumented_specs.md`.
- Native `TcAdsDll` clients are unverified; test before promising support.