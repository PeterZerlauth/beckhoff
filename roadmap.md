# Roadmap

Open and planned work toward feature parity with the official Beckhoff C# ADS
stack (`TwinCAT.Ads` / `TwinCAT.Ads.Server`, 7.0.453). Shipped items live in
the git history and, for the sample repo, in its `IMPROVEMENTS.md`; this file
tracks what is **not** implemented yet. Gaps were established by comparing
the Go packages against the official 7.0.453 C# stack.

## Priorities

Work proceeds low-hanging-fruit first; each item lists its dependency notes.

### P2 — features

1. **Client feature gaps** (see below).

### P3 — hardening & cleanup

2. **Simultaneous-dial convergence race** (see below) — production fix for
   the documented test workaround.
3. **ads sample repo** — B3 symbol-upload validation (needs XAE tooling),
   B5 type system, B6 nested instance paths; refresh `IMPROVEMENTS.md`
   when a feature batch lands.
4. **pkg.go.dev readiness** (see below) — valid semver tags, package
   comments, stability story, README badge.
5. **Coverage hardening** — `go test -cover` across the library packages
   (measured 2026-12-15, after the data-type batch): client 98.6%, server
   98.6%, symbol 87.8%, sum 98.4%, ams 97.8%, ads 97.3%, logger 100%,
   router 91.5%, adsutility 84.8%. The data type codec moved symbol down
   (98.6 → 87.8%): the unmodeled-section skip paths (method infos,
   attributes, refactor info, DeRef, extended enums, software protection)
   and the entry-resync branches want malformed-blob tests; the server
   sits at 98.6% with the 0xF00E/0xF00F handlers. The router is the
   weakest library package; sub-80% functions: `tlsDialConfig` (72.7%
   — handshake-closure error branches), `adoptRemoteByIP` (73.7% —
   address-parsing and non-TCPAddr paths), `discoveryLoop`/
   `discoveryResponse` (75% each — read/write error paths, hostname
   failure) and `loadOrGenerateTlsCert` (77.3% — file I/O error paths);
   add branch tests where cheap.

## Client feature gaps

### Type system

**Status: missing (tracked as B5 in the ads repo).** Typed marshalling
from the uploaded data-type descriptions is not built yet: Go symbols are
flat name→address records today; values come back as raw bytes.
Prerequisite for meaningful typed access and bulk subscriptions.

### Typed value read/write

**Status: missing.** Official `ReadValue<T>` / `WriteValue<T>` marshal to and
from .NET types. Go `ReadValue` returns raw `any` (bytes); there is no typed
codec. Depends on the type system above.

### Router state and router notifications

**Status: missing.** Official `RouterState` / `IRouterNotificationProvider`
expose the router's own status and push router notifications to the client.
The Go *router* package exists, but a Go *client* cannot query router state or
subscribe to router notifications.

### Symbol-server access

**Status: missing.** Official `SymbolServer` (`ISymbolServer`) gives a client
a view of the target's symbol server (symbol upload, data types, device
info). The Go client has individual upload calls (`UploadSymbols`,
`UploadDataTypes`, `SymbolUploadInfo`) and the cached `Symbols()`/
`DataTypes()` lists, but no `SymbolServer` abstraction.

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

## pkg.go.dev readiness

Best practices surfaced by [pkg.go.dev/about#best-practices](https://pkg.go.dev/about#best-practices),
audited against the repo (2026-12-15):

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
  Decide the stability story: target **v1.0.0** once the remaining P2
  features land, or keep the module at v0 and say so in the README.
* **Documentation** — **partial.** Only `client` and `symbol` carry a
  `// Package` godoc comment; `ads`, `ams`, `logger`, `router` and `server`
  do not. pkg.go.dev indexes the first sentence of the package comment and
  shows it in search results — add a one-sentence summary to each package.
* **Badge** — optional: add the pkg.go.dev badge to the README once the
  module resolves on the proxy (depends on the semver tags above).

## AdsUtil — Linux route-manager tool (Secure ADS route setup)

**Status: CLI shipped (`examples/adsutil/`); GUI toolkit shipped
(`adsutility/gui/` — hand-rolled immediate-mode layer in the spirit of the
RAD Debugger: framebuffer + primitives, widget set, JetBrains Mono font
atlas, dark theme, raw X11 backend, minimal dependencies); GUI app shipped
(`examples/adsutilgui/` — target list with broadcast/single-host search and
status refresh, route add/edit form with advanced settings, written to the
router's `settings.json`; built on the toolkit core, tested headless).**
Remaining:

* **Secure ADS route setup** — certificate / PSK route configuration in
  the route editor (the router's TLS support is documented in
  router/README.md); PSK is deferred.
* **Route management through the router (UDP route services)** — AdsUtil
  adding/removing/reading routes by talking to a running local router over
  the AMS/UDP route services (AddRoute 6 / DeleteRoute 7 / ReadRoutes 8)
  instead of editing `settings.json` directly. Empirically verified
  (2026-12, `interop/route_services_test.go`): the official managed
  TcpRouter binds no UDP socket at all, so this would be a Go-only
  extension — the Go router needs handlers that mutate the live route
  table and persist the settings file, and AdsUtil a client for them.
* **Login credentials** — the wireframe's post-Add-Route user/password
  dialog has no counterpart in the official TcpRouter schema (the router
  keeps credentials outside the route file); deferred with it.
* Deferred from the wireframe (no counterpart in the official TcpRouter
  schema): route kinds (project / static / temporary) and virtual AmsNetId
  (NAT).

## Housekeeping

* ads sample repo: refresh `IMPROVEMENTS.md` (the beckhoff pin moved with
  the preview-history rewrite); B3 needs XAE tooling, B5 the type system,
  B6 nested instance paths.

## See also

* The protocol and implementation notes for Secure ADS and the AMS/UDP
  discovery live in `router/README.md` and `specs/README.md`.
* The broader C#↔Go parity checklist (nested instance paths, XAE
  symbol-upload validation, sample-repo hygiene, …) is tracked in the ads
  sample repo's `IMPROVEMENTS.md`.