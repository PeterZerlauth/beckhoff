# benchmark

System-level benchmark tests — the Go end-to-end baselines, as opposed to
the package-internal microbenchmarks (`ams/bench_test.go`,
`server/bench_test.go`, `client/bench_test.go`, `router/bench_test.go`,
`symbol/bench_test.go`) that stay in their packages because they exercise
package internals.

## What belongs here

- **End-to-end baselines** — every official ADS command the stack implements,
  measured as client → router → server round trips over real TCP. These are the
  Go-side numbers that the cross-stack comparison below measures the C# and C++
  clients against.
- **Cross-stack comparison** — the same router + server path driven by the
  official C# and C++ clients, so the Go, C# and C++ numbers sit side by side.

## Go end-to-end baselines

Every official ADS command the stack implements, measured as a full
client → router → server round trip over real TCP (loopback, same machine as
the cross-stack comparison below). Numbers are a default-length
`go test ./benchmark/ -bench=. -benchmem` run; yours will differ.

| command                    | code | benchmark                                   |  ns/op |  B/op | allocs/op |
|----------------------------|------|---------------------------------------------|-------:|------:|----------:|
| Read Device Info           | 0x01 | `BenchmarkEndToEndReadDeviceInfo`           | 14.6 µs |   552 |        12 |
| Read                       | 0x02 | `BenchmarkEndToEndRead`                     | 14.3 µs |   520 |        11 |
| Write                      | 0x03 | `BenchmarkEndToEndWrite`                    | 14.4 µs |   520 |        11 |
| Read State                 | 0x04 | `BenchmarkEndToEndReadState`                | 14.4 µs |   520 |        11 |
| Write Control              | 0x05 | `BenchmarkEndToEndWriteControl`             | 14.6 µs |   520 |        11 |
| Add Device Notification    | 0x06 | `BenchmarkEndToEndAddDeviceNotification`    | 17.2 µs |   696 |        13 |
| Delete Device Notification | 0x07 | `BenchmarkEndToEndDeleteDeviceNotification` | 17.0 µs |   537 |        11 |
| Device Notification (push) | 0x08 | `BenchmarkEndToEndDeviceNotificationPush`   |  7.9 µs |   247 |         6 |
| Read Write                 | 0x09 | `BenchmarkEndToEndReadWrite`                | 14.6 µs |   520 |        11 |
| Write+Read round trip      |  —   | `BenchmarkEndToEndRoundTrip`                | 29.6 µs |  1040 |        22 |

Notes:

- **Add / Delete Device Notification (0x06 / 0x07)** are paired so repeated
  iterations cannot leak server-side notifications: the Add benchmark deletes
  each registration right after it (outside the timed region), and the Delete
  benchmark registers a fresh notification as untimed setup. Each number is the
  round trip of the single command named.
- **Device Notification push (0x08)** is the one-way delivery path, not a round
  trip: the server detects a state change (`SetDeviceState`), builds the
  official stamp-format sample, and pushes it through the router to the client
  handler. The change is triggered server-side so the number isolates the push
  instead of bundling in a request that causes it; it is therefore faster than
  the request/response commands above.
- **Write+Read round trip** is not a separate ADS command; it bundles a `Write`
  and a `Read` into one measurement as a single-number proxy for request
  latency.

## Package-internal baselines

The per-package microbenchmarks stay in their packages (`router/bench_test.go`,
`server/bench_test.go`, `client/bench_test.go`, `symbol/bench_test.go`,
`allocator/allocator_benchmark_test.go`) because they exercise package
internals. The baselines below were recorded 2026-12-17 on the development
machine with `go test <pkg> -bench=. -benchmem` (same machine as the
end-to-end and cross-stack snapshots above; yours will differ). The server,
client and router benches run over `net.Pipe` or in-process — they measure
stack overhead, not the network; the end-to-end numbers above are the
network-inclusive figures. The `ams` package has no benchmarks of its own:
its buffer-pool traffic is covered by the `allocator` package.

