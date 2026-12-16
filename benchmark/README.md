# benchmark

System-level benchmark tests — the Go end-to-end baselines, as opposed to
the package-internal microbenchmarks (`ams/bench_test.go`,
`server/bench_test.go`, `client/bench_test.go`, `router/bench_test.go`,
`symbol/bench_test.go`) that stay in their packages because they exercise
package internals.

## What belongs here

- **End-to-end baselines** — client → router → server round trips over real
  TCP, the Go-side numbers that cross-stack comparisons are measured against
  (`BenchmarkEndToEndRead/Write/RoundTrip`).

## Cross-stack comparison (manual, C++)

The official C++ stack's numbers come from the standalone AdsLib harness
(`cpp/`, see `cpp/README.md`) run **manually** against the Go router and
Go server — there is deliberately no Go test driver, the C++ side stays a
pure-C++ project. The `bench` mode performs repeated read, write and
write+read round trips and times them **in-process with
`std::chrono::steady_clock`**: pure AMS round trips with no per-operation Go
or IPC overhead, a fair comparison against the Go baselines below.

Last measured snapshot on the development machine (AMD Ryzen 9 9950X,
loopback; your numbers will differ):

| workload  | Go client | C++ client | C++ / Go |
|-----------|----------:|-----------:|---------:|
| read      |   14.4 µs |   17.5 µs |    1.2× |
| write     |   14.5 µs |   16.6 µs |    1.1× |
| round trip|   28.5 µs |   33.5 µs |    1.2× |

## Running

```sh
go test ./benchmark/ -bench=. -benchmem
```

## Ports

This suite uses fixed ports (router **48996**, server **25101**) that are
distinct from the `interop` and `client` suites. Like those suites it binds
process-global ports, so **do not run it concurrently with another test
suite** — `go test ./...` may overlap packages, so run benchmarks explicitly
(`go test ./benchmark/ -bench=...`) rather than relying on a parallel run.