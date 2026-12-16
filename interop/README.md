# interop

Cross-stack tests: the Go stack against the **official Beckhoff C# ADS
stack** (`Beckhoff.TwinCAT.Ads` / `Beckhoff.TwinCAT.Ads.Server`, NuGet
7.0.453). The C# counterpart lives in `csharp/RouterInterop` — a small
harness exposing `server`, `client` and `notify` modes over the official
API. `interop_test.go` builds the harness with the local .NET SDK
and drives three scenarios through the Go router:

1. Go client → Go router → C# `AdsServer` (read/write round trip plus the
   combined ReadWrite command 0x09 — the official write-then-read), plus a
   peer-closed-note regression: the C# server must survive the disconnect
   announcement (`ams.AmsTcpCmdPeerClosedNote`, 0x1004).
2. C# `AdsClient` → Go router → Go `SymbolicServer` (read/write round trip
   plus ReadWrite 0x09).
3. C# on-change device notification on a Go-server symbol, triggered by a
   Go-side write.

The official **C++ stack** (AdsLib) is a standalone pure-C++ project under
`benchmark/cpp/` — built with clang and driven manually (client round trip
incl. ReadWrite, notification, benchmark); no Go test compiles or runs it.
See `benchmark/cpp/README.md`.

`route_services_test.go` additionally pins how the official managed router
handles the AMS/UDP route services: it binds no UDP socket, so AddRoute /
DeleteRoute / ReadRoutes (and ServerInfo) get no answer — UDP route
management is a native-XAE feature. `csharp/RouteDiscoHost` starts the
official router with an explicit UDP port for that test.

## Requirements

- .NET SDK 8 (searched in `PATH`, then `~/.dotnet`). Without it the C# test
  **skips**.
- The `Beckhoff.TwinCAT.Ads*` 7.0.453 packages restore-able (NuGet cache
  or network).

## Running

```sh
go test ./interop/ -v
```

Fixed ports: router **48994**, C# server **25094**, Go server **25093**;
route-service scenario **48990** (tcp) / **48989** (loopback) / **48991**
(udp). Never run this suite concurrently with another test suite — the
ports and the router's loopback registration are process-global.