| benchmark | package | ns/op | B/op | allocs/op |
|---|---|---:|---:|---:|
| `BenchmarkRouterForward` | router | 720.5 | 128 | 2 |
| `BenchmarkHandlePacketRead` | server | 33.5 | 0 | 0 |
| `BenchmarkHandlePacketConcurrent` | server | 118.8 | 0 | 0 |
| `BenchmarkSymbolValueRead` | server | 34.5 | 0 | 0 |
| `BenchmarkSymbolValueWrite` | server | 34.2 | 0 | 0 |
| `BenchmarkSymbolValueReadWrite` | server | 35.2 | 0 | 0 |
| `BenchmarkNotifyPush` | server | 1242 | 0 | 0 |
| `BenchmarkStateNotifyPush` | server | 1236 | 0 | 0 |
| `BenchmarkSymbolDataTypeUpload` | server | 4304 | 20896 | 202 |
| `BenchmarkClientRead` | client | 2776 | 808 | 15 |
| `BenchmarkClientReadByName` | client | 2751 | 808 | 15 |
| `BenchmarkClientReadValueByName` | client | 5650 | 1920 | 37 |
| `BenchmarkSymbolRead` | client | 2755 | 792 | 15 |
| `BenchmarkClientReadValueByInfo` | client | 2763 | 792 | 17 |
| `BenchmarkStateNotificationDispatch` | client | 47.1 | 168 | 3 |
| `BenchmarkResurrectReapply` | client | 22808 | 8225 | 159 |
| `BenchmarkSumReadBatch` | client | 3262 | 2168 | 28 |
| `BenchmarkSumReadIndividualFallback` | client | 22231 | 6851 | 133 |
| `BenchmarkClientUploadDataTypes` | client | 6144 | 3768 | 50 |
| `BenchmarkEncodeString` | symbol | 33.9 | 240 | 2 |
| `BenchmarkEncodeWString` | symbol | 216.7 | 656 | 3 |
| `BenchmarkDecodeWString` | symbol | 369.3 | 784 | 3 |
| `BenchmarkBuildEntries` | symbol | 2274 | 11744 | 101 |
| `BenchmarkParseEntries` | symbol | 6468 | 43760 | 308 |
| `BenchmarkDataTypeParse` | symbol | 161.6 | 680 | 10 |
| `BenchmarkDataTypeBuild` | symbol | 229.3 | 1040 | 11 |
| `BenchmarkAllocator` (carve-only) | allocator | 81.2 | 1019 | 0 |
| `BenchmarkAllocatorRecycle` | allocator | 17.8 | 0 | 0 |
| `BenchmarkMake` | allocator | 30.1 | 512 | 1 |
| `BenchmarkAllocatorParallel` | allocator | 79.8 | 1005 | 0 |
| `BenchmarkAllocatorLarge/512KiB` | allocator | 17.7 | 0 | 0 |
| `BenchmarkAllocatorLarge/600KiB` | allocator | 20140 | 614400 | 1 |
| `BenchmarkAllocatorLarge/1024KiB` | allocator | 33875 | 1048576 | 1 |

Notes:

- **The server hot path is allocation-free** (0 B/op, 0 allocs/op on every
  request-handling and notification-push benchmark) — the allocator redesign
  holds on the dispatch path. `BenchmarkSymbolDataTypeUpload` allocates per
  parsed entry (the result, not the buffer).
- **`BenchmarkRouterForward`'s 2 allocs are a `net.Pipe` artifact** (the
  benchmark hand-off channel), not the forwarding path itself; a CPU profile
  of it is dominated by runtime scheduling, and the network-inclusive
  end-to-end numbers above are the figures that matter.
- **The 512 KiB–1 MiB band pays heap cost.** The allocator pools up to
  512 KiB (the largest class; the API-contract tests require a 1000000-byte
  request to bypass the arena), so a 600 KiB or 1 MiB allocation takes a
  heap `make` per call that GC reclaims: 20.1 µs and 33.9 µs per
  Allocate+Free versus 17.7 ns at the pooled limit. The old pool recycled
  up to 1 MiB. Real symbol-transfer payloads below 512 KiB are unaffected;
  whether the band matters in production workloads is an open question
  tracked in `Roadmap.md`.

