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
2. **Official-router compatibility scenarios** (see below) — the
   compatibility path is **proven empirically** against the official 7.0.453
   router (bidirectional data flow over an ip-match-adopted link); the
   official-peer hello-less mode (`OfficialPeer`) is implemented. Remaining
   work: codify the scenarios into `interop/`. Depends on 1.

### P1 — security

3. **TLS transport on router-to-router links** (see below) — completes the
   secure-remote-connections batch; independent of P0.

### P2 — features

4. **AMS/UDP broadcast discovery** (see below) — independent.
5. **Sum Commands — batch symbol read/write** (see below) — independent.
6. **Client feature gaps** (see below) — mostly independent; typed access
   needs the data-type upload first.
7. **Linux route-manager tool** (see below) — CLI + imgui-style GUI; builds
   on 4 (broadcast search) and 3 (Secure ADS keys).

### P3 — hardening & cleanup

7. **Simultaneous-dial convergence race** (see below) — production fix for
   the documented test workaround.
8. ~~**TestCustomRouterPort bind flake**~~ — fixed (bind retry,
   `TestStartRetriesBindOnAddressInUse`).
9. ~~**README benchmark table**~~ — done (`BenchmarkRouterForward`,
   ~750 ns/op).
10. **ads sample repo** — B3 symbol-upload validation (needs XAE tooling),
    B5 type system, B6 nested instance paths; refresh `IMPROVEMENTS.md`
    when a feature batch lands.
11. **pkg.go.dev readiness** (see below) — valid semver tags, package
    comments, stability story, README badge.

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
interoperability scenarios below — and the adoption was proven live against
the official 7.0.453 router in the compatibility experiment.)*

### Official-router compatibility scenarios

**Status: in progress — compatibility path proven empirically.** A
same-machine experiment drove the official 7.0.453 `AmsTcpIpRouter` against
the Go router and server (official binds its remote port on the active LAN
IP only, Go on a loopback alias):

* **Official C# client → official router → Go router → Go server:** the
  official router lazily dials the configured Go route; the Go router adopts
  the inbound link **via IP match** (`Remote router connected … via=ip-match`
  in the Go log); read returns the correct value and the write round-trips —
  the full chain works.
* **Go client → Go router → official router → C# server:** reads flow back
  over the same adopted link — TCP is bidirectional, so the official-initiated
  connection carries traffic in both directions.
* **Hello tolerance:** the `0x1005` Go router hello sent as the first frame to
  the official router **closes the connection** (raw-socket probe). The hello
  is a Go↔Go extension the official stack does not know — official peers must
  not receive it.

**Findings that shape the codified scenarios:**

* **One router per PC.** The official router binds its external `tcpPort` on
  *all* active IPs (`IPResolver.GetActiveIPs2()` — not configurable), so an
  official router and a Go router cannot meaningfully share a host: the
  production topology is an official↔Go link **across two machines**.
  Same-machine coexistence is allowed **for tests only**, via a loopback-alias
  bind (`127.0.0.2`) that is not in the official's active-IP list — this is a
  test accommodation, to be commented as such in the interop tests.
* **One route per NetId.** The official's dynamic route table is keyed by
  NetId (`TryAddRoute`) — the same NetId cannot be configured twice (e.g. one
  route for dialing and one for adopting the inbound side).
* **No handshake from the official side.** Inbound adoption is purely
  source-IP based (`CanCommunicate` route match) — exactly what the Go
  IP-match adoption implements. The official router *handles* received
  `PortConnect` frames but never sends them itself; client registrations
  arrive as ordinary data frames.

**Remaining work:**

* Codify the working topology into `interop/` as scenarios (official client
  ↔ official router ↔ Go server; Go client ↔ Go router ↔ official router),
  with the test-only same-machine constraint commented in the test.
* ~~Add an official-peer (hello-less) mode~~ — **implemented** as
  `OfficialPeer` on `RemoteConnections`: the design was confirmed at the
  source level (the official frame parser throws on every command outside
  its fixed set — AMS data, port connect/close, router note, GetLocalNetId,
  GetRuntimeType — and closes the connection), and the official route schema
  (`StaticRoutes.xml`: Name/Address/NetId/Type) carries no peer-type field,
  so a Go-stack config flag is the only shape. Official peers are dialed
  hello-less; the hello stays the default for Go↔Go links. Covered by
  `TestDialRemoteOfficialPeerSuppressesHello` and the config-parse test.
