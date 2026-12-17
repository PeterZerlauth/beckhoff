# ADS Client (Go)

The `client` package provides an ADS client modeled after Beckhoff's C#
`TcAdsClient`. It connects through the local AMS router (see the
[router README](../router/README.md)) and supports the core data-access
commands (read, write, read/write, state, device info, write control) plus raw
and string "any" helpers — the string ones take the official length/encoding
parameters (`StringEncoding`: ANSI or UTF-16LE for `WSTRING(n)` symbols, which
carry 2n+2 wire bytes).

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

## Example

```go
package main

import (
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
	value, err := c.ReadUINT(1000, 1)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Value: %d", value)

	// Write a value, then read it back with a combined read/write.
	if err := c.Write(1000, 5, []byte{0x78, 0x56, 0x34, 0x12}); err != nil {
		log.Fatal(err)
	}

	// Server-side error codes are returned as *client.StatusError.
	if _, err := c.ReadUINT(9999, 0); err != nil {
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

The client implements the official ADS device notification commands:
`AddDeviceNotification` (0x0006), `DeleteDeviceNotification` (0x0007) and
`DeviceNotification` (0x0008, the server push). Register a notification on an
index group/offset and the server pushes samples whenever the data changes
(`AdsTransServerOnCha`) or every cycle time (`AdsTransServerCycle`):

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
* Name-based registration (the C# `AddDeviceNotification("MAIN.nCounter", ...)`
  overload) is available through `AddDeviceNotificationByName` when the server
  is a `SymbolicServer` (see [Named symbols](#named-symbols) below). Like the
  official client, it resolves the name to a symbol handle and registers on
  `ADSIGRP_SYM_VALBYHND` — official servers reject notifications on a
  symbol's raw data area with `0x0701`. The symbol handle is held until
  `DeleteDeviceNotification` releases it.
* Pair notifications by **(handle, value)**, not by arrival order: official
  servers may emit extra or out-of-band samples around registration and
  change detection (measured: 4 pushes for 3 writes), and a push can arrive
  before the triggering write's response returns. The Go server pushes
  exactly once per change.
* **Bulk subscriptions**: `SubscribeAll(mode, maxDelay, cycleTime, handler)`
  enumerates the server's symbol table and registers one notification per
  symbol (raw address, one round trip each), skipping RPC method entries;
  `UnsubscribeAll(handles)` tears the set down. A registration failure
  midway rolls the whole set back. Raw-address registration targets Go
  servers — official servers reject notifications on a symbol's raw data
  area, so subscribe per symbol with `AddDeviceNotificationByName` against
  those.
* **Delivery jitter**: under cyclic push load the Go client shows ~0.4 ms
  inter-arrival jitter at 100 Hz (~0.13 ms at 1 kHz), while the official C#
  client measures ~0.5 µs against the same server. This is the Go runtime's
  wake-from-idle latency for the reader goroutine — inherent to goroutine-based
  I/O and not reducible by delivery or allocation tuning. See the
  [benchmark observations](../specifications/undocumented_specs.md#57-typed-notifications-and-timing).

The server side of notifications (on-change detection, `NotifyChange`, cyclic
push) is documented in the [server README](../server/README.md).

## Device state-change events

`RegisterStateNotification` subscribes to the server's ADS state changes (the
official `RegisterAdsStateChangedAsync` flow): the handler receives the new
`StateInfo` whenever the state changes.

```go
handle, err := c.RegisterStateNotification(func(info client.StateInfo) {
    log.Printf("state: %v (device word %#04x)", info.AdsState, info.DeviceState)
})
// ...
c.DeleteDeviceNotification(handle) // unsubscribe
```

Like the official client, the handler only fires on actual changes — the
subscription collapses duplicate pushes. The server triggers the pushes via
`SetState`/`SetDeviceState` or a `WriteControl` request. Wire format:
[specifications/router_specs.md](../specifications/router_specs.md) §3.4;
the device-state notification target in
[specifications/undocumented_specs.md](../specifications/undocumented_specs.md) §5.2.

## Reconnection (Resurrect)

Servers drop device notifications when a client's route disappears — after a
link loss or a server restart the old notification handles are invalid.
`Resurrect` re-establishes the connection (re-dialling the last address when
the client is disconnected) and re-applies every active registration —
device, by-name and state notifications:

```go
mapping, err := c.Resurrect()
// mapping maps each old server-assigned notification handle to its fresh
// one; pass the new handles to DeleteDeviceNotification.
```

Symbol-handle caches are dropped: by-name operations and cached `Symbol`
handles re-resolve on next use — a cached handle the server rejects is
re-acquired and the operation retried once. Every registration is re-applied
even if one fails; the first error is returned after the attempt. Calling
`Resurrect` on a healthy connection re-registers the subscriptions a second
time — it is meant for recovery after a link loss or a server restart, not
as a refresh.

## Named symbols

When the server is a `SymbolicServer` (see the
[server README](../server/README.md)), the client can address variables
**by name**:

```go
// Discover the server's whole symbol table — the official symbol-upload
// flow (ADSIGRP_SYM_UPLOADINFO + ADSIGRP_SYM_UPLOAD) that TwinCAT XAE and
// Get-TcSymbol use to browse a server.
uploadInfo, err := c.SymbolUploadInfo() // symbol count, blob size
symbols, err := c.UploadSymbols()          // []SymbolInfo for every symbol