## Cross-stack comparison (Go | C# | C++)

The same client → Go router → Go server path, measured with three client
stacks:

- **Go** — the in-process baselines above (Go client → router → server).
- **C#** — the official Beckhoff managed client (`Beckhoff.TwinCAT.Ads`) as a
  pure client, driven by an **automated Go test** (`csharp_test.go`) that
  brings up the Go router + server, builds and runs the C# harness
  (`compatibility/csharp/RouterInterop`, `bench` mode) and parses its `BENCH`
  lines. It skips cleanly when no .NET SDK is present.
- **C++** — the official Beckhoff C++ stack (AdsLib) as a standalone pure-C++
  harness (`cpp/`, see `cpp/README.md`), run **manually** against the Go router
  and server; there is deliberately no Go driver for it.

All three time the same work — repeated reads/writes of a uint16 at index group
1, offset 1 — timed client-side (Go `testing.B`, C# `Stopwatch`, C++
`std::chrono::steady_clock`), so the comparison isolates the client stack
against an identical Go backend. C# covers every command; the C++ harness covers
read, write and round trip by design.

Last measured snapshot, 2026-12-17, on the development machine (AMD Ryzen 9
9950X, loopback; your numbers will differ):

| command                    | code | Go client | C# client | C++ client |
|----------------------------|------|----------:|----------:|-----------:|
| Read Device Info           | 0x01 |   14.6 µs |   26.6 µs |          — |
| Read                       | 0x02 |   14.3 µs |   28.3 µs |    19.3 µs |
| Write                      | 0x03 |   14.4 µs |   26.4 µs |    18.5 µs |
| Read State                 | 0x04 |   14.4 µs |   26.0 µs |          — |
| Write Control              | 0x05 |   14.6 µs |   25.5 µs |          — |
| Add Device Notification    | 0x06 |   17.2 µs |   30.3 µs |          — |
| Delete Device Notification | 0x07 |   17.0 µs |   29.6 µs |          — |
| Device Notification (push) | 0x08 |    7.9 µs † |   25.3 µs ‡ |         — |
| Read Write                 | 0x09 |   14.6 µs |   26.3 µs |          — |
| Write+Read round trip      |  —   |   29.6 µs |   52.6 µs |    36.2 µs |

Notes:

- **The push row († vs ‡) is not the same segment.** Go isolates the one-way
  server→client delivery by triggering the change server-side. A one-way push
  cannot be isolated from an out-of-process client, so the C# number is
  **write → notification arrival** end to end: it issues a triggering write
  (alternating values so each write changes the monitored sample) and stops the
  clock when the on-change notification is received. The Go server pushes the
  notification before it answers the write, so the C# figure captures
  change-to-observe latency rather than the isolated delivery path — which is
  why it tracks the C# write number instead of the Go push number.
- **C++ coverage** is read, write and round trip only (three ops by design); the
  remaining commands are exercised by the C# harness and the Go baselines. The
  snapshot uses the harness default of 5000 iterations; a 20000-iteration rerun
  on the same setup agreed within ~4%, so the C++ figures are iteration-stable.

## Running

Go baselines and the automated C# column (same package, same fixed ports — run
them, not other suites, concurrently):

```sh
go test ./benchmark/ -bench=. -benchmem                      # Go baselines
go test ./benchmark/ -run TestCSharpEndToEndBenchmark -v     # C# column; skips without a .NET SDK
```

The C++ column is manual — see `cpp/README.md`: build AdsLib once, bring up a Go
router + server, then run `./build/harness bench ...` against it.

## Ports

This suite uses fixed ports (router **48996**, server **25101**) that are
distinct from the `compatibility` and `client` suites. Like those suites it binds
process-global ports, so **do not run it concurrently with another test
suite** — `go test ./...` may overlap packages, so run benchmarks explicitly
(`go test ./benchmark/ -bench=...`) rather than relying on a parallel run.