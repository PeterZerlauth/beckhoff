# Roadmap

This file tracks meaningful improvements, fixes, and follow-up work for this project. Keep entries actionable, concise, and grounded in the codebase. Do not add speculative work or duplicate existing items.

Gaps against the official Beckhoff C# ADS stack (`TwinCAT.Ads` / `TwinCAT.Ads.Server`, 7.0.453) were established by comparing the Go packages against the official stack; the detailed parity analysis is folded into the items below. Shipped work lives in the git history and, for the ads sample repo, in its `IMPROVEMENTS.md`.

## Priority levels

- **P0 — Critical:** Active correctness, security, data-loss, or production issue requiring immediate attention.
- **P1 — High:** Significant reliability, security, performance, or user-impacting improvement.
- **P2 — Normal:** Useful improvement or fix that should be addressed in normal development.
- **P3 — Low:** Nice-to-have improvement with limited impact.

## Status values

- `Todo` — identified and ready to be considered.
- `In Progress` — currently being worked on.
- `Blocked` — cannot proceed until a dependency or decision is resolved.

## Now

<!-- No in-progress items. -->

## Next

### [P3] secure ads router

  - **Status:** Todo
  (https://infosys.beckhoff.com/english.php?content=../content/1033/secure_ads/index.html&id= , needs to implemented as the orginal beckhoff one, specs are enough)

### [P3] Typed device notification samples

- **Status:** Todo
- **Context / impact:** Unblocked by the completed P1 type-system item (the `symbol.TypeRegistry` + `Decode` codec it needs now exists). Subscribers decode `DeviceNotification.Data` manually (`client/client.go`, raw `[]byte`); the official stack delivers typed notification values (`WhenNotification` → typed `Value`). A real ergonomics gap for struct/enum subscriptions, but a consumer of the type registry.
- **Next step:** Add a typed subscription helper (e.g. `AddDeviceNotificationTyped[T]` or a notifier wrapper) that decodes samples via `SymbolInfo.DataType` + the uploaded `DataTypeEntry`.
- **Acceptance criteria:** Typed struct/enum notification decoding covered by round-trip tests; docs/example.
- **References:** `client/client.go`, `client/symbol.go`, `symbol/datatypes.go`; Beckhoff `WhenNotification` sample usage.

### [P3] NetID connection sharing and duplicate-port rules

- **Status:** Todo
- **Context / impact:** Flagged by the 2026-12-17 gap analysis, not yet scoped. The official router shares one connection per NetID among several clients and rejects a duplicate fixed port with `0x506`; the Go router keys routes by NetID with one connection per NetID and replaces a duplicate route with a warning (`router_specs.md` §4.1/§4.3, documented known limitations). Real but niche — promote to a scoped item only if multi-client-per-NetID scenarios become relevant.
- **Next step:** Decide whether multi-client-per-NetID is a requirement; if yes, scope connection sharing + `0x506` handling; otherwise keep the documented limitation and close.
- **Acceptance criteria:** Decision recorded; if implemented, duplicate-port and sharing tests plus updated spec status.
- **References:** `specifications/router_specs.md` §4.1/§4.3, `router/router.go` (`Register`, `assignPortLocked`).

### [P3] Investigate the 512 KiB–1 MiB allocation band

- **Status:** Todo
- **Context / impact:** Spun out of the performance item. The allocator pools up to 512 KiB (the largest class; the API-contract tests require a 1000000-byte request to bypass the arena), so a 600 KiB or 1 MiB allocation takes a heap `make` per call that GC reclaims — measured 20.1 µs / 33.9 µs per Allocate+Free versus 17.7 ns at the pooled limit (`BenchmarkAllocatorLarge`, `benchmark/README.md`). The old pool recycled up to 1 MiB. Sub-512 KiB payloads (the common case) are unaffected.
- **Next step:** Check real symbol-transfer/notification payloads against the band; only if workloads routinely allocate 512 KiB–1 MiB, design a recycling path for over-class blocks (e.g. a bounded large-block free list keyed by capacity) and measure before/after.
- **Acceptance criteria:** Measured decision: either the band is irrelevant in real workloads (record and close) or a recycling fix lands with a measured before/after.
- **References:** `allocator/allocator.go`, `allocator/allocator_benchmark_test.go` (`BenchmarkAllocatorLarge`), `benchmark/README.md`.

## Later

### [P3] Fix the router-to-router simultaneous-dial convergence race

- **Status:** In Progress
- **Context / impact:** When two Go routers are configured with each other as a remote and dial each other, each side adopts its own outbound dial; the peer's inbound connection — which carries the actual traffic — was then rejected first-wins and torn down on its first data frame, darkening the link until the 5 s health interval. **Fixed 2026-12-16:** an inbound connection carrying data now supersedes this router's own redundant outbound dial (`Router.replaceRemoteDial`, gated on a new `Client.outbound` marker), so the pair converges on the link that is actually carrying traffic; first-wins still protects an established inbound route. `TestTwoRouterEndToEnd` is deterministic again (5/5 runs, also under `-race`) and the full suite is green.
- **Next step (optional hardening):** the pathological interleaving where both sides send a data frame at the same instant can still briefly tear both links down and recover via the re-dial loop; add a truly-simultaneous test and, if it misbehaves, pick a stable winner (e.g. lower NetId dials, higher adopts inbound only).
- **Acceptance criteria:** A simultaneous-dial pair converges without manual intervention and within the health interval.
- **References:** `router/remote_test.go` (`TestTwoRouterEndToEnd`), `router/router.go` (`replaceRemoteDial`), `router/client.go` (`adoptRemoteByIP`).

### [P3] Release readiness (pkg.go.dev)

- **Status:** Todo
- **Context / impact:** The only tag, `0.0.0.0`, is not a valid Go module version (tags must be `vX.Y.Z`), so `go get` cannot resolve a tagged version. Only `client` and `symbol` carry a package godoc comment.
- **Next step:** Cut valid semver tags (`v0.1.0` onward), add a one-sentence package comment to `ads`, `ams`, `logger`, `router`, `server`, decide the stability story (target v1.0.0 once P2 features land, or document the v0 status), and add the pkg.go.dev badge to the README.
- **Acceptance criteria:** `go get github.com/PeterZerlauth/beckhoff@v0.1.0` resolves; all packages documented; stability story stated in the README.
- **References:** pkg.go.dev best practices; `go.mod`.

### [P3] GetRuntimeType (0x1003): verify the layout, then implement

- **Status:** Todo
- **Context / impact:** `0x1003` is observed as a router-control value associated with runtime-type discovery, but the project notes provide no verified payload layout (`specifications/undocumented_specs.md` §2.3) and neither the Go router nor the client implements it — the router logs unknown control frames as unsupported and ignores them.
- **Next step:** Establish the verified wire layout (official-stack capture or AdsLib sources), document it in the spec with evidence, then implement the router response and any client API; close the item as unverifiable if no layout can be confirmed.
- **Acceptance criteria:** §2.3 documents a layout with evidence; if implementable, the router answers `0x1003` with tests covering it.
- **References:** `specifications/undocumented_specs.md` §2.3, `specifications/router_specs.md` §3.6, `router/client.go` (`handleRegister`).

### [P3] Housekeeping — ads sample repo

- **Status:** Todo
- **Context / impact:** The ads sample repo pins this module; its `IMPROVEMENTS.md` is stale after the preview-history rewrite. Open sample-repo items: B3 symbol-upload validation (needs XAE tooling), B5 type system, B6 nested instance paths.
- **Next step:** Refresh `IMPROVEMENTS.md` when a feature batch lands.
- **Acceptance criteria:** `IMPROVEMENTS.md` reflects the current pin and open items.
- **References:** ads sample repo `IMPROVEMENTS.md`.

## Completed

<!-- Move completed items here with a completion date. Keep entries brief. -->

### [P1] Audit the AMS packet buffer pool for correctness — completed 2026-12-15

- **Decision:** keep the size-class pool — it already implements preallocate-up-to-1-MiB with an allocation fallback, and a single shared preallocated array would race across concurrent connections.
- **Outcome:** no corruption bugs found; five buffer-recycling leaks fixed (read-error paths in the `ams` and `router` `readPacket`s, the `loop` stop race, the unrecycled router-hello frame, and the worker's response-on-error path); `ams.readPacket` now rejects zero-length frames; the `Handler` buffer-ownership contract is documented.
- **Validation:** race-clean across `ams`/`router`/`server`/`client`/`integration`; both `readPacket` fuzzers ran 3.4M+ execs each without a finding; benchmark baseline 0 allocs/op (≈15 ns/op) up to 1 MiB. Details in the git history, `ams/buffer_test.go` and `ams/bench_test.go`.

### [P2] Zig-style allocator package for AMS buffer pooling — completed 2026-12-16

- **Outcome:** `ams/buffer.go`'s size-class `sync.Pool` with `*[]byte` boxes replaced by a top-level `allocator` package: an `Allocator` interface (Zig `std.mem.Allocator` shape) plus `PoolAllocator` — a fixed 16 MiB arena (`DefaultArenaSize`, lazily allocated) with bump-carved blocks, per-size-class LIFO free lists, and dynamic `make` fallback beyond the arena or the 1 MiB class. The `ams.GetBuffer`/`PutBuffer` thin wrappers were later removed as well (see the entry below); the package-level API now lives in `allocator` itself.
- **Validation:** race-clean (`allocator`, `ams`, and the client/router/server suites); 0 allocs/op kept; pooled Get/Put 15.1 → 17.2 ns/op (+2 ns — mutex vs `sync.Pool`'s per-P fast path, accepted for the fixed-arena memory bound and box-free design); dynamic >1 MiB path unchanged (~43 µs/op).
- **References:** `allocator/allocator.go`, `allocator/allocator_test.go`, `allocator/bench_test.go`.

### [P1] Router self-dial blocked inbound remote adoption — completed 2026-12-16

- **Problem:** a remote whose `Address` equals the router's own listen address made `connectRemote`→`dialRemote` dial the router itself; first-wins `adoptRemote` then permanently occupied the NetId's route, blocking the inbound adoption path (IP match) forever — inbound peers failed with "expected PortConnect (0x1000) or GetLocalId (0x1002), got 0x0000" and clients timed out (error 1861). Found while smoke-testing the C++ harness against `examples/` (router on the default port 48898).
- **Fix:** `dialRemote` refuses dials landing on the router's own listeners (`isOwnListener`: TCP and TLS listener, port match plus IP equality or wildcard-bind/loopback); `connectRemote` treats that as a permanent configuration error and gives up on the outbound dial instead of retrying forever, leaving the route free for inbound adoption.
- **Validation:** `TestDialRemoteRejectsSelfDial` (`router/remote_test.go`); examples router logs the skip and the C++ harness connects via inbound IP-match adoption; all three harness smoke modes pass (client/notify/bench, exit 0); `go test ./router/ -race` and the full suite green.
- **References:** `router/router.go` (`dialRemote`, `connectRemote`, `isOwnListener`), `router/client.go` (`adoptRemoteByIP`), `examples/router/settings.json`.

### [P2] Remove the ams buffer-wrapper layer — completed 2026-12-16

- **Outcome:** `ams/buffer.go` deleted; the package-level buffer API now lives in `allocator` (`GetBuffer`/`PutBuffer` over one shared default `PoolAllocator`). All call sites in `ams`, `router`, `client` and `server` (and their tests/benchmarks) call the allocator package directly — no wrapper indirection. The pool benchmark moved to `allocator/bench_test.go`; the wrapper test became `TestDefaultPoolAPI` in `allocator/allocator_test.go`.
- **Validation:** `go build ./...`, gofmt, `go vet ./...` clean; `ams`/`allocator`/`router`/`client`/`server` race-green; benchmark suite passes.
- **References:** `allocator/allocator.go`, `allocator/bench_test.go`, `allocator/allocator_test.go`.

### [P2] Router route management via AMS/UDP route services — completed 2026-12-17

- **Outcome:** The router's UDP discovery loop now answers the route-management services — AddRoute (6), DeleteRoute (7), ReadRoutes (8) — so remote routes can be managed on a running router. Added routes join the live route table and start their connect loop; deleted routes end their loop and close the live link; changes persist atomically back to `settings.json` (unknown fields preserved, a persistence failure rolls the change back so the live table and the file stay consistent). `remoteCfg`/`remoteOrder` became mutex-guarded runtime state, `adoptRemote` refuses unconfigured NetIds so a dial in flight cannot re-create a deleted route, `Stop` serializes against concurrent route additions, and per-route stop channels make deletes take effect without waiting out a backoff. Non-OK result codes are implementation-defined: the tested official managed router does not answer these services, so this is a Go-stack extension in the native TwinCAT model. The AdsUtil CLI/GUI/certificate-editor scope was dropped from the roadmap per user decision; this was the needed feature carved out of it.
- **Validation:** new discovery route-service tests (add/duplicate/invalid, read listing, delete by NetId/name/unknown, live-link teardown without re-dial, persistence rollback in both directions) replace `TestRouterDiscoveryIgnoresRouteServices`; router suite race-clean; full suite green.
- **References:** `router/discovery.go`, `router/router.go`, `router/discovery_test.go`, `specifications/router_specs.md` §3.7, `specifications/undocumented_specs.md` §2.1, `router/README.md`.

### [P0] Restore the build: allocator redesign and ads package cleanup — completed 2026-12-17

- **Outcome:** Repaired the tree left unbuildable by the in-flight refactor (`a99aee3..9e4e326`). The `allocator` package was rewritten around the API contract in the user's uploaded tests: `NewAllocator(arenaSize)` with `Allocate`/`Free`/`Used`/`Reset`/`Capacity`/`Available`; size classes 1 KiB–512 KiB (pooling limit lowered from 1 MiB — the tests require a 1000000-byte request to bypass the arena), `Free` returns blocks to per-class LIFO free lists so `Used()` reports arena occupancy (bump offset), negative sizes panic, zero returns nil, and an exhausted arena falls back to class-sized heap blocks that `Free` still recycles. The old `PoolAllocator`/`Allocator` interface/`GetBuffer`/`PutBuffer` surface was removed outright (user decision) and all call sites in `ams`, `router`, `client` and `server` (plus tests/benchmarks) migrated to `allocator.Default`. `ads`: dropped the unused `fmt` import (error codes live in `error.go`), migrated every `IgrpSym*`/`IgrpDeviceData` reference (client, server, benchmark, integration) to the typed `IndexGroup` enum with `uint32(...)` conversions at boundaries, and removed leftover imports from the `server/notification.go` extraction. The vacuous `TestAlignment` now asserts real buffer-address alignment.
- **Validation:** gofmt/vet clean; full `go test ./...` green; `-race` green on allocator/ams/server/client/router. Benchmarks (`-benchmem`): steady-state `Allocate`+`Free` round trip 17.3 ns/op, 0 allocs/op — parity with the old pool (17.2 ns); `make([]byte, 512)` baseline 25.5 ns/op, 1 alloc/op.
- **References:** `allocator/allocator.go`, `allocator/allocator_test.go`, `allocator/allocator_benchmark_test.go`, `ads/ads.go`, `ads/error.go`, `server/notification.go`.

### [P2] Reconcile specifications/ with the implemented stack — completed 2026-12-17

- **Outcome:** The split spec documents (README + router/client/server/undocumented specs) were written as a from-scratch rewrite plan ("no code has been written yet", M1–M4 milestones, a `cmd/adsrouterd`/`peer`/`local`/`secure`/`udp` package layout) and contradicted the maintained implementation; per user decision they now document the current stack. `router_specs.md`: §2 reframed as implementation status (M1–M3 done, M4 Secure ADS open); §3.6 filled with the verified PortConnect/PortClose/GetLocalId/GetRuntimeType protocol (the capture task is gone); §3.7 expanded to the implemented UDP services and tags, with the password/username/fingerprint tags and the clear-text advisory moved to undocumented; §4.1/§4.3/§4.4 reconciled to the one-connection-per-NetID model, the 32768–65534 dynamic port range and the unimplemented notification tracking; §5 marked non-normative; §7's error table aligned to the `ads/error.go` names (the stale 0x752 row fixed to 0x714); §9/§10 point at the real test suites and the client package. `client_specs.md` and `server_specs.md` were rewritten against the actual APIs. The 7-line `undocumented_specs.md` placeholder now carries the verified findings migrated from the old 661-line protocol notebook (`git show a99aee3:specifications/README.md`) with `[Beckhoff]`/`[Live]`/`[Observed]`/`[Bench]` labels preserved. All code-comment and package-README cross-references now point into the split files.
- **Validation:** docs-only change (plus comment updates): no spec claim contradicts code or tests, every previously verified finding has a home, references grep-clean, build and suites unaffected.
- **References:** `specifications/*.md`.

### [P3] Router: refactor the routes map to *RouteEntry — completed 2026-12-17

- **Outcome:** `Router.routes` changed from `map[routeKey]*Client` to `map[routeKey]*RouteEntry` per the in-code refactor marker. `RouteEntry` carries the connection plus registration metadata (`registeredAt`, `requestedPort`; 0 = dynamically assigned), giving per-route state a stable home beyond the connection's lifecycle. `Register`, `Unregister`, `RemoveClient` and the forward lookup updated; direct-map test sites adjusted.
- **Validation:** `go vet` clean; `go test -race ./router/` green; full suite green.
- **References:** `router/router.go` (`RouteEntry`, `Register`, `RemoveClient`), `router/router_test.go`.

### [P2] C++ and C# cross-stack interop tests and benchmarks — completed 2026-12-17

- **Outcome:** All three acceptance pillars closed. C# automation (`benchmark/csharp_test.go` drives the RouterInterop `bench` mode, skips without a .NET SDK) and the standalone C++ AdsLib harness (`benchmark/cpp/`, manual, self-verifying exit codes) are in place, with ReadWrite (0x09) coverage in both directions. The three-way Go | C# | C++ snapshot in `benchmark/README.md` was re-measured 2026-12-17 after the allocator redesign: Go unchanged within noise (identical allocs/op), C# unchanged within noise, C++ read 19.3 µs / write 18.5 µs / round trip 36.2 µs (iteration-stable: a 20000-iteration rerun agreed within ~4%). Windows coverage: the `windows-test` CI job runs the suite natively on windows-latest, and the `Dockerfile.windows-test` cross-compile gate (windows/amd64 + windows/arm64 build, vet, test-binary compile) was verified natively on 2026-12-17 — 12 test binaries per architecture (docker itself unavailable on the dev machine). The C++ column stays a Linux manual run by design (clang/meson harness); AdsLib-on-Windows is out of scope for the harness.
- **Validation:** full `go test ./...` green; Windows cross-compile gate green for both architectures.
- **References:** `benchmark/README.md`, `benchmark/cpp/README.md`, `benchmark/csharp_test.go`, `.github/workflows/go.yml`, `Dockerfile.windows-test`.

### [P2] Harden unit tests — completed 2026-12-17

- **Outcome:** All three named defects fixed. `startTestRouter` is hermetic: its remote's outbound dial points at a closed local port via the `remoteRouterAddress` seam, so an external router on the default port 48898 can no longer adopt the test remote's route. `TestCustomRouterPort` allocates its router and server ports dynamically (`freeTestPort`), removing the fixed-port "address already in use" flake. Nine new fuzz targets cover the AMS/ADS parsers without existing coverage: `ams.FuzzDecodeInto` (header round trip), `ams.FuzzParseNetId` (canonical-form idempotence), `ads.FuzzParseNotificationStream` (rebuild round trip), and `symbol` `FuzzParseEntry`/`FuzzParseEntries`/`FuzzParseDownloadPayload`/`FuzzParseDataTypeEntriesPrefix` (prefix-vs-whole agreement, bounded consumption)/`FuzzDecodeValue`/`FuzzDecodeWString`. Coverage: symbol 87.8% → 97.6% (every data-type skip function now 100%, via `TestParseDataTypeMalformedOptionalSections` — 26 malformed-section cases — and `TestStreamOffsetAfterEntriesMalformed`), router 91.5% → 92.0% (`isLocalAddress`, `remoteAddressMatches`, `remoteAddressIP`, `routeResultCode` now directly tested); combined 89.4% → 94.2%. Known residual: the client suite's router binds the standard port 48898 (its clients' default dial target), so a concurrent external router on 48898 is still a dev-machine hazard — documented, not a test-vs-test flake.
- **Validation:** all fuzz targets 8s+ clean (millions of execs, no findings); `-race` green on symbol/router/client/ams/ads; full `go test ./...` green twice, plus `-count=2` repeats of the formerly flaky client and router packages.
- **References:** `router/remote_test.go`, `client/lifecycle_test.go`, `ams/fuzz_test.go`, `ads/fuzz_test.go`, `symbol/fuzz_test.go`, `symbol/datatypes_test.go`, `router/discovery_test.go`, `router/router_test.go`.

### [P2] Verify specifications/ against the official sources — completed 2026-12-17

- **Outcome:** Every `[Beckhoff]`-labeled claim in the split specs was fact-checked against official sources (AdsDef.h from github.com/Beckhoff/ADS, the infosys pages cited in `undocumented_specs.md` §10, TwinCAT.Ads documentation). Confirmed: the 32-byte AMS header and state flags (0x0004/0x0005), the full symbol index-group table (0xF000–0xF010), sum groups (0xF080–0xF086) and 0xF100, the 30-byte `AdsSymbolEntry` layout, all six checked ADSERR codes (incl. 0x754 = 1876 `ClientSyncResInvalid`), the notification stream layout with 100 ns units and FILETIME stamps, the 32768–65534 dynamic port range, Secure ADS (TLSv1.2, TCP 8016, Build 4024.0+), firewall ports (48898/48899), both 2017 advisories, and the 550-notifications-per-device recommendation (exact wording found on infosys and in the TE1000/TX1000 manuals). Router control commands 0x1000–0x1003 are officially unverifiable — Beckhoff documents them as undefined/internal; the repo already labels them `[Live]`/`[Observed]`, which stands. Two corrections applied: `router_specs.md` §3.8 said "TLS 1.2 to 1.3" where Beckhoff specifies TLSv1.2; §4.3 now notes `ams.AmsPortClientFirst/Last` are this repo's Go constants matching the officially documented range. The `[Live]` claims are backed by the compatibility/integration suites (rerun green as part of the hardening validation); `[Bench]` claims by the re-measured snapshots.
- **Validation:** verification report cross-checked against the sources cited therein; corrections are docs-only; build and suites unaffected.
- **References:** `specifications/router_specs.md` §3.8/§4.3, `specifications/undocumented_specs.md`, https://infosys.beckhoff.com, github.com/Beckhoff/ADS.

### [P2] Improve performance — completed 2026-12-17

- **Outcome:** Baselines recorded and hot paths profiled; no targeted fix was justified by the measurements. Package-internal `-benchmem` baselines (router, server, client, symbol, allocator — 33 benchmarks) are recorded in `benchmark/README.md` "Package-internal baselines", alongside the re-measured end-to-end and cross-stack snapshots. The server hot path is allocation-free (0 B/op, 0 allocs/op on every request-handling and notification-push benchmark). A CPU profile of `BenchmarkRouterForward` is dominated by `net.Pipe`/runtime scheduling (its 2 allocs are a benchmark artifact, not the forwarding path); a CPU profile of the network-inclusive `BenchmarkEndToEndRoundTrip` is 55.5% raw TCP `Syscall6` and 9.4% scheduler futex, with no Go-side function in the top 14 — the end-to-end path is syscall-bound and has no actionable Go-side hotspot. No optimization was made, so there is no before/after to claim; every statement above is measured.
- **Open question (spun out as a separate item):** the 512 KiB–1 MiB allocation band pays heap cost after the allocator redesign (measured: 20.1 µs / 33.9 µs per Allocate+Free at 600 KiB / 1 MiB vs 17.7 ns at the pooled limit) — see the P3 investigation item in Next.
- **References:** `benchmark/README.md`, `allocator/allocator_benchmark_test.go` (`BenchmarkAllocatorLarge`).

### [P2] Gap analysis: what is actually missing vs. the official stack — completed 2026-12-17

- **Outcome:** All six candidates re-verified against the current code and the official 7.0.453 API, then resolved: **promoted** — type system/typed marshalling (P1, absorbs the typed read/write candidate: one type registry + encoder is the single root cause), router notification handle tracking + disconnect cleanup (P2), typed device notification samples (P3, blocked by the type-system item); **dropped** — typed read/write API (duplicate of the type-system item), `SymbolServer` abstraction (Go `SymbolicServer` matches the official `AdsSymbolicServer` scope; the official typed symbol objects are client-side TypeSystem, covered by the promoted item), server-initiated `WriteControl` (premise invalid: WriteControl is strictly client→server in the official stack; server→client state flows through the state notifications the Go stack has). Two new gaps flagged: Secure ADS/TLS 8016 (promoted as a P1 item) and NetID connection-sharing rules (P3 flag, decide on requirement first). The promoted items are now in Next with scoped drafts.
- **Validation:** each verdict carries code references (file paths) and official-API evidence; the promoted drafts follow the item template.
- **References:** the promoted items in Next; `specifications/router_specs.md` §4.4; official `TwinCAT.Ads` / `TwinCAT.Ads.Server` 7.0.453.

### [P1] Type system: typed marshalling from data-type descriptions — completed 2026-12-17

- **Outcome:** A typed-value codec built on the uploaded `DataTypeEntry` table. `symbol.TypeRegistry` (case- and whitespace-insensitive name lookup) resolves an entry's `TypeName` reference — the official resolution rule for array element types, enum base types and struct member types — and `symbol.Decode`/`Encode`/`ConvertTo` marshal structs (dynamic `map[string]any` ↔ Go struct, `ads:"name"` tag honored), arrays (nested `[]any`, multi-dimensional, outermost dimension first), enums (base integer; encode from integer or enumerator name) and primitives, with BitValues struct members at bit offsets. The client wires it in: `ReadValue`/`Symbol.Value` decode typed with a primitive/raw fallback when the symbol's type is not in the table, `ReadValueAs[T]` reshapes struct/slice/array targets (primitive targets keep their strict exact-match contract), and a new typed write API (`WriteValue`/`WriteValueByName`/`WriteValueAs[T]`/`WriteValueByNameAs[T]`) encodes and writes. Raw-byte APIs and the raw fallback are unchanged. Member `Offset`/`Size` semantics corrected to bytes (bits only for `DataTypeFlagBitValues` members) across the codec, tests and fixtures.
- **Validation:** `symbol/marshal_test.go` (codec round trips, 0xF00E wire round trip, BitValues, error paths, `ConvertTo`, `EncodePrimitiveValue`); `integration/typed_test.go` (end-to-end typed struct/array/enum read/write, generic wrappers, primitive/unknown fallback); `compatibility/struct_test.go` + the C# harness's new `struct` mode prove the typed wire layout byte-exact against the official stack in both directions (official write → Go typed read, Go typed write → official raw read). Full `go test ./...` green; `-race` green on symbol/client/integration/compatibility; gofmt and `go vet ./...` clean. Client hot path unchanged: `BenchmarkClientReadValueByName` at/below its baseline (`BenchmarkClientRead` control confirms the machine ran ~5% faster); `BenchmarkClientUploadDataTypes` grew +288 B / +3 allocs/op from the one-time registry build (a setup path, not a hot path).
- **References:** `symbol/registry.go`, `symbol/marshal.go`, `symbol/marshal_base.go`, `symbol/marshal_test.go`, `client/symbol.go`, `integration/typed_test.go`, `compatibility/struct_test.go`, `compatibility/csharp/RouterInterop/Program.cs`.

### [P1] Secure ADS: router-to-router TLS (port 8016) — completed 2026-12-17

- **Outcome:** Two Go routers now exchange AMS traffic over a Secure ADS TLS link (spec §3.8, M4 closed) while client↔router and server↔router stay plain AMS/TCP. Self-signed mode only (the official deployment model, per user decision): each router holds a self-signed certificate; each remote pins the peer by SHA-256 fingerprint; verification is `InsecureSkipVerify` + a `VerifyConnection` that rejects a mismatch (never skip-verify without it). New `router/secure.go`: the 64-byte `TlsConnectInfo` codec (hostname/username/password tails, flags, errors; decode bounds-checked and fuzzed), the post-handshake exchange (requester first; reply must carry `response` + `AMS allowed`, error 0), fingerprint helpers and the server/client TLS configs. `router/router.go`: a TLS listener on 8016 beside the plain one (`TLSEnabled`/`TLSCertFile`/`TLSKeyFile`/`TLSPort` in settings), inbound adoption by the peer NetId from `TlsConnectInfo` with a certificate↔NetId binding (the claimed remote's pinned fingerprint must match the presented certificate, checked before the exchange is acknowledged), outbound TLS dials with the peer pinned (`TLSEnabled`/`TLSFingerprint` per remote, reported-NetId mismatch refused, `remoteRouterTLSAddress` test seam), the self-dial guard extended to the TLS listener, `Stop` closes the TLS listener, and `persistRoutes` now carries the TLS fields so runtime route changes cannot drop them. TLS framing: frames inside TLS carry no 6-byte AMS/TCP header — `readTLSPacket` synthesizes it and `Send` strips it, leaving `processFrame`/`Forward` untouched. Official interop is not testable (the official C# stack does not implement Secure ADS); coverage is Go-router-to-Go-router plus spec conformance.
- **Validation:** `router/tls_test.go`: `TlsConnectInfo` round trips (short/32-byte/long hostnames, username, password), verify rules, `FuzzDecodeTlsConnectInfo` (8.2M execs clean), TLS frame-synthesis and header-strip unit tests, two-router end-to-end over TLS with plain client/server connections side by side (parallel AMS round trips + first-wins convergence), fingerprint-mismatch rejection on both the dialer and listener side, certificate↔NetId binding rejection, and the TLS self-dial guard. Full `go test ./...` green; `go test -race ./router/` green; gofmt and `go vet ./...` clean.
- **References:** `router/secure.go`, `router/router.go`, `router/client.go`, `router/config.go`, `router/tls_test.go`, `ams/ams.go` (`SecureRouterTcpPort`), `examples/router/settings.json`, `specifications/router_specs.md` §2/§3.8/§4.1, `specifications/undocumented_specs.md` §8.4.

### [P2] Router: notification handle tracking and disconnect cleanup — completed 2026-12-17

- **Outcome:** The router now tracks device-notification handles (`specifications/router_specs.md` §4.4). New `router/notifications.go` watches Add/DeleteDeviceNotification frames in the forwarding path (`Client.routeAMS` → `Router.trackNotifFrame`): a successful AddNotification response records the server-assigned handle against the subscribing client (`Client.notifs`, keyed by handle+server; mutex-guarded because the handle arrives on the server's connection goroutine while cleanup runs on the client's), a DeleteNotification request forgets it, and on client disconnect (`Client.shutdown` → `Router.cleanupClientNotifications`) the router sends a `DeleteDeviceNotification` to every server the client still holds a handle with and reserves the client's port for a cleanup window (`notifPortHoldTimeout`, default 2 s). `Router.assignPortLocked` skips live reservations and prunes expired ones, so a new client cannot reuse the port and receive stale samples. Clients without tracked registrations skip cleanup entirely, and a stopped router skips it too (servers self-heal on push failure).
- **Validation:** `router/notifications_test.go`: handle record/remove on add/delete frames, unrelated-frame no-ops, cleanup sends a correct delete and reserves the port, idle-client cleanup is a no-op, dynamic assignment skips live and expired reservations, and an end-to-end register → respond → kill → server-receives-delete flow over `net.Pipe`. Router suite green under `-race`; full `go test ./...` green; gofmt and `go vet ./...` clean.
- **Recorded follow-ups (not in scope):** handles that remote subscribers hold on local servers (a dropped remote link does not clean them up) and the `0x1001` router-state notifications — both noted as not implemented in `router_specs.md` §4.4.
- **References:** `router/notifications.go`, `router/client.go` (`routeAMS`, `shutdown`), `router/router.go` (`assignPortLocked`, `reservedPorts`), `router/notifications_test.go`, `specifications/router_specs.md` §4.4, `router/README.md`.

---

## See also

- Protocol and implementation notes for Secure ADS and AMS/UDP discovery: `router/README.md` and `specifications/undocumented_specs.md`.
- Broader C#↔Go parity checklist (nested instance paths, XAE symbol-upload validation, sample-repo hygiene): the ads sample repo's `IMPROVEMENTS.md`.

## Item template

Use this template when adding an item:

```markdown
### [P2] Short, actionable title

- **Status:** Todo
- **Context / impact:** What is wrong or what meaningful improvement is needed?
- **Next step:** The concrete action or investigation required.
- **Acceptance criteria:** What must be true for this item to be considered complete?
- **References:** Relevant files, symbols, tests, benchmarks, profiles, or issue links.
```

For performance work, include measurements or profiling evidence when available. If the bottleneck is only suspected, label the item as an investigation rather than stating it as a confirmed problem.
