# Experimental ADS for Go (Beckhoff TwinCAT)

This is an experimental implementation of the **Beckhoff ADS protocol** in Go.
It provides a lightweight, in-memory ADS endpoint that can be used for testing,
simulation, and development without requiring a real PLC.

The library has three components, each documented in its own README:

| Package | Description |
|---|---|
| [server](server/README.md) | ADS server: read/write/read-write endpoints, device notifications, named-symbol access via `SymbolicServer` |
| [client](client/README.md) | ADS client with a `TcAdsClient`-style API: data access, notifications, symbol discovery and typed value reads |
| [router](router/README.md) | AMS/TCP router, compatible with the official `TwinCAT.Ads.TcpRouter` |

The client, server and router speak the official Beckhoff AMS/TCP wire
protocol, so Go clients talk to a standard TwinCAT AMS router, the router
accepts official ADS clients and servers, and official TwinCAT tooling can
reach the Go server.

## Features

* ADS TCP communication (via AMS Router)
* Server-side ([details](server/README.md)):
  * Core ADS commands: Read, Write, ReadWrite, Read Device Info, Read State,
    Write Control
  * ADS device notifications (on-change and cyclic), pushed in the official
    TwinCAT 3 notification-stamp format
  * Named symbol access via `SymbolicServer` (handle-by-name,
    value-by-handle, symbol-table upload, data type table, symbol-version
    watch, symbol-path device notifications — served by the symbol
    callbacks or the value attached to the symbol record)
  * RPC method calls (`AddRpcMethod`): PLC methods (`TcRpcEnable`) addressed
    by the official `instance#method` access path, served through the
    symbol machinery
  * Sum commands (`ADSIGRP_SUMUP_READ`/`WRITE`): batch symbol read/write in
    a single request, one result code per entry
  * Device state notifications: `SetState`/`SetDeviceState` and `WriteControl`
    push the new state to `ADSIGRP_DEVICE_DATA` watchers (the official
    state-change flow)
  * Structured logging — quiet by default (WARN+ to stderr, nothing on disk);
    set `BECKHOFF_ADS_LOG_DIR` / `BECKHOFF_ADS_LOG_LEVEL` to enable file
    logging and change the level
* Client-side ([details](client/README.md)):
  * `TcAdsClient`-style API: read, write, read/write, state, device info,
    write control, plus raw and string "any" helpers
  * Device notifications with typed delivery
  * Symbol discovery, read/write by name, typed value reads, symbol-version
    watch; data type upload with a loader-style cache (`UploadDataTypes`,
    `Symbols()`/`DataTypes()`)
  * RPC method invocation (`InvokeRpcMethod`): the official
    `AdsClient.InvokeRpcMethod` flow — `instance#method` access path,
    Read/Write command on the method's value handle
  * Sum commands (`SumRead`/`SumWrite`): batch symbol access in a single
    request, with automatic fallback when the server rejects the batch
  * Device state-change events (`RegisterStateNotification`): the official
    `RegisterAdsStateChangedAsync` flow — a handler fires on every state
    change the server pushes
* Router ([details](router/README.md)):
  * Configuration via the official `appsettings.json` schema — the same file
    works with the official Beckhoff router and this one
  * Fingerprint-pinned TLS for router-to-router links (Secure ADS model,
    port 8016) — see the [router docs](router/README.md)
  * AMS/UDP broadcast discovery (UDP 48899): a ServerInfo responder plus a
    `Discover` helper in [`adsutility`](adsutility)

## Example

The repository's runnable example is the root `main.go`: an ADS router plus a
`SymbolicServer` exposing UDINT/REAL/BOOL/STRING/WSTRING symbols, with a
background task that mutates the data once a second and pushes on-change
notifications — server, symbols and notifications in one process. Run it from
the repository root (the router reads `settings.json` from the working directory):

```batch
go run .
```

Or build the container image (static binary, `scratch` runtime):

```batch
docker build -t beckhoff-demo .
docker run --rm --network host beckhoff-demo
```

`--network host` is needed because the router binds loopback by default; set
`ListenAddress` to `0.0.0.0` in `settings.json` instead if you prefer port
mapping.

## Documentation

* [`specs/README.md`](specs/README.md): hidden and de facto AMS/ADS protocol
  details — framing, the reserved router command space, notification wire
  format, official-stack quirks and the security model — gathered while
  building this stack and checked against the official stack through
  cross-stack testing.
* [`interop/`](interop/): cross-stack tests against the official Beckhoff C#
  ADS stack. They run as part of `go test ./...` and skip when no .NET SDK
  is installed.
* [`examples/`](examples/): three runnable programs — router, server and
  client — plus the AdsUtil route manager (CLI and GUI) and the
  single-process root demo described above.