// Migrate a table into another server: upload it from one, download it
// into the other (ADSIGRP_SYM_DOWNLOAD — a Go-stack convention, the upload
// format mirrored back; same-name entries are replaced).
err = c.DownloadSymbols(symbols)

// Download the server's data type table (ADSIGRP_SYM_DT_UPLOAD) — struct,
// array and enum descriptions, chunked with the official entry-resume
// offsets for blocks too large for one read — and the loader-style cache:
// after an upload, Symbols()/DataTypes() serve the lists without another
// round trip (the symbol-loader pattern).
dataTypes, err := c.UploadDataTypes() // []*symbol.DataTypeEntry
symbols = c.Symbols()                 // cached from UploadSymbols
dataTypes = c.DataTypes()             // cached from UploadDataTypes

// Resolve metadata.
info, err := c.SymbolInfoByName("MAIN.nCounter")

// Read / write by name (the first call resolves the name to a symbol
// handle and caches it; later calls cost a single round trip — see below).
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
// the minimum supported Go version (1.24) has no generic methods — the
// client is passed explicitly.
counter, err := client.ReadValueAs[uint32](c, info)
counter, err = client.ReadValueByNameAs[uint32](c, "MAIN.nCounter")

// Write a Go string to a STRING/WSTRING symbol, encoded per the symbol's
// data type and truncated to its size (the write-side counterpart of
// ReadValue): STRING -> raw bytes + NUL, WSTRING -> UTF-16LE + NUL code unit.
err = c.WriteString(info, "hello")
err = c.WriteStringByName("MAIN.sGreeting", "hello")
err = symbol.WriteString("hello") // cached-symbol variant

// Lower-level handle access, if you want to reuse a handle across calls.
handle, err := c.SymbolHandleByName("MAIN.nCounter")
err = c.ReadByHandle(handle, buf)
err = c.ReleaseSymbolHandle(handle)

// Or let the client cache the handle for you: NewSymbol resolves the name
// once, and every Read/Write/Value after the first costs a single round trip
// instead of the three-round-trip handle flow.
symbol, err := c.NewSymbol("MAIN.nCounter")
value, err = symbol.Value()
err = symbol.Release() // free the server-side handle when done

// Register a notification by name.
handle, err = c.AddDeviceNotificationByName("MAIN.nCounter",
    ads.AdsTransServerOnCha, 0, 0, func(n client.DeviceNotification) { ... })

