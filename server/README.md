# ADS Server (Go)

An experimental in-memory **Beckhoff ADS server** written in Go, for testing,
simulation, and development without requiring a real PLC.

It provides the core ADS commands (Read, Write, ReadWrite, Read Device Info,
Read State, Write Control), device notifications in the official TwinCAT 3
notification-stamp format, and — via `SymbolicServer` — named symbol access
with symbol-table upload and a symbol-version watch.

The server connects through the local AMS router (see the
[router README](../router/README.md)); clients use the
[client package](../client/README.md) or official TwinCAT tooling.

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

If the local router uses a non-default `TcpPort`, point the server at it
before starting (clients have the same `SetRouterAddress` method):

```go
srv.SetRouterAddress("127.0.0.1:50000")
```

## Data access callbacks

### Ads read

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

### Ads write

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

### Ads read/write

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

## Ads device notifications

The server implements the official ADS device notification commands:
`AddDeviceNotification` (0x0006), `DeleteDeviceNotification` (0x0007) and
`DeviceNotification` (0x0008, the server push). Register a notification on an
index group/offset and the server pushes samples whenever the data changes
(`AdsTransServerOnCha`) or every cycle time (`AdsTransServerCycle`):

* On-change detection compares each new sample against the last one sent;
  writing the same value again does not push. The baseline is snapshotted when
  the notification is registered.
* On-change notifications fire automatically after successful client writes.
  When the **server's own data** changes (a background task updating the
  process image), call `srv.NotifyChange(indexGroup, indexOffset)` after
  modifying it — the Go counterpart of the C# sample's valueChanged-driven
  pushes. The repo's `main.go` demo bumps a counter and toggles a bool every
  second and notifies both, so subscribers see a live change stream.
* `maxDelay`/`cycleTime` arrive as 100-nanosecond ticks on the wire — the
  official resolution the C# client marshals its millisecond settings into
  (ms × 10000); the server converts them back.
* Samples are pushed in the official **TwinCAT 3 notification-stamp format**:
  `[Length][Stamps]` → per stamp `[FILETIME timestamp][SampleCount]` → per
  sample `[Handle][SampleSize][Data]` (see `ads.BuildNotificationStream`/
  `ads.ParseNotificationStream`). The client accepts both this format and the
  classic single-sample layout, so Go clients and servers interoperate in
  either direction, and official TwinCAT clients receive the format they
  expect.