* [`adsutility/`](adsutility/README.md): AdsUtil — a Linux-native AMS route
  manager (scriptable CLI + immediate-mode GUI), the equivalent of the
  TwinCAT XAE **Add Route** dialog; CLI and GUI app shipped (see
  [`roadmap.md`](roadmap.md)).
* Per-package READMEs: [`client/`](client/README.md),
  [`server/`](server/README.md), [`router/`](router/README.md).

## Get started

```batch
mkdir ads-client
cd ads-client

go mod init ads-client
go get github.com/PeterZerlauth/beckhoff
```

Requires **Go 1.24 or newer** — the module's minimum supported version; CI
tests against 1.24–1.27. The Go project only supports its two newest
releases (1.26/1.27 at the time of writing); the older matrix entries keep
the compatibility floor honest.

**Platform**: pure Go, no platform-specific code paths beyond the router's
Windows errno handling. CI runs the full test suite natively on Linux and on
`windows-latest`; `docker build -f Dockerfile.windows-test .` adds a
cross-compilation gate for `windows/amd64` and `windows/arm64` (build, vet,
test-binary compilation) for environments without a Windows host. The suite
is 667 test cases (419 top-level tests + 248 subtests) across 11 packages —
unit, wire-level, end-to-end integration and cross-stack interop — all
passing under `-race`.

## Known limitations

* **No ADS type system**: symbols are flat name → address records. The data
  type table *is* exchanged (`ADSIGRP_SYM_DT_UPLOAD`, struct members, arrays
  and enums; clients browse it with `UploadDataTypes` / `DataTypes()`), but
  nothing marshals typed values from it yet — values come back as opaque raw
  bytes, and nested instance paths (`MAIN.myStruct.name`,
  `MAIN.myArray[0]`) cannot be addressed. RPC method calls
  (`InvokeRpcMethod` / `AddRpcMethod`) work at the raw-byte level — the
  official access path (`instance#method`) and wire command are implemented,
  but the parameter layout is application-defined until the type system
  lands.
* **Symbol download is a Go convention**: the symbol-table upload
  (`ADSIGRP_SYM_UPLOAD`/`UPLOADINFO`) works with official tooling, but the
  reverse direction (`ADSIGRP_SYM_DOWNLOAD`, client → server, the upload
  format mirrored back) has no official counterpart — the official stack
  exposes no download API, so it migrates tables between Go servers rather
  than interoperating with TwinCAT tooling.
* **ADS router for standalone operation on linux** is experimental.
* **Notification delivery jitter (client)**: under cyclic push load the Go
  client shows ~0.4 ms inter-arrival jitter at 100 Hz (~0.13 ms at 1 kHz),
  while the official C# client measures ~0.5 µs against the same server. The
  jitter is the Go runtime's wake-from-idle latency for the reader goroutine
  (netpoll → scheduler); it scales with the push interval and was confirmed
  empirically *not* reducible by decoupling notification delivery, pooled read
  buffers, GC tuning, or thread pinning. Control-loop consumers should budget
  sub-millisecond delivery variance.

## Contributing

Contributions are welcome and appreciated — especially since this is an experimental ADS implementation.

### Ways to contribute

- Improve protocol compatibility with TwinCAT ADS: the ADS type system
  (typed marshalling from the uploaded data types, nested instance paths) is
  the biggest open gap — the data type table is exchanged
  (`ADSIGRP_SYM_DT_UPLOAD`), but values still come back as raw bytes and RPC
  method invocation works at the raw-byte level — see Known limitations
- Harden the experimental Linux/standalone AMS router toward production use
- Implement the AdsUtil Secure ADS route configuration (CLI and GUI app
  shipped, see `adsutility/`)
- Extend client-side tooling for testing
- Validate interop against TwinCAT XAE and the official C# stack, and add
  wire-level tests for anything new the validation uncovers
- Fix edge cases in packet parsing or error handling
- Improve logging, debugging, and tracing
- Add unit and integration tests

## Benchmarks

Cross-stack numbers measured on an AMD Ryzen 9 9950X (Linux, Go 1.27.5,
.NET 8), all traffic through the Go AMS router on 127.0.0.1: the Go demo
server and the official C# `AdsSymbolicServer` (Beckhoff.TwinCAT.Ads 7.0.453)
register side by side, so client and server stacks compare independently.
Each mode runs 10,000 operations after 100 warmup; latency is per operation,
lower is better.

### Cross-stack latency

