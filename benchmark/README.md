# benchmark

System-level benchmark tests — the Go end-to-end baselines, as opposed to
the package-internal microbenchmarks (`ams/bench_test.go`,
`server/bench_test.go`, `client/bench_test.go`, `router/bench_test.go`,
`symbol/bench_test.go`) that stay in their packages because they exercise
package internals.

## What belongs here

- **End-to-end baselines** — every official ADS command the stack implements,
  measured as client → router → server round trips over real TCP. These are the
  Go-side numbers that cross-stack comparisons are measured against.

## Go end-to-end baselines

Every official ADS command the stack implements, measured as a full
client → router → server round trip over real TCP (loopback, same machine as
the cross-stack comparison below). Numbers are a default-length
`go test ./benchmark/ -bench=. -benchmem` run; yours will differ.

| command                    | code | benchmark                                   |  ns/op |  B/op | allocs/op |
|----------------------------|------|---------------------------------------------|-------:|------:|----------:|
| Read Device Info           | 0x01 | `BenchmarkEndToEndReadDeviceInfo`           | 14.7 µs |   552 |        12 |
| Read                       | 0x02 | `BenchmarkEndToEndRead`                     | 14.7 µs |   520 |        11 |
| Write                      | 0x03 | `BenchmarkEndToEndWrite`                    | 14.6 µs |   520 |        11 |
| Read State                 | 0x04 | `BenchmarkEndToEndReadState`                | 14.6 µs |   520 |        11 |
| Write Control              | 0x05 | `BenchmarkEndToEndWriteControl`             | 14.9 µs |   520 |        11 |
| Add Device Notification    | 0x06 | `BenchmarkEndToEndAddDeviceNotification`    | 17.3 µs |   696 |        13 |
| Delete Device Notification | 0x07 | `BenchmarkEndToEndDeleteDeviceNotification` | 16.7 µs |   537 |        11 |
| Device Notification (push) | 0x08 | `BenchmarkEndToEndDeviceNotificationPush`   |  8.0 µs |   247 |         6 |
| Read Write                 | 0x09 | `BenchmarkEndToEndReadWrite`                | 14.9 µs |   520 |        11 |
| Write+Read round trip      |  —   | `BenchmarkEndToEndRoundTrip`                | 29.0 µs |  1040 |        22 |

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
distinct from the `compatibility` and `client` suites. Like those suites it binds
process-global ports, so **do not run it concurrently with another test
suite** — `go test ./...` may overlap packages, so run benchmarks explicitly
(`go test ./benchmark/ -bench=...`) rather than relying on a parallel run.