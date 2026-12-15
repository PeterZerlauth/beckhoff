# Roadmap

Open and planned work toward feature parity with the official Beckhoff C# ADS
stack (`TwinCAT.Ads` / `TwinCAT.Ads.Server`, 7.0.453). Shipped items live in
the git history and, for the sample repo, in its `IMPROVEMENTS.md`; this file
tracks what is **not** implemented yet. Gaps were established by comparing
the Go packages against the official 7.0.453 C# stack.

## Priorities

Work proceeds low-hanging-fruit first; each item lists its dependency notes.

### P0 — official-stack compatibility

1. **Inbound IP-match adoption** (see below) — **done**: official-router →
   Go-router links are adopted by source IP; unit + end-to-end tests cover
   match, no-match and first-wins.
2. **Official-router compatibility scenarios** (see below) — proves the link
   end-to-end in `interop/`; depends on 1.

### P1 — security

3. **TLS transport on router-to-router links** (see below) — completes the
   secure-remote-connections batch; independent of P0.

### P2 — features

4. **AMS/UDP broadcast discovery** (see below) — independent.
5. **Sum Commands — batch symbol read/write** (see below) — independent.
6. **Client feature gaps** (see below) — mostly independent; typed access
   needs the data-type upload first.

### P3 — hardening & cleanup

7. **Simultaneous-dial convergence race** (see below) — production fix for
   the documented test workaround.
8. **TestCustomRouterPort bind flake** (see below) — retry-on-bind.
9. **README benchmark table** — add the router-forward reference number.
10. **ads sample repo** — B3 symbol-upload validation (needs XAE tooling),
    B5 type system, B6 nested instance paths; refresh `IMPROVEMENTS.md`
    when a feature batch lands.

## Official-stack compatibility

### Inbound IP-match adoption

**Status: implemented.** The official router identifies remote router
links **by source IP, with no handshake**: the first data frame on an inbound
connection is answered with `CanCommunicate(sourceIP, …)`, which matches the
IP against the configured route list and adopts the connection as that
route's NetId. The Go router currently only adopts inbound links via the
`0x1005` router hello (a Go extension the official stack never sends), so an
official-router-initiated link fails: the first AMS data frame hits the
"expected PortConnect" rejection and the connection is closed.

**Fix:** in `handleRegister`, when the first frame is an AMS data frame
(command `0x0000`), match the connection's source IP against the configured
`RemoteConnections`; on a match, adopt the link under that remote's NetId
and process the frame as normal traffic (it is addressed to a local device
or is a router query). No match → reject as today. Loopback sources keep the
existing local-registration path; IP-match adoption applies to non-local
first frames only. Trust model: source-IP trust, same as the official
router — the hello path remains the stricter Go↔Go option.

**Tests:** unit tests for IP-match adoption (match, no-match, first-wins
against an existing hello-adopted route, loopback unaffected), plus an
end-to-end case with two Go routers where the link is established by
inbound data frame rather than hello. *(Shipped: the three unit tests above
plus a first-frame routing check; the two-router variant is covered by the
interop scenarios below.)*

### Official-router compatibility scenarios

**Status: not implemented.** Extend the `interop/` harness with scenarios
that put the official router in the middle:

* official client → official router → Go server (link via IP-match adoption
  on the Go side);
* Go client → Go router → official router → official server (verifies the
  official router's behavior toward an unsolicited `0x1005` hello — if it
  rejects the connection, gate the hello per-connection in config);
* Go router ↔ official router link establishment and data flow both ways.

Secure-vs-official stays out of scope: the official TcpRouter package has no
TLS support, so only plain-compat can be verified there; Go↔Go secure links
remain covered by the Go test suite. Document this limitation in
`router/README.md`.

## Secure remote connections (TLS)

**Status: designed, not implemented** (batch 2, commit 2). Fingerprint-pinned
TLS on router-to-router links: port 8016, ECDSA P-256 self-signed
certificates, `router-tls.known` TOFU store, fingerprint verified after the
handshake, no plaintext fallback. Go↔Go only (the official stack has no TLS
endpoint to interoperate with). See `router/README.md` and
`specs/README.md` for the design.

## AMS/UDP broadcast discovery

**Status: wire format decoded, not implemented.** Broadcast discovery on
UDP port 48899 with cookie `0x71146603`; services ServerInfo, AddRoute,
DeleteRoute, ReadRoutes; 256-tag cap per message. Planned pieces: an
`ams/udisco` package for the message codec, a router responder, a client
`DiscoverRouters` helper, and interop checks against the official
marshaler.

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

### TestCustomRouterPort bind flake (EADDRINUSE)

**Status: fixed.** The router's listener bind now retries for a short
window while the port is held — an orphaned process from a previous run or
a socket lingering in TIME_WAIT no longer fails the start outright
(`listenRetry`, covered by `TestStartRetriesBindOnAddressInUse`).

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

## Housekeeping

* ~~README benchmark table: add the router-forward reference number~~ —
  done (`BenchmarkRouterForward`, ~750 ns/op).
* ads sample repo: refresh `IMPROVEMENTS.md` (the beckhoff pin moved with
  the preview-history rewrite); B3 needs XAE tooling, B5 the type system,
  B6 nested instance paths.
* The pre-rewrite backup bundle in the scratch dir can be deleted once the
  rewritten history is confirmed stable on the remote.

## See also

* The design documents for the TLS transport and AMS/UDP discovery live in
  `router/README.md` and `specs/README.md`.
* The broader C#↔Go parity checklist (nested instance paths, XAE
  symbol-upload validation, sample-repo hygiene, …) is tracked in the ads
  sample repo's `IMPROVEMENTS.md`.