| Operation | Go → Go | Go → C# | C# → Go | C# → C# |
|---|---|---|---|---|
| Raw read (address) | **17.0 µs** | 31.6 µs | 26.7 µs | 40.6 µs |
| Raw write | **17.5 µs** | 24.9 µs | 26.7 µs | 42.1 µs |
| Read + write (one command) | **17.9 µs** | 26.7 µs | 27.8 µs | 36.6 µs |
| Symbol read (held handle) | **16.2 µs** | 23.3 µs | 27.5 µs | 37.7 µs |
| Symbol write (held handle) | **16.7 µs** | 23.6 µs | 26.2 µs | 38.6 µs |
| Symbol read by name (cached handle) | **16.4 µs** | 24.1 µs | — | — |
| Symbol read by name (handle per op)¹ | 47.6 µs | 69.7 µs | 83.0 µs | 117.7 µs |
| On-change notification (write + push) | **15.5 µs** | — ³ | 26.8 µs | — ³ |

¹ The official client's by-name convenience flow creates and releases a
symbol handle per operation (`CreateVariableHandle` → read →
`DeleteVariableHandle`). This library's by-name operations cache the
name → handle resolution, so a repeated `ReadByName` costs the same single
round trip as a held-handle read (16.4 µs vs 16.2 µs) instead of paying
three per call — see "Name-handle cache" in [client/README.md](client/README.md).

³ Not measured: the write + push-wait flow hangs against the official C#
server from both clients (killed after minutes without completing the 10,000
ops; the one run that finished recorded corrupted negative latencies). The
same mode completes in seconds against the Go server.

### Cyclic notifications (100 Hz, 5 s window)

| Mode | Go → Go | Go → C# | C# → Go | C# → C# |
|---|---|---|---|---|
| Raw index group | 499 pushes, jitter 409 µs | rejected ² | 500 pushes, jitter 0.5 µs | rejected ² |
| Symbol path | 499 pushes, jitter 394 µs | 387 pushes @ 77.4 Hz, jitter 4.4 ms ² | 500 pushes, jitter 0.5 µs | 415 pushes @ 83.0 Hz, jitter 3.9 ms ² |

² Interop findings against the official C# server: raw index-group cyclic
notification registration is rejected with `DeviceServiceNotSupported`
(0x0701) — reproduced from both the Go and the official C# client — while
symbol-path cyclic notifications are accepted but merge or skip a fifth to a
quarter of the requested cycles (77–83 Hz of 100 Hz). The Go client's ~0.4 ms
cyclic jitter is the Go runtime's wake-from-idle latency for the reader
goroutine, not protocol overhead — the official C# client measures 0.5 µs
against the same Go server (see Known limitations).

### In-process microbenchmarks

`go test -bench . -benchtime=50000x ./client/ ./server/ ./router/` — no
sockets, net.Pipe (client), direct packet dispatch (server) and in-memory
route lookup (router):

| Benchmark | ns/op | Measures |
|---|---|---|
| client `BenchmarkClientRead` | ~3,720 | single-round-trip read floor |
| client `BenchmarkClientReadByName` | ~3,850 | by-name read with cached handle |
| client `BenchmarkClientReadValueByName` | ~7,320 | type-info + value read by name |
| client `BenchmarkSymbolRead` | ~2,860 | cached `Symbol` handle read |
| client `BenchmarkClientReadValueByInfo` | ~2,970 | direct-address value read |
| client `BenchmarkStateNotificationDispatch` | ~53 | state-notification handler dispatch |
| client `BenchmarkResurrectReapply` | ~23,900 | re-applying 8 notification registrations |
| client `BenchmarkSumReadBatch` | ~3,530 | 8-symbol sum-command batch (one round trip) |
| client `BenchmarkSumReadIndividualFallback` | ~23,000 | same batch with the sum gate off (8 reads) |
| client `BenchmarkClientUploadDataTypes` | ~6,550 | symbol-loader upload flow (info record + type blob) |
| server `BenchmarkHandlePacketRead` | ~33 | packet dispatch + OnRead + framing |
| server `BenchmarkHandlePacketConcurrent` | ~118 | same, concurrent load |
| server `BenchmarkSymbolValueRead` | ~33 | symbol value read path |
| server `BenchmarkSymbolValueWrite` | ~32 | symbol value write path |
| server `BenchmarkSymbolValueReadWrite` | ~42 | symbol read-write path |
| server `BenchmarkNotifyPush` | ~1,590 | notification push to a subscriber |
| server `BenchmarkStateNotifyPush` | ~1,550 | state-change notification push |
| server `BenchmarkSymbolDataTypeUpload` | ~4,340 | data type stream build + copy (20 struct types) |
| router `BenchmarkRouterForward` | ~960 | per-packet forwarding hot path (route lookup + hand-off) |

## License

GPL-3.0 — see [LICENSE.md](LICENSE.md).