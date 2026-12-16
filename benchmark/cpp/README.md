# C++ cross-stack harness (AdsLib) — standalone pure-C++ project

Beckhoff's official **AdsLib** (github.com/Beckhoff/ADS, C++14, MIT)
exercised against the Go stack (router + server). This directory is a
pure-C++ project by design: no Go code builds, compiles or drives it. The
Go test suites do not reference it — the scenarios below run manually
against a Go router/server, and the harness self-verifies each one
(exit code 0 = success, 2 = failure; an unexpected error code or value
prints an `ERROR` line on stderr first).

## Build

Prerequisite (one-time): build AdsLib itself with meson + ninja:

```sh
cd adslib && meson setup build && ninja -C build
```

Then build the harness — clang is the intended compiler:

```sh
./build.sh              # clang++ when available; g++ fallback warns
CXX=clang++ ./build.sh  # explicit compiler override
```

The harness is a single translation unit; the build takes about a second.
When switching compilers, rebuild AdsLib with the same one (a g++-built
`libAdsLib.a` links fine against a clang++-built harness on Linux, but
rebuilding keeps one toolchain throughout). Meson is needed only for this
one-time AdsLib build.

## Scenarios

Start the Go stack first: `examples/router` for the router, plus a server
exposing a readable/writable uint16 at index group 1, offset 1 (the
`examples/server` demo data qualifies, though its background counter task
shares that buffer). Then, from this directory:

1. **Client round trip incl. ReadWrite** — reads (1,1), writes 57 and
   reads it back, then ReadWrites 93 in one command (the official
   write-then-read, ADS command 0x09 — a server that read before writing
   would return 57 here):

   ```sh
   ./build/harness client 127.0.0.1:<routerPort> <serverNetId> <serverPort> <localNetId>
   # prints: READ <observed value> / WRITEREAD 57 / READWRITE 93
   ```

2. **Device notification** — subscribes to an on-change notification of
   the sample server's live counter (a 2-byte window at (1,0)), prints
   `READY` once registered, then waits for the push the server's
   background task sends once a second. Self-contained — no trigger
   process needed:

   ```sh
   ./build/harness notify 127.0.0.1:<routerPort> <serverNetId> <serverPort> <localNetId> <timeoutMs>
   # prints: READY / NOTIFY <value>
   ```

   Two harness instances must not run at once with the same NetId: the
   router keeps one remote route per NetId (first-wins), so a second
   connection from the same source IP is rejected and times out.

3. **Benchmark** — warmup (200 iterations) plus self-timed read, write and
   write+read round-trip loops (default 5000 iterations each), timed
   in-process with `std::chrono::steady_clock` — pure AMS round trips, no
   IPC overhead:

   ```sh
   ./build/harness bench 127.0.0.1:<routerPort> <serverNetId> <serverPort> <localNetId> [iterations]
   # prints: BENCH read <iters> <nanos> / BENCH write ... / BENCH roundtrip ...
   ```

Diagnostics and AdsLib's own log go to stderr; stdout stays machine-
readable. AdsLib logs a misleading "connection closed by remote" during
its own teardown — harmless.

## Wiring: AdsLib ↔ Go router

AdsLib in standalone mode runs its own AMS routing and, unlike the official
managed clients, opens the TCP connection and sends data frames **without a
PortConnect handshake**. The Go router supports exactly that model: an AMS
data frame as the first frame on a connection whose source IP matches a
configured remote is adopted as a remote link (`adoptRemoteByIP`). The
harness therefore:

1. sets its own AMS NetId explicitly (`AdsSetLocalAddress`) — AdsLib would
   otherwise derive one from the local IP, and the NetId must equal the
   NetId the router has configured for the remote, because responses are
   routed back through the `remotes` fallback by NetId;
2. constructs `AdsDevice{"127.0.0.1:<routerPort>", serverNetId, serverPort}`
   — the constructor adds the route for the server's NetId and dials the Go
   router on that port;
3. sends raw index-group requests (read/write/ReadWrite on group 1, offset
   1), which map onto the same AMS commands the Go server implements.

The router must be configured with the harness's NetId as a remote on the
router's source IP (AdsLib being official-stack, the link is adopted by
source IP). The Go interop suite's former C++ driver used router port **48997** and
server port **25097** with NetId `192.168.1.21.1.1` — free choices that
avoid the suites' fixed ports.

## Requirements

- A one-time AdsLib build (meson + ninja, any C++14 compiler).
- clang (intended) or g++ for the harness (`build.sh` picks clang++ when
  available, falls back to g++ with a warning; `$CXX` overrides).