// Watch the symbol version (the official RegisterSymbolVersionChanged
// counterpart): the handler fires — with the new version byte as sample
// data — whenever the server's symbol table changes. Official clients set
// this watch up at connect to detect symbol-table changes. (The official
// C# client drops the first push after connect — trigger two changes to
// see it fire; Go clients receive every push.)
handle, err = c.RegisterSymbolVersionChanged(func(n client.DeviceNotification) { ... })
```

**Name-handle cache**: the `*ByName` convenience operations cache the
`name → symbol handle` resolution per client, so a repeated read or write
costs the single `ADSIGRP_SYM_VALBYHND` request a held handle needs instead
of the three-round-trip resolve → access → release flow (measured: ~1 round
trip vs ~3). The cache self-heals like the official client's handle cache:
when the server rejects a cached handle (`0x0703`/`0x0710`/`0x0711` — what a
symbol-table change produces), the entry is dropped, the name re-resolved
and the operation retried once. Cached handles live until the client is
discarded or the server reports them stale; `SymbolHandleByName`/
`ReleaseSymbolHandle` remain the explicit-lifecycle path and
`AddDeviceNotificationByName` holds its own handle until the notification
is deleted. Proactive invalidation is possible through
`RegisterSymbolVersionChanged`, but the retry path makes it unnecessary for
correctness.

`server.Symbol` and `client.SymbolInfo` are the same record, shared through
the `symbol` package — which also holds the `AdsSymbolEntry` wire codec
(`BuildEntry`/`ParseEntry`), the symbol-name wire format, and value
marshalling in both directions (`DecodeValue` / `EncodeString`,
`EncodeWString`) — so symbol metadata and string encodings are consistent
between client and server.

Symbol names are matched exactly (case-sensitive).

## RPC method invocation

`InvokeRpcMethod` invokes a PLC method (the Go counterpart of the C#
`AdsClient.InvokeRpcMethod`). The method is addressed by the official RPC
access path `<symbolPath>#<methodName>` — the name a `TcRpcEnable` method
carries in the symbol table. The path resolves to a variable handle through
the cached-handle flow, and the call is a `Read/Write` command on
`ADSIGRP_SYM_VALBYHND` — the same wire commands the official client sends:

```go
// M_Add(a, b int32) int32 — layout application-defined (no type system).
in := make([]byte, 8)
binary.LittleEndian.PutUint32(in[0:4], 20)
binary.LittleEndian.PutUint32(in[4:8], 22)
out := make([]byte, 4)
if err := c.InvokeRpcMethod("MAIN", "M_Add", out, in); err != nil {
    return err
}
sum := binary.LittleEndian.Uint32(out) // 42
```

`writeData` carries the marshalled in-parameters; `readBuf` must be sized
for the method's signature and is filled with the marshalled out-parameters +
return value. The server side registers matching methods with
`SymbolicServer.AddRpcMethod` (see the [server README](../server/README.md)).

Properties use the official `RpcInvokeParser` convention: a `__get`/`__set`
prefixed method name (case-insensitive) addresses the property symbol
`<symbolPath>#<Name>` — the prefix is stripped from the access path. Both
accessors share that one path; get and set are told apart by the write data:

```go
// Read the property.
value, err := c.InvokeRpcMethod("fb", "__getSetpoint", readBuf, nil)

// Write the property (the handler may read the new value back).
err = c.InvokeRpcMethod("fb", "__setSetpoint", readBuf, valueBytes)
```

## Sum commands (batch symbol access)

`SumRead` / `SumWrite` bundle symbol accesses into single batch requests
(official sum commands, ADSIGRP_SUMUP_READ/WRITE): reading *k* symbols costs
one round trip instead of *k*.

```go
// Resolve the symbols once (cached handles — see Named symbols).
symbolA, err := c.NewSymbol("MAIN.nValue")
symbolB, err := c.NewSymbol("MAIN.nCounter")

// Batch read: values[i] <-> symbols[i]. A failed entry's slot is nil and its
// result code lands in res.Errors[i]; res.Result is the first entry error
// (NoError when every entry succeeded).
res, err := c.SumRead(symbolA, symbolB)

// Batch write: values[i] is written to symbols[i].
res, err = c.SumWrite([]*client.Symbol{symbolA, symbolB}, [][]byte{vA, vB})
```

When the server rejects the sum command, the client falls back to individual
reads/writes automatically; per-entry failures are reported in the result
instead of as an error. Batches larger than one ADS packet travel as several
sum requests. Wire format and server side:
[specifications/undocumented_specs.md](../specifications/undocumented_specs.md) §6.8.

The batch path is gated by the client's access capabilities (the official
`AccessCapabilities` enum): `SetAccessCapabilities` turns the
`AccessSumCommandRead`/`AccessSumCommandWrite` flags off to force individual
accesses — the same fallback a server rejection triggers. The default keeps
every path active (`AccessDefault`).

Symbols held in a map work too — `SumReadMap` / `SumWriteMap` batch by
sorted key and return the per-symbol results keyed by the same keys:

```go
res, err := c.SumReadMap(map[string]*client.Symbol{
    "value":   symbolValue,
    "counter": symbolCounter,
})
// res["value"].Err / res["value"].Data — keyed by the map keys.
```
