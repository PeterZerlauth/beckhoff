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

### [P2] C++ and C# cross-stack interop tests and benchmarks

- **Status:** In Progress
- **Context / impact:** The C# side is covered (`compatibility/` drives `Beckhoff.TwinCAT.Ads` 7.0.453 through a local .NET harness), but there is **no C++ coverage**. Beckhoff's official `AdsLib` (github.com/Beckhoff/ADS, C++14, meson-built, MIT) is the other reference stack and should be exercised the same way, including benchmarks.
- **Progress (2026-12-16):** The C++ wiring question is settled: AdsLib connects without a PortConnect handshake, and the router adopts the link by source IP (`adoptRemoteByIP`) when the harness's NetId is a configured remote; the harness sets its own NetId via `AdsSetLocalAddress` because responses route back through the `remotes` fallback by NetId. Per user decision the C++ side is now a **standalone pure-C++ project** (`benchmark/cpp/`): the Go drivers (`interop/cpp_test.go`, `benchmark/cpp_test.go`) were removed, and the harness (`harness.cpp`: client / notify / bench modes against AdsLib `AdsDevice`) is built with clang via `build.sh` and run manually against the Go router/server, self-verifying via exit codes. **ReadWrite (0x09) coverage added** on top: the C# suite drives the combined write-then-read command in both directions (Go client → C# server via a new `OnReadWriteAsync` override; C# client → Go server via a new `OnReadWrite` wiring), and the C++ harness client mode does the same (`READWRITE` line, validated against the Go server). C++ cross-stack numbers now come from manual harness `bench` runs (last measured: C++ ≈1.1–1.2× the Go baselines, read 17.5 µs vs 14.4 µs, round trip 33.5 µs vs 28.5 µs); the historical snapshot lives in `benchmark/README.md`. Per the earlier decision the C# `bench` mode was removed from the RouterInterop harness, but restored the same day — the benchmark suite now always covers C#, Go and C++ (see the benchmark entry below). **Clang switch done (2026-12-16):** clang 23.1.7 installed; the harness builds cleanly with `clang++` via `build.sh` (no g++ fallback warning), and AdsLib was rebuilt with the same toolchain (`CC=clang CXX=clang++ meson setup build && ninja -C build`, 57/57 targets) so C++ and AdsLib share one toolchain. Meson is needed only for the one-time AdsLib build. The examples were updated to make the documented manual C++ flow work (router `settings.json` gained a `cpp-harness` remote; the server gained an `OnReadWrite` callback); smoke-testing that flow uncovered the router self-dial bug tracked above. The harness `notify` mode was redesigned to be self-contained: it subscribes to the sample server's live counter (2-byte window at (1,0), pushed once a second) instead of (1,1) with an external trigger — two harness instances cannot run at once because the router keeps one remote route per NetId (first-wins), which is now documented in `benchmark/cpp/README.md`.
- **Progress (2026-12-16):** The meson venv (`~/.local/share/meson-venv`, `~/.local/bin/meson` symlink) was removed after the user confirmed AdsLib's clang build made it obsolete.
- **Progress (2026-12-16):** C# benchmark coverage restored and automated so the suite always covers C#, Go and C++ (supersedes the C# `bench` removal noted above). RouterInterop gained a `bench` mode timing all nine official commands plus a write+read round trip and a device-notification push, printing the C++ harness's `BENCH <op> <iters> <nanos>` lines; a new Go driver (`benchmark/csharp_test.go`) brings up the router + server, builds and runs the harness, parses the lines and skips cleanly without a .NET SDK. `benchmark/README.md` now presents a three-way Go | C# | C++ comparison (C# automated, C++ manual); the C++ column was re-measured against the same stack for a consistent snapshot.
- **Next step:** Cover Windows via `Dockerfile.windows-test` / CI.
- **Acceptance criteria:** C++ scenarios pass on Linux (manual runs, done 2026-12-16, incl. the post-self-dial-fix smoke flow) and Windows (open); benchmarks recorded; READMEs updated.
- **References:** `compatibility/README.md`, `benchmark/cpp/README.md`, `benchmark/cpp/`, `compatibility/csharp/`, `compatibility/interop_test.go`, `benchmark/README.md`, github.com/Beckhoff/ADS.

## Next

### [P2] Harden unit tests

