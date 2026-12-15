# Roadmap

Open and planned work toward feature parity with the official Beckhoff C# ADS
stack (`TwinCAT.Ads` / `TwinCAT.Ads.Server`, 7.0.453). Shipped items live in
the git history and, for the sample repo, in its `IMPROVEMENTS.md`; this file
tracks what is **not** implemented yet. Gaps were established by comparing
the Go packages against the official 7.0.453 C# stack.

## Sum Commands — batch symbol read/write

**Status: not implemented, not tested.**

The official stack bundles several symbol accesses into a single ADS request
("sum commands"): `SumSymbolRead` / `SumSymbolWrite` (symbolic, path-based)
and `SumHandleRead` / `SumHandleWrite` (handle-based) accept a collection of
symbols and read or write them all in one round trip
([Infosys](https://infosys.beckhoff.com/english.php?content=../content/1033/tcadsnetref/7313713291.html&id=)).
Today the Go client only offers single-symbol operations
(`Read` / `Write` / `ReadByName` / `ReadByHandle` / `Symbol.ReadWrite`), so
reading *k* symbols costs *k* request/response cycles.

### Wire format (from `TwinCAT.Ads` 7.0.453)

A sum command is a single `ReadWrite` to a **reserved index group**:

| Mode | Index group |
|---|---|
| Sum read | `0xF080` |
| other sum modes | `0xF081` … `0xF086` |

with `indexOffset` = number of entries and a marshalled per-entry header list
in the payload — each entry `[indexGroup u32][indexOffset u32][length …]`
followed by its data — so the server can walk the sub-operations. The
TwinCAT runtime server implements these groups; an official client that is
rejected **falls back to discrete sub-commands** (`OnFallbackAsync`). The Go
stack would need the same two halves:

* **client** — build the `0xF080` batch and fall back to per-symbol ops when
  the server rejects the index group;
* **server** — recognise `0xF080` (and siblings), execute the sub-entries
  against local symbols, and marshal the combined response.

### Proposed Go shape — a list of Symbols

The client already resolves a cached `*Symbol` (handle + `SymbolInfo`). The
natural API takes a list of them:

```go
// SumRead reads the values of the given symbols in a single batch request,
// falling back to individual reads when the server rejects the sum command.
values, err := c.SumRead(symA, symB, symC) // values[i] <-> syms[i]

// SumWrite writes each symbol's data in one batch request.
err := c.SumWrite(symA, symB, symC)
```

Under the hood each `*Symbol` contributes a handle-based sub-entry; the batch
is one `ReadWrite` to `0xF080`. A lower-level `SumReadEntries([]SumEntry)`
(explicit index group/offset pairs) can follow for callers that do not want a
resolved `*Symbol`. Typed (de)marshalling of the returned bytes still depends
on the type system below.

## Client feature gaps

### Device state-change events

**Status: missing.** Official `RegisterAdsStateChangedAsync` /
`IAdsStateChangedProvider` raise an event whenever the target's ADS state
changes (e.g. a controller moving into Config or BSOD). The Go client only
has the one-shot `ReadState` / `WriteControl`; there is no subscription.

### Data-type upload / type system

**Status: missing (tracked as B5 in the ads repo).** `ReadDataType` and
`ADSIGRP_SYM_DT_UPLOAD` (`0xF00E`, constant present in `ads`, unused) return
struct/array/enum type descriptions. Go symbols are flat name→address records
today; values come back as raw bytes. Prerequisite for meaningful typed
access and bulk subscriptions.

### Typed value read/write

**Status: missing.** Official `ReadValue<T>` / `WriteValue<T>` marshal to and
from .NET types. Go `ReadValue` returns raw `any` (bytes); there is no typed
codec. Depends on the data-type upload above.

### Reconnection (Resurrect)

**Status: missing.** Official `ResurrectAsync` re-establishes a dropped
connection and re-applies registrations. The Go client closes on link loss and
relies on the caller to dial again; there is no automatic resurrect.

### Router state and router notifications

**Status: missing.** Official `RouterState` / `IRouterNotificationProvider`
expose the router's own status and push router notifications to the client.
The Go *router* package exists, but a Go *client* cannot query router state or
subscribe to router notifications.

### Server capabilities

**Status: missing.** Official `Capabilities` / `AccessCapabilities` report
what the target supports (notification modes, data types, …). No Go equivalent.

### Symbol-server access

**Status: missing.** Official `SymbolServer` (`ISymbolServer`) gives a client
a view of the target's symbol server (symbol upload, data types, device
info). The Go client has individual upload calls (`UploadSymbols`,
`UploadInfo`) but no `SymbolServer` abstraction.

### Typed device notifications

**Status: missing.** Official `AddDeviceNotificationEx` accepts an `AnyType`
and argument list for typed pushes. The Go `AddDeviceNotification` /
`AddDeviceNotificationByName` are `dataSize`-based (raw bytes).

## Server feature gaps

The official C# *server* library (`TwinCAT.Ads.Server`) is raw-command-centric
— the Go `SymbolicServer` already serves symbol tables, RPC and notifications
more fully than the client packages expose. The remaining gaps:

### Server-initiated WriteControl

**Status: missing.** Official `AdsServer.WriteControlRequestAsync` lets the
server *initiate* a WriteControl toward a client (e.g. to announce a state
transition). The Go server only *answers* an incoming `CmdWriteControl`
(`handleWriteControl`); it cannot drive one.

### Connection-state-change event

**Status: partial.** The Go server has `OnClientDisconnect` (B9). The official
`ServerConnectionStateChanged` is a broader event (connect/disconnect/error
transitions); worth aligning if the disconnect hook grows.

## Known test issues

### Router-to-router simultaneous-dial convergence race

`TestTwoRouterEndToEnd` (router/remote_test.go) failed intermittently: when
two Go routers are configured with each other as a remote and start at the
same moment, both dial simultaneously and each side's *outgoing* dial can win
adoption while the *incoming* connection is rejected first-wins — tearing
both links down. Recovery then waits for the retry loop's health interval
(5 s), longer than the test's convergence window, so the test failed with
"remote route not established".

The test is now deterministic (routers are started sequentially so one dial
wins uncontested), but the underlying race remains in the production code:
a simultaneous-dial pair can lose both links and stay dark until the health
interval expires. Worth fixing — e.g. keep both candidate connections alive
until one hello/adopt decisively wins, or shorten the post-failure re-check.

## See also

* Secure remote connections (fingerprint-pinned TLS on router-to-router
  links) and AMS/UDP broadcast discovery are designed and in progress — see
  `router/README.md` and `specs/README.md`.
* The broader C#↔Go parity checklist (nested instance paths, XAE
  symbol-upload validation, sample-repo hygiene, …) is tracked in the ads
  sample repo's `IMPROVEMENTS.md`.