Name-based registration (the C# `AddDeviceNotification("MAIN.nCounter", ...)`
overload) is served by `SymbolicServer` (see [Named symbols](#named-symbols)
below).

## Device state notifications

The server reports its ADS state and device state word to `ReadState` and
`WriteControl` requests, and pushes them to registered device notifications on
the reserved `ADSIGRP_DEVICE_DATA (0xF100)` group — the official
state-change flow (`RegisterAdsStateChangedAsync` on the C# side).

```go
srv := server.NewServer(48898, "PLC-1")
srv.SetState(ads.STATE_RUN)          // reported to ReadState, fires watchers
srv.SetDeviceState(0x1234)           // the device word alongside the state
// ...
srv.SetState(ads.STATE_CONFIG)       // pushes [STATE_CONFIG, 0x1234] to
                                     // IgrpDeviceData watchers
```

`SetState`/`SetDeviceState` and an incoming `WriteControl` (official layout
`[adsState u16][deviceState u16][length u32]`; the device word is optional)
fire on-change watchers of the state group. A `WriteControl` with an
out-of-range state is rejected and pushes nothing. Wire format:
[specifications/README.md](../specifications/README.md) §5.

## Client disconnect lifecycle

Set `srv.OnClientDisconnect` to learn when a client that talked to this
server disconnects:

```go
srv.OnClientDisconnect = func(netId ams.NetId, port uint16) {
    log.Printf("client %v:%d gone", netId, port)
}
```

Two things happen when the Go router announces a disconnect with a router
note (command `0x1004`, note type `RouterNotePeerClosed` — a **Go-stack
extension**: official routers never send these notes, so everything degrades
gracefully without them):

* The disconnecting client's device notifications are **reaped
  automatically** — otherwise they would keep pushing samples (and burning
  cycle tickers) towards a dead AMS address forever. The reap runs before
  the hook fires, so when user code runs the orphaned registrations are
  already gone. Notifications of other, still-connected clients are
  untouched.
* The `OnClientDisconnect` hook fires with the peer's AMS identity. It runs
  on the connection's reader goroutine and must not block.

Against an official router the hook simply never fires — use it for
per-client bookkeeping (sessions, subscriptions owned by a connection), not
as a correctness-critical path.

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
callbacks; when they are `nil` the server falls back to `OnRead`/`OnWrite`.
The same selection serves device notifications registered on a symbol handle
(`AddDeviceNotification` on `ADSIGRP_SYM_VALBYHND` — the subscription official
clients register for symbol paths): their samples are read through
`OnReadSymbol` when it is set, otherwise through `OnRead` at the symbol's
address, so a server that only provides symbol callbacks still pushes:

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
tears down notifications registered on the handle), `ADSIGRP_SYM_UPLOADINFO`,
`ADSIGRP_SYM_UPLOAD` (the symbol-table upload official tooling uses to browse
a server), `ADSIGRP_SYM_UPLOADINFO2` and `ADSIGRP_SYM_DT_UPLOAD` (the data
type table — see below), `ADSIGRP_SYM_DOWNLOAD` (the reverse: a client writes
a table — the upload format mirrored back — and the server fills its symbol
table with it, a Go-stack convention for migrating tables between Go
servers), `ADSIGRP_SYM_INFOBYNAMEEX` and `ADSIGRP_SYM_VERSION`. The symbol
version is a one-byte counter bumped by every symbol-table change
(`AddSymbol`/`RemoveSymbol`/`ClearSymbols`); the on-change notification
official clients register on it at connect (their
`RegisterSymbolVersionChanged`) fires with the new value.

Alternatively, attach the value to the symbol record itself — no callbacks
needed: reads on the symbol handle are served from `Symbol.Value`, and
writes land in place (the slice aliases the backing array, so a caller
holding it sees every write; a read longer than the value is zero-padded, a
write larger than it fails):

```go
srv.AddSymbol(server.Symbol{
    Name: "MAIN.nValue", Size: 2, DataType: ads.DtInt16, Type: "INT",
    Value: []byte{42, 0}, // handle-based reads serve the value from here
})
```

Symbol callbacks (`OnReadSymbol`/`OnWriteSymbol`/`OnReadWriteSymbol`) still
take precedence; the attached value beats the `OnRead`/`OnWrite` at the
symbol's address. Device notifications registered on a symbol handle sample
the attached value when no symbol callback is set.

Data types — the struct/array/enum descriptions typed clients browse — are
registered with `AddDataType` and served over `ADSIGRP_SYM_DT_UPLOAD`,
advertised through the version-3 upload info record (`UploadDataTypes` on
the client reads them):

```go
srv.AddDataType(&symbol.DataTypeEntry{
    EntryName: "ST_POINT", TypeName: "ST_POINT", BaseTypeID: ads.DtBigType,
    Size: 8, Flags: symbol.DataTypeFlagDataType,
    SubItems: []*symbol.DataTypeEntry{
        {EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4},
        {EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 32},
    },
})
```

Symbol names are matched exactly (case-sensitive). A plain `Server` does not
serve symbol commands; use `SymbolicServer` when you need name-based access.

The client-side helpers for all of this (symbol discovery, read/write by name,
typed value reads) are documented in the [client README](../client/README.md).

## RPC methods

`SymbolicServer` can serve PLC method calls (methods marked `TcRpcEnable` in
TwinCAT): `AddRpcMethod` registers a method under the official access path
`<instancePath>#<methodName>`. The method is a regular symbol as far as the
wire is concerned — `ADSIGRP_SYM_HNDBYNAME` resolves the access path like any
other name, and the `Read/Write` command on `ADSIGRP_SYM_VALBYHND` (the
command the official `InvokeRpcMethod` sends) is served by the handler: the
write data carries the marshalled in-parameters, the response buffer is
filled with the marshalled out-parameters + return value.

```go
srv.AddRpcMethod("MAIN", "M_Add", func(readBuf, writeData []byte) ads.ErrorCode {
    if len(writeData) < 8 || len(readBuf) < 4 {
        return ads.DeviceInvalidSize
    }
    a := binary.LittleEndian.Uint32(writeData[0:4])
    b := binary.LittleEndian.Uint32(writeData[4:8])
    binary.LittleEndian.PutUint32(readBuf, a+b)
    return ads.NoError
})
```

This module has no type system, so the parameter layout is
application-defined on both ends: size the buffers for the method's
signature and marshal the bytes yourself (the same bytes a client passes to
`InvokeRpcMethod`). A plain read or write on the method's handle dispatches
to the handler as well (empty in-parameters / nil response buffer). The
method appears in symbol uploads as an opaque `ADST_BIGTYPE` entry named
`MAIN#M_Add` with no raw address; device notifications on RPC methods are
not supported.

Properties follow the official `RpcInvokeParser` convention: a methodName
prefixed with `__get`/`__set` (case-insensitive) registers the property
symbol `<instancePath>#<Name>` — the prefix is stripped, so the Go server
exposes the same names a real PLC does. Since both accessors share that one
path, a property is ONE handler that tells get from set by the write data:

```go
var setpoint uint32
srv.AddRpcMethod("fb", "Setpoint", func(readBuf, writeData []byte) ads.ErrorCode {
    if len(writeData) == 0 {
        // Get: return the current value.
        binary.LittleEndian.PutUint32(readBuf, setpoint)
        return ads.NoError
    }
    // Set: consume the value, read the new value back.
    setpoint = binary.LittleEndian.Uint32(writeData)
    binary.LittleEndian.PutUint32(readBuf, setpoint)
    return ads.NoError
})
```

## Sum commands (batch symbol access)

`SymbolicServer` serves the official sum commands — batch read/write requests
to the reserved index groups ADSIGRP_SUMUP_READ (0xF080) and
ADSIGRP_SUMUP_WRITE (0xF081) — so clients can read or write many symbols in a
single round trip. Entries address symbols by handle (ADSIGRP_SYM_VALBYHND) or
raw memory; every entry gets its own result code and one failing entry does
not abort the batch. The remaining sum groups (read/write batches, extended
reads, notification batches) are answered with `DeviceServiceNotSupported`,
which makes official clients fall back to discrete sub-commands. Wire format
and client side: [specifications/README.md](../specifications/README.md) §6.