- **Status:** Todo
- **Context / impact:** Coverage (measured 2026-12-15) is strongest in client/server but weakest in `symbol` (87.8%) and `router` (91.5%). Separately, `client.TestCustomRouterPort` intermittently fails with "address already in use" because the router/client/compatibility suites use fixed, process-global ports and can run concurrently. A third isolation defect confirmed 2026-12-16: `startTestRouter` in `router/remote_test.go` configures its remote as `Address: "127.0.0.1"` with no port override, so `connectRemote` dials the default router port 48898; any external router listening there (e.g. the examples router during local development) adopts the test remote's route first-wins, and inbound-adoption tests then fail because the NetId route is already taken.
- **Progress (2026-12-17):** The `allocator` tests were rewritten for the new API (the user's uploaded API-contract tests kept; the vacuous `TestAlignment` strengthened into a real address-alignment assertion).
- **Next step:** Fix the port-collision flake (dynamic allocation or serialized suites), make `startTestRouter` hermetic (point its remote at a closed port via the `remoteRouterAddress` seam so outbound dials fail fast instead of reaching a real router), raise coverage on the weak packages (symbol data-type skip paths, router `adoptRemoteByIP`/discovery), and add fuzz tests for AMS/ADS parsing.
- **Acceptance criteria:** `go test ./...` is stable across repeated/parallel runs; weak-package coverage improves with meaningful branch tests; fuzz targets run clean.
- **References:** `client/lifecycle_test.go`, `router/*_test.go`, `symbol/datatypes_test.go`, `ams/`, `ads/`.

### [P2] Improve performance

- **Status:** Todo
- **Context / impact:** Package-internal microbenchmarks exist in `router`, `server`, `client`, `symbol` and `ams`, but no baseline is recorded and no profiling has been done. The top-level `benchmark/` package hosts the system-level end-to-end baselines; the C++ AdsLib cross-stack comparison is a manual harness run (`benchmark/cpp/`, `bench` mode) recorded in `benchmark/README.md`. Performance work should be evidence-driven, building on the buffer-pool audit and the Zig-style allocator rework (see Completed).
- **Progress (2026-12-17):** The allocator redesign (see Completed) supersedes the old pooled Get/Put baseline: steady-state `Allocate`+`Free` round trip 17.3 ns/op, 0 allocs/op (`BenchmarkAllocatorRecycle`), `make([]byte, 512)` 25.5 ns/op, 1 alloc/op; carve-only and parallel (mutex-contention) numbers are recorded in `allocator/allocator_benchmark_test.go`. The pooling limit is now 512 KiB, so 512 KiB–1 MiB allocations fall back to the heap — worth an end-to-end check when symbol-transfer payloads are profiled. The end-to-end baselines and the cross-stack snapshot (Go | C# | C++) were re-measured the same day (`benchmark/README.md`): the Go numbers are unchanged within noise (allocs/op identical), confirming the allocator redesign did not move the end-to-end path.
- **Next step:** Record a `-benchmem` baseline of the package-internal benchmarks and the `benchmark/` end-to-end baselines, profile the hot paths, and make targeted fixes with before/after measurements.
- **Acceptance criteria:** Baseline committed; each optimization has a measured before/after; no unmeasured claims.
- **References:** `benchmark/`, `allocator/allocator_benchmark_test.go`, `router/bench_test.go`, `server/bench_test.go`, `client/bench_test.go`, `symbol/bench_test.go`, `ams/bench_test.go`.

### [P2] Verify specifications/ against the official sources

- **Status:** Todo
- **Context / impact:** The 44 KB protocol notebook was split and reconciled with the implementation (see Completed 2026-12-17): de facto findings with `[Live]`/`[Bench]` claims now live in `specifications/undocumented_specs.md`, protocol and layout in `router_specs.md`, library behavior in `client_specs.md`/`server_specs.md`. The claims were never independently rerun against Beckhoff's published material.
- **Next step:** Fact-check the `[Beckhoff]` claims against infosys.beckhoff.com, the `AdsLib` source, and `Beckhoff.TwinCAT.Ads`; rerun the `[Live]`/`[Bench]` claims where the environment allows; correct inaccuracies.
- **Acceptance criteria:** Each evidence label is backed by a cited source or a rerun test; corrections recorded.
- **References:** `specifications/undocumented_specs.md`, `specifications/router_specs.md`, https://infosys.beckhoff.com, github.com/Beckhoff/ADS, https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.

### [P2] Gap analysis: what is actually missing vs. the official stack

- **Status:** Todo
- **Context / impact:** A parity comparison against the official C# stack has already identified candidate gaps; it needs to be refreshed and re-prioritized into actionable items. Known candidates: **type system** (typed marshalling from uploaded data-type descriptions — prerequisite for typed access), **typed read/write**, **router state & router notifications**, **`SymbolServer` abstraction**, **typed device notifications**, and **server-initiated `WriteControl`**.
- **Next step:** Re-verify each candidate against the current code and the official API, then promote the agreed ones into scoped roadmap items.
- **Acceptance criteria:** Each candidate is confirmed, scoped, and prioritized, or explicitly dropped.
- **References:** official `TwinCAT.Ads` / `TwinCAT.Ads.Server` 7.0.453 API; Go `client`, `server`, `symbol` packages; the reconciled `specifications/` documents are the target reference.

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