* Document the secure-vs-official limitation in `router/README.md`: the
  official TcpRouter package has no TLS endpoint, so only plain-compat can
  be verified there; Go↔Go secure links remain covered by the Go test suite.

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

## pkg.go.dev readiness

Best practices surfaced by [pkg.go.dev/about#best-practices](https://pkg.go.dev/about#best-practices),
audited against the repo (2026-12-15):

* **Has `go.mod` file** — **done.** `github.com/PeterZerlauth/beckhoff`,
  Go floor 1.24, zero dependencies.
* **Redistributable license** — **done.** GPL-3.0 (`LICENSE.md`), an
  OSI-approved redistributable license per the pkg.go.dev license policy.
* **Tagged version** — **gap.** The only tag, `0.0.0.0`, is not a valid Go
  module version: module tags must carry a `v` prefix and be semver
  (`vX.Y.Z`). `go get` therefore cannot resolve a tagged version — the ads
  sample repo is pinned to an opaque pseudo-version and needs `GOPROXY=direct`
  (the module proxy serves a stale ref right after pushes). **Plan:** cut
  valid semver tags (`v0.1.0` and onward, keeping the existing
  Beckhoff-style history out of the version numbers) so importers get
  predictable builds; the `0.0.0.0` tag can stay as a plain git tag or be
  retagged.
* **Stable version** — **decision needed.** Projects at v0 are documented as
  experimental; breaking changes are only guaranteed from major v1 on.
  Decide the stability story: target **v1.0.0** once the official-stack
  compatibility work (P0) and the TLS batch land, or keep the module at v0
  and say so in the README.
* **Documentation** — **partial.** Only `client` and `symbol` carry a
  `// Package` godoc comment; `ads`, `ams`, `logger`, `router` and `server`
  do not. pkg.go.dev indexes the first sentence of the package comment and
  shows it in search results — add a one-sentence summary to each package.
* **Badge** — optional: add the pkg.go.dev badge to the README once the
  module resolves on the proxy (depends on the semver tags above).

## Linux route-manager tool (CLI + GUI)

**Status: planned.** A Linux-native AMS route manager — the equivalent of the
TwinCAT XAE **Add Route** dialog
([Infosys](https://infosys.beckhoff.com/content/1033/tc3_system/5211773067.html))
— for managing AMS routes without the Windows engineering stack. Two
frontends sharing one core:

* **CLI** — scriptable: search, list, add/edit routes, dump the router's
  effective route table.
* **GUI** — immediate-mode, dark, raddebugger-style (native, panel/tree
  layout). **Minimal dependencies** are a hard requirement, matching the
  [RAD Debugger](https://github.com/EpicGames/raddebugger) footprint: no
  cgo-heavy framework, no webview. Candidate approaches, lightest first:
  1. a tiny hand-rolled immediate-mode layer over X11/OpenGL + a font
     (true raddebugger parity, most work);
  2. [Gio](https://gioui.org) — pure-Go immediate-mode toolkit, no cgo for
     the common path (closest fit, least effort);
  3. Dear ImGui via cgo bindings — visually closest, but pulls in a C++
     toolchain and complicates cross-compilation (last resort).

**Capabilities** (mirroring the Add Route dialog):

* **Discovery** — broadcast search for TwinCAT targets on the subnet
  (host name, AmsNetId, IP, TwinCAT version/OS, connection state); builds
  on the **AMS/UDP broadcast discovery** item above.
* **Route editing** — add/edit a route: name, AmsNetId, virtual NetId (NAT),
  transport type, address (host name or IP), connection timeout, max fragment
  size, and target/remote route kind (project / static / temporary). Written
  to the router's `settings.json` (official schema, so both routers read it).
* **Secure ADS** — certificate / PSK route setup, as part of the **TLS**
  item above.

**Placement:** a `cmd/` tool (or small standalone module) in this repo,
importing the `router`/`client`/`ams` packages — no new library surface.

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