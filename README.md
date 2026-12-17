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

## Quick start

### Server

```go
package main

import (
	"log"

	"github.com/PeterZerlauth/beckhoff/server"
)

func main() {
	adsServer := server.NewServer(25000, "My ADS Server")

	if err := adsServer.Start(); err != nil {
		log.Fatalf("start ADS server: %v", err)
	}

	select {}
}
```

This is a minimal example. Add application-specific lifecycle handling when integrating the server into a larger process. For named symbols, notifications and RPC handlers, use `server.NewSymbolicServer` — see the [server README](server/README.md) and the root demo (`main.go`).

### Client

```go
package main

import (
	"log"

	"github.com/PeterZerlauth/beckhoff/client"
)

func main() {
	c := client.NewClient()
	defer c.Close()

	if err := c.Connect("192.168.1.20.1.1", 25000); err != nil {
		log.Fatal(err)
	}

	value, err := c.ReadUINT(1000, 1)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Value: %d", value)
}
```

The client connects through the local AMS router (default `127.0.0.1:48898`); see the [client README](client/README.md) for symbols, typed access, notifications and RPC.

### Router

```go
package main

import (
	"log"

	"github.com/PeterZerlauth/beckhoff/router"
)

func main() {
	r := router.NewRouter()
	if err := r.Start(); err != nil {
		log.Fatalf("start AMS router: %v", err)
	}
	defer r.Stop()

	select {}
}
```

The router reads `settings.json` from the working directory; see the [router README](router/README.md) for the configuration schema, remote links and Secure ADS.

## Handling ADS requests

The server exposes callbacks for handling ADS requests. Register them after creating the server. The snippets below assume `adsServer` has been created as shown in [Quick start](#quick-start). Add these imports where needed:

```go
import (
	"encoding/binary"

	"github.com/PeterZerlauth/beckhoff/ads"
)
```

The `OnWrite` example follows the naming and payload pattern implied by the other callbacks; verify its exact signature against the current implementation before copying it into an application.

### Read

A read callback receives the index group, index offset, and a buffer to populate with the response data.

```go
adsServer.OnRead = func(indexGroup, indexOffset uint32, readData []byte) ads.ErrorCode {
	if indexGroup == 1000 && indexOffset == 1 && len(readData) >= 2 {
		binary.LittleEndian.PutUint16(readData, 42)
	}

	return ads.NoError
}
```

This example exposes the value `42` as a 16-bit little-endian value at index group `1000`, index offset `1`. For a simulator that models real device behavior, return the appropriate ADS error code for unsupported addresses or invalid buffer lengths instead of reporting success for every request.

### Write

A write callback receives the index group, index offset, and incoming data. For example, a 16-bit value can be decoded with `binary.LittleEndian.Uint16`:

```go
adsServer.OnWrite = func(indexGroup, indexOffset uint32, writeData []byte) ads.ErrorCode {
	if indexGroup == 1000 && indexOffset == 1 && len(writeData) >= 2 {
		value := binary.LittleEndian.Uint16(writeData)
		adsServer.Log().Info("ADS write", "indexGroup", indexGroup, "indexOffset", indexOffset, "value", value)
	}

	return ads.NoError
}
```

As with the read example, handle unsupported addresses and malformed payloads with the appropriate ADS error code for your application.

### ReadWrite

A ReadWrite callback receives both the incoming write data and the buffer to populate with the read response. This example doubles a 16-bit input value:

```go
adsServer.OnReadWrite = func(indexGroup, indexOffset uint32, readData, writeData []byte) ads.ErrorCode {
	if indexGroup == 1000 && indexOffset == 3 && len(readData) >= 2 && len(writeData) >= 2 {
		input := binary.LittleEndian.Uint16(writeData)
		result := input * 2
		binary.LittleEndian.PutUint16(readData, result)
	}

	return ads.NoError
}
```

The example uses little-endian encoding and checks both buffer lengths before reading or writing a 16-bit value.

## Logging

The server exposes its logger through `adsServer.Log()`. The examples use structured key-value fields:

```go
adsServer.Log().Info("ADS request", "indexGroup", indexGroup, "indexOffset", indexOffset)
```

The project supports logging to the terminal and to a file. Keep request logging selective in high-throughput scenarios to avoid unnecessary I/O and logging overhead.

## Testing and compatibility

- `go test ./...` runs the unit, integration and compatibility suites; the router and codec packages are additionally validated under `-race`, and the parsers carry fuzz targets.
- `compatibility/` drives Beckhoff's .NET `TwinCAT.Ads` library (the `csharp/` harness) against the Go stack in both directions; it skips cleanly without a .NET SDK.
- `benchmark/` holds the Go benchmarks and the cross-stack snapshots (Go vs C# vs C++ AdsLib), including a manual C++ harness.
- Remote interop with `adstool`, PLCs and TwinCAT VMs remains open; see [Roadmap.md](Roadmap.md).

## Current limitations and planned work

The implementation is experimental. Current areas of work include:

- No per-device authorization: remote AMS traffic has full endpoint access.
- Router notification handle tracking and disconnect cleanup (stale notifications after a client dies).
- Secure ADS links exist only between Go routers — the official Beckhoff router does not implement Secure ADS, so interoperability with it is not established.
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