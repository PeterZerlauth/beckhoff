# Experimental ADS Server (Go)

This is an experimental implementation of a **Beckhoff ADS server** written in Go.

It provides a lightweight, in-memory ADS endpoint that can be used for testing, simulation, and development without requiring a real PLC.

## Features

* ADS TCP communication (via AMS Router)
* Supports core ADS commands:

  * Read
  * Write
  * ReadWrite
  * Read Device Info
  * Read State
  * Write Control
* ADS device notifications (AddDeviceNotification / DeleteDeviceNotification,
  on-change and cyclic transmission modes), pushed in the official TwinCAT 3
  notification-stamp format
* Named symbol access via `SymbolicServer` (ADSIGRP_SYM_*: handle-by-name,
  value-by-handle — read, write and read-write — release, info-by-name-ex,
  symbol-table upload for client symbol discovery, symbol-version watch
  `ADSIGRP_SYM_VERSION`) and matching client helpers (see
  [Named symbols](#named-symbols))
* Structured logging to:

  * Terminal
  * File
* ADS client with a `TcAdsClient`-style API (see [Ads client](#ads-client))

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

## Router configuration

The router reads its configuration from `settings.json` in the working
directory. The layout follows the `appsettings.json` schema of the official
Beckhoff `TwinCAT.Ads.TcpRouter` package, so the **same file works with both
routers**:

```json
{
  "AmsRouter": {
    "Name": "MyLocalSystem",
    "NetId": "192.168.1.20.1.1",
    "TcpPort": 48898,
    "RemoteConnections": [
      {
        "Name": "RemoteSystem1",
        "Address": "192.168.1.21",
        "NetId": "192.168.1.21.1.1",
        "Type": "TCP_IP"
      }
    ]
  }
}
```

| Field | Meaning |
|---|---|
| `Name` | Router name (informational). |
| `NetId` | AMS NetId of this machine; all local devices share it. |
| `TcpPort` | Optional AMS/TCP listen port; `0` or absent selects the standard port **48898** (`0xBF02`), matching the official router default. Remote connections are always reached on 48898 — the official route schema carries no per-route port. |
| `ListenAddress` | Optional local bind address; empty selects loopback (`127.0.0.1`), the development default. Set it (e.g. to `0.0.0.0`) to accept connections from other hosts — needed when running in a container. The official router ignores the unknown field, so the same file keeps working with both routers. |
| `RemoteConnections` | Other AMS systems reachable over TCP/IP. `Address` may be a hostname or an IP address. Entries with a `Type` other than `TCP_IP` are skipped, like the official router does. |

Official files with extra sections (e.g. `Logging`) load as-is — unknown keys
are ignored. If the router is configured with a non-default `TcpPort`, point
clients and servers at it with `SetRouterAddress("host:port")` (see below).

## Example main
```go
package main

import (
	"log"

	"github.com/PeterZerlauth/beckhoff/server"
)

func main() {

    srv := server.NewServer(25000, "My ADS Server")

    // Start server
    if err := srv.Start(); err != nil {
        log.Fatalf("Failed to start: %v", err)
    }
 
    select {} // keep running
}
```
## Ads read
```go
    // Custom ads read
    srv.OnRead = func(indexGroup, indexOffset uint32, readData []byte) ads.ErrorCode {
    	srv.Log().Info("Ads Read", "ig", indexGroup, "io", indexOffset, "len", len(readData))
        if indexGroup == 1000 && indexOffset == 1 {
            binary.LittleEndian.PutUint16(readData, 42)
            return ads.NoError
        }

        return ads.NoError
    }
```
## Ads write
```go
    // Custom ads write
    srv.OnWrite = func(indexGroup, indexOffset uint32, writeData []byte) ads.ErrorCode {
        srv.Log().Info("Ads Write", "ig", indexGroup, "io", indexOffset, "len", len(writeData))
        if indexGroup == 1000 && indexOffset == 1 && len(writeData) >= 2 {
            // Example: handle the value the client is writing
            value := binary.LittleEndian.Uint16(writeData)
            srv.Log().Info("Ads Write value", "value", value)
            return ads.NoError
        }

        return ads.NoError
    }
```
## Ads read/write
```go
// Custom ADS ReadWrite
srv.OnReadWrite = func(indexGroup, indexOffset uint32, readData []byte, writeData []byte) ads.ErrorCode {
	srv.Log().Info("Ads ReadWrite", "ig", indexGroup, "io", indexOffset, "readLen", len(readData), "writeLen", len(writeData))

	if indexGroup == 1000 && indexOffset == 3 {
		// Example: use write input to compute response
		var input uint16
		if len(writeData) >= 2 {
			input = binary.LittleEndian.Uint16(writeData)
		}

		result := input * 2 // simple processing

		if len(readData) >= 2 {
			binary.LittleEndian.PutUint16(readData, result)
		}

		return ads.NoError
	}

	return ads.NoError
}
```

## Ads client

The `client` package provides an ADS client modeled after Beckhoff's C#
`TcAdsClient`. It connects through the local AMS router and supports the core
data-access commands (read, write, read/write, state, device info, write
control) plus raw and string "any" helpers — the string ones take the
official length/encoding parameters (`StringEncoding`: ANSI or UTF-16LE for
`WSTRING(n)` symbols, which carry 2n+2 wire bytes).

The client and router speak the official Beckhoff AMS/TCP wire protocol: the
`PortConnect`/`PortClose` router handshake — including the `GetLocalId`
(AMS/TCP 0x1002) request official clients send to discover the router's NetId,
answered with `[0x1002][len=6][netid]` — the 6-byte AMS/TCP + 32-byte AMS
header framing, the standard ADS command IDs and payloads, and the AMS state
flags. As a result the client registers with — and can talk to — a standard
TwinCAT AMS router, and the router accepts official ADS clients and servers.
Following the official model, clients register with `UNFIXEDPORT` (port 0)
and the router assigns them a free dynamic AMS port from the client range
(32768–65534), together with the machine NetId that all local devices share;
devices are told apart by their AMS port.

```go
package main

import (
	"encoding/binary"
	"errors"
	"log"

	"github.com/PeterZerlauth/beckhoff/client"
)

func main() {
	c := client.NewClient()
	defer c.Close()

	// Connect to the ADS device through the local AMS router.
	if err := c.Connect("192.168.1.20.1.1", 25000); err != nil {
		log.Fatal(err)
	}

	// Read the identification and version number of the device.
	info, err := c.ReadDeviceInfo()
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Device: %s v%d.%d.%d",
		info.Name, info.Version.Major, info.Version.Minor, info.Version.Build)

	// Read the state of the device.
	state, err := c.ReadState()
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("AdsState: %d", state.AdsState)

	// Read a value.
	buf := make([]byte, 2)
	if err := c.Read(1000, 1, buf); err != nil {
		log.Fatal(err)
	}
	log.Printf("Value: %d", binary.LittleEndian.Uint16(buf))

	// Write a value, then read it back with a combined read/write.
	if err := c.Write(1000, 5, []byte{0x78, 0x56, 0x34, 0x12}); err != nil {
		log.Fatal(err)
	}

	// Server-side error codes are returned as *client.StatusError.
	if err := c.Read(9999, 0, buf); err != nil {
		var se *client.StatusError
		if errors.As(err, &se) {
			log.Printf("server returned error 0x%04X", uint32(se.Code))
		}
	}
}
```

If the local router uses a non-default `TcpPort`, point the client at it
before connecting (servers have the same `SetRouterAddress` method):

```go
c.SetRouterAddress("127.0.0.1:50000")
```

## Ads device notifications

The client and server implement the official ADS device notification
commands: `AddDeviceNotification` (0x0006), `DeleteDeviceNotification`
(0x0007) and `DeviceNotification` (0x0008, the server push). Register a
notification on an index group/offset and the server pushes samples whenever
the data changes (`AdsTransServerOnCha`) or every cycle time
(`AdsTransServerCycle`):

```go
// Register an on-change notification on a uint16 at (1000, 1).
handle, err := c.AddDeviceNotification(1000, 1, 2,
    ads.AdsTransServerOnCha, 0, 0,
    func(n client.DeviceNotification) {
        fmt.Printf("sample %d at %v: %v\n", n.Handle, n.Timestamp, n.Data)
    })
if err != nil {
    log.Fatal(err)
}
defer c.DeleteDeviceNotification(handle)
```

Notes:

* The handler runs on the client's reader goroutine — do not block on client
  calls that await responses (Read, Write, ...) inside it.
* Samples are pushed in the official **TwinCAT 3 notification-stamp format**:
  `[Length][Stamps]` → per stamp `[FILETIME timestamp][SampleCount]` → per
  sample `[Handle][SampleSize][Data]` (see `ads.BuildNotificationStream`/
  `ads.ParseNotificationStream`). The client accepts both this format and the
  classic single-sample layout, so Go clients and servers interoperate in
  either direction, and official TwinCAT clients receive the format they
  expect. The client converts the FILETIME timestamp to a `time.Time` and
  hands over a copy of the sample data.
* On-change detection compares each new sample against the last one sent;
  writing the same value again does not push. The baseline is snapshotted
  when the notification is registered.
* `maxDelay`/`cycleTime` are sent as 100-nanosecond ticks on the wire — the
  official resolution the C# client marshals its millisecond settings into
  (ms × 10000); the server converts them back.
* Name-based registration (the C# `AddDeviceNotification("MAIN.nCounter", ...)`
  overload) is available through `AddDeviceNotificationByName` when the server
  is a `SymbolicServer` (see [Named symbols](#named-symbols)).
* On-change notifications fire automatically after successful client writes.
  When the **server's own data** changes (a background task updating the
  process image), call `srv.NotifyChange(indexGroup, indexOffset)` after
  modifying it — the Go counterpart of the C# sample's valueChanged-driven
  pushes. The repo's `main.go` demo bumps a counter and toggles a bool every
  second and notifies both, so subscribers see a live change stream.

## Named symbols

A `SymbolicServer` wraps a normal `Server` and adds the official ADS symbol
index groups, so clients can address variables **by name** instead of by raw
index group/offset. Data access is served by the symbol callbacks when set
(`OnReadSymbol`/`OnWriteSymbol`/`OnReadWriteSymbol`), otherwise by the wrapped
server's `OnRead`/`OnWrite` at the symbol's address; every non-symbol command is
handled by the wrapped server exactly as before.

```go
srv := server.NewSymbolicServer(25000, "My ADS Server")

srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
    // ... serve (1,1), (1,5), ... as usual
}

// Map names onto the index group/offsets you already serve.
srv.AddSymbol(server.Symbol{
    Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 5,
    Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
})

srv.Start()
```

Symbols are global server state, so registering them before `Start` (as above)
is the normal path — there is no per-connection event, and every client sees
the same symbol table. If you need a lifecycle hook instead — the Go
counterpart of the C# `TcAdsService.OnInit`/`OnConnected` override — set
`OnStart`; it runs once after `Start` has connected to the router (and never
if the start fails):

```go
srv.OnStart = func() {
    srv.AddSymbol(server.Symbol{
        Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 5,
        Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
    })
}
srv.Start()
```

By default a symbol's data is served by the wrapped server's `OnRead`/`OnWrite`
at the symbol's address. If you would rather handle symbol access explicitly —
for example to serve symbols that have no index group/offset — set the symbol
callbacks; when they are `nil` the server falls back to `OnRead`/`OnWrite`:

```go
srv.OnReadSymbol = func(sym server.Symbol, buf []byte) ads.ErrorCode {
    // sym carries Name, IndexGroup, IndexOffset, Size, DataType, Type, Comment.
    switch sym.Name {
    case "MAIN.nCounter":
        binary.LittleEndian.PutUint32(buf, counter)
    default:
        return ads.DeviceSymbolNotFound
    }
    return ads.NoError
}
srv.OnWriteSymbol = func(sym server.Symbol, data []byte) ads.ErrorCode {
    // ... handle the write; on-change notifications for the symbol's
    // address still fire.
    return ads.NoError
}

// Read-write access in a single command (the C# ReadWrite(variableHandle,
// ...) / PLC-method-call command on ADSIGRP_SYM_VALBYHND). When nil, the
// server falls back to writing then reading with the callbacks above.
srv.OnReadWriteSymbol = func(sym server.Symbol, readBuf, writeData []byte) ads.ErrorCode {
    // ... apply the write, fill readBuf with the result
    return ads.NoError
}
```

The server answers `ADSIGRP_SYM_HNDBYNAME`, `ADSIGRP_SYM_VALBYHND` (Read,
Write **and Read/Write**, plus AddDeviceNotification — the subscription
official clients register for symbol paths), `ADSIGRP_SYM_RELEASEHND` (which
tears down notifications registered on the handle),
`ADSIGRP_SYM_INFOBYNAMEEX` and `ADSIGRP_SYM_VERSION`. The symbol version is a
one-byte counter bumped by every symbol-table change
(`AddSymbol`/`RemoveSymbol`/`ClearSymbols`); the on-change notification
official clients register on it at connect (their
`RegisterSymbolVersionChanged`) fires with the new value. On the client side:

```go
// Discover the server's whole symbol table — the official symbol-upload
// flow (ADSIGRP_SYM_UPLOADINFO + ADSIGRP_SYM_UPLOAD) that TwinCAT XAE and
// Get-TcSymbol use to browse a server.
uploadInfo, err := c.SymbolUploadInfo() // symbol count, blob size, hash
syms, err := c.UploadSymbols()          // []SymbolInfo for every symbol

// Resolve metadata.
info, err := c.SymbolInfoByName("MAIN.nCounter")

// Read / write by name (handle → value → release, the official flow).
buf, err := c.ReadByNameAny("MAIN.nCounter", 4)
err = c.WriteByName("MAIN.nCounter", []byte{0x01, 0x00, 0x00, 0x00})

// Read-write in one command (the C# ReadWrite(variableHandle, ...) overload).
err = c.ReadWriteByName("MAIN.nCounter", readBuf, []byte{0x01, 0x00, 0x00, 0x00})
err = c.ReadWriteByHandle(handle, readBuf, []byte{0x01, 0x00, 0x00, 0x00})

// Read the value marshalled to a Go value matching the symbol's data type
// (the C# AdsClient.ReadValue(ISymbol) counterpart): INT -> int16,
// UDINT -> uint32, REAL -> float32, BOOL -> bool, STRING -> string;
// types without a Go mapping come back as raw []byte.
value, err := c.ReadValue(info) // info from SymbolInfoByName above

// One-step resolve + read + marshal (the C# ReadValue(instancePath)
// counterpart — TwinCAT symbol names are typically fully-qualified, e.g.
// "MAIN.prog.var").
value, err = c.ReadValueByName("MAIN.nCounter")

// Typed variants with a compile-time type (the C# ReadValue<T>(ISymbol) /
// ReadValue<T>(instancePath) counterparts); a mismatched type is an error,
// not a panic. They are package-level functions rather than methods, because
// the minimum supported Go version (1.26) has no generic methods — the
// client is passed explicitly.
counter, err := client.ReadValueAs[uint32](c, info)
counter, err = client.ReadValueByNameAs[uint32](c, "MAIN.nCounter")

// Write a Go string to a STRING/WSTRING symbol, encoded per the symbol's
// data type and truncated to its size (the write-side counterpart of
// ReadValue): STRING -> raw bytes + NUL, WSTRING -> UTF-16LE + NUL code unit.
err = c.WriteString(info, "hello")
err = c.WriteStringByName("MAIN.sGreeting", "hello")
err = sym.WriteString("hello") // cached-symbol variant

// Lower-level handle access, if you want to reuse a handle across calls.
handle, err := c.SymbolHandleByName("MAIN.nCounter")
err = c.ReadByHandle(handle, buf)
err = c.ReleaseSymbolHandle(handle)

// Or let the client cache the handle for you: NewSymbol resolves the name
// once, and every Read/Write/Value after the first costs a single round trip
// instead of the three-round-trip handle flow.
sym, err := c.NewSymbol("MAIN.nCounter")
value, err = sym.Value()
err = sym.Release() // free the server-side handle when done

// Register a notification by name.
handle, err = c.AddDeviceNotificationByName("MAIN.nCounter",
    ads.AdsTransServerOnCha, 0, 0, func(n client.DeviceNotification) { ... })

// Watch the symbol version (the official RegisterSymbolVersionChanged
// counterpart): the handler fires — with the new version byte as sample
// data — whenever the server's symbol table changes. Official clients set
// this watch up at connect to detect symbol-table changes.
handle, err = c.RegisterSymbolVersionChanged(func(n client.DeviceNotification) { ... })
```

`server.Symbol` and `client.SymbolInfo` are the same record, shared through
the `symbol` package — which also holds the `AdsSymbolEntry` wire codec
(`BuildEntry`/`ParseEntry`), the symbol-name wire format, and value
marshalling in both directions (`DecodeValue` / `EncodeString`,
`EncodeWString`) — so symbol metadata and string encodings are consistent
between client and server.

Symbol names are matched exactly (case-sensitive). A plain `Server` does not
serve symbol commands; use `SymbolicServer` when you need name-based access.

## Contributing

Contributions are welcome and appreciated — especially since this is an experimental ADS server implementation.

### Ways to contribute

- Improve protocol compatibility with TwinCAT ADS
- Add Linux/standalone AMS router
- Implement missing ADS features (symbol file upload/download, SUMUP reads)
- Extend client-side tooling for testing
- Fix edge cases in packet parsing or error handling
- Improve logging, debugging, and tracing
- Add unit and integration tests

