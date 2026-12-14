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
    value-by-handle, symbol-table upload, symbol-version watch)
  * Structured logging — quiet by default (WARN+ to stderr, nothing on disk);
    set `BECKHOFF_ADS_LOG_DIR` / `BECKHOFF_ADS_LOG_LEVEL` to enable file
    logging and change the level
* Client-side ([details](client/README.md)):
  * `TcAdsClient`-style API: read, write, read/write, state, device info,
    write control, plus raw and string "any" helpers
  * Device notifications with typed delivery
  * Symbol discovery, read/write by name, typed value reads, symbol-version
    watch
* Router ([details](router/README.md)):
  * Configuration via the official `appsettings.json` schema — the same file
    works with the official Beckhoff router and this one

## Demo

The repository root contains a runnable demo (`main.go`): an ADS router plus
a `SymbolicServer` exposing UDINT/REAL/BOOL/STRING/WSTRING symbols, with a
background task that mutates the data once a second and pushes on-change
notifications. Run it from the repository root (the router reads
`settings.json` from the working directory):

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

## Get started

```batch
mkdir ads-client
cd ads-client

go mod init ads-client
go get github.com/PeterZerlauth/beckhoff
```

Requires **Go 1.26 or newer** — the module's minimum supported version; CI
tests against 1.26 and 1.27 (the two versions the Go project currently
supports).

## Known limitations

* **No data-type upload or symbol download**: symbol-table upload
  (`ADSIGRP_SYM_UPLOAD`/`UPLOADINFO`) is implemented, so clients and official
  tooling can enumerate a server's symbols — but data *type* definitions
  (struct members, arrays, enums; `ADSIGRP_SYM_DT_UPLOAD`) are not exchanged,
  and symbol download (client → server) is not implemented.
* **No ADS type system**: symbols are flat name → address records. Structs,
  arrays and enums are not described to clients (their values come back as
  opaque raw bytes), and nested instance paths (`MAIN.myStruct.name`,
  `MAIN.myArray[0]`) cannot be addressed.
* **No RPC method invocation** (`InvokeRpcMethod`); PLC method calls can only
  be emulated with Read/Write on `ADSIGRP_SYM_VALBYHND`.
* **Symbol-handle notifications** (AddDeviceNotification on
  `ADSIGRP_SYM_VALBYHND`, the flow official clients use for symbol paths) are
  served from the symbol's raw address through `OnRead`/`OnWrite`; a server
  that only provides `OnReadSymbol`/`OnWriteSymbol` callbacks is not covered.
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

- Improve protocol compatibility with TwinCAT ADS
- Add Linux/standalone AMS router
- Implement missing ADS features (symbol file upload/download, SUMUP reads)
- Extend client-side tooling for testing
- Fix edge cases in packet parsing or error handling
- Improve logging, debugging, and tracing
- Add unit and integration tests