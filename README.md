# Beckhoff ADS Stack for Go

An experimental, lightweight implementation of the **Beckhoff ADS protocol stack** in Go: a client, a server, an AMS router, and the wire-level codecs they share. The client, server and router speak the official AMS/TCP wire protocol, so they interoperate with Beckhoff's `TwinCAT.Ads` libraries and the official `TwinCAT.Ads.TcpRouter` on plain connections.

> **Experimental:** This project is still under development and does not aim to provide complete TwinCAT ADS compatibility. See [Roadmap.md](Roadmap.md) for the tracked improvements and fixes.

## What's in the box

| Package | Role |
|---|---|
| `client` | ADS client modeled after the C# `TcAdsClient`: read/write/read-write, device info and state, named symbols (raw and typed), device notifications, RPC method calls. |
| `server` | ADS server: raw read/write callbacks, or a symbolic server with named symbols, change notifications and RPC method handlers. |
| `router` | AMS router modeled after `TwinCAT.Ads.TcpRouter`: client/server registration handshake, remote router links with reconnect, optional Secure ADS (TLS) between routers, AMS/UDP discovery and runtime route management. |
| `symbol` | Shared named-symbol building blocks plus the data-type registry and typed (un)marshalling from uploaded data-type descriptions. |
| `sum` | ADS sum commands: batch symbol/memory accesses in a single request (`0xF080`/`0xF081`). |
| `ams` | AMS/TCP and AMS header codecs, NetId handling, packet-size limits. |
| `ads` | Command IDs, error codes, data types and shared constants. |
| `allocator` | Recycling arena allocator for frame buffers (the hot-path byte pool). |
| `logger` | Structured logging to the terminal and a file. |

Test and benchmark suites live in `integration/` (end-to-end flows), `compatibility/` (interop against Beckhoff's .NET stack) and `benchmark/` (performance, including C# and C++ cross-stack harnesses). Protocol documentation is in [specifications/](specifications/).

## Features

- **Client and server over a real router.** The client registers with `UNFIXEDPORT` and receives a dynamic AMS port, exactly like official clients; the router assigns ports from the official 32768–65534 range and answers `GetLocalId` (`0x1002`).
- **Core data access.** Read, write, read/write, device info, state, write control, plus raw and string "any" helpers with the official `WSTRING` length/encoding semantics.
- **Named symbols and the type system.** Symbol upload, a data-type registry resolved from uploaded type descriptions, and typed read/write APIs (`ReadValue`, `ReadValueAs[T]`, `WriteValue`, …) for structs, arrays and enums.
- **Notifications and RPC.** Device notifications with mode/cycle-time parameters and typed decoding; server-side RPC method handlers callable via `InvokeRpcMethod`.
- **Router-to-router links.** Remote AMS systems are reached through configured router links with exponential-backoff reconnect, gateway forwarding, and TCP keepalive.
- **Secure ADS.** Router-to-router links can be secured with TLS on port `8016` (self-signed certificates, SHA-256 fingerprint pinning); client and server connections stay plain AMS/TCP. See the [router README](router/README.md).
- **UDP discovery and route management.** Optional AMS/UDP `ServerInfo` responder and runtime AddRoute/DeleteRoute/ReadRoutes services, persisted to `settings.json`.
- **Interop-tested.** The C# harness in `compatibility/` and `benchmark/` exercises the Go stack against Beckhoff's `TwinCAT.Ads` client library in both directions; a C++ AdsLib harness covers the third stack.

## Demo

The repository root contains a runnable demo (`go run .`): it starts the router, a symbolic server with `UDINT`/`REAL`/`BOOL`/`STRING`/`WSTRING` symbols and an `FB_Math` RPC method, simulates live data once a second, and pushes change notifications. Connect with any ADS client pointed at the local router.

## Getting started

Each component has its own README with examples and the full API surface:

- **[client](client/README.md)** — the ADS client: connect, read/write, named symbols (raw and typed), notifications, RPC calls. Connect through a running router (default `127.0.0.1:48898`).
- **[server](server/README.md)** — the ADS server: read/write callbacks, the symbolic server with named symbols, notifications, RPC method handlers and sum commands.
- **[router](router/README.md)** — the AMS router: `settings.json` configuration, remote router links, Secure ADS (TLS), UDP discovery and runtime route management.

The three components interoperate: the client and server register with the
router like official Beckhoff clients do, and the router accepts official
clients and servers on its plain AMS/TCP port.

## Testing and compatibility

- `go test ./...` runs the unit, integration and compatibility suites; the router and codec packages are additionally validated under `-race`, and the parsers carry fuzz targets.
- `compatibility/` drives Beckhoff's .NET `TwinCAT.Ads` library (the `csharp/` harness) against the Go stack in both directions; it skips cleanly without a .NET SDK.
- `benchmark/` holds the Go benchmarks and the cross-stack snapshots (Go vs C# vs C++ AdsLib), including a manual C++ harness.
- Remote interop with `adstool`, PLCs and TwinCAT VMs remains open; see [Roadmap.md](Roadmap.md).

## Current limitations and planned work

The implementation is experimental. Current areas of work include:

- No per-device authorization: remote AMS traffic has full endpoint access.
- Secure ADS links exist only between Go routers — the official Beckhoff router does not implement Secure ADS, so interoperability with it is not established.
  (https://infosys.beckhoff.com/english.php?content=../content/1033/secure_ads/index.html&id= , needs to implemented as the orginal beckhoff one, specs are enough)
- Notification cleanup on disconnect covers local clients; handles that remote subscribers hold on a local server are not cleaned up when a remote link drops (`router_specs.md` 4.4).
- NetID connection sharing and the official duplicate-port rules (`0x506`) are not implemented.
- PLC/TwinCAT-VM and `adstool` remote interop is still open.

See [Roadmap.md](Roadmap.md) for the project's tracked improvements and fixes.

## Contributing

Contributions are welcome. Useful areas include:

- Improving protocol compatibility with TwinCAT ADS (notifications, sum commands, symbol upload edge cases).
- Extending the type system coverage and the typed client API.
- Hardening the router: route management, discovery, Secure ADS edge cases.
- Improving packet parsing, validation, and error handling.
- Adding unit tests, integration tests, fuzz targets, and benchmarks.

For substantial changes, open an issue or discuss the proposed approach before starting implementation. Keep changes focused and include tests for new behavior.
