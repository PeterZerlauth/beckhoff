# interop

Cross-stack tests: the Go stack against the **official Beckhoff C# ADS
stack** (`Beckhoff.TwinCAT.Ads` / `Beckhoff.TwinCAT.Ads.Server`, NuGet
7.0.453). The C# counterpart lives in `csharp/RouterInterop` — a small
harness exposing `server`, `client` and `notify` modes over the official
API. `interop_test.go` builds the harness with the local .NET SDK and
drives three scenarios through the Go router:

1. Go client → Go router → C# `AdsServer` (read/write round trip), plus a
   peer-closed-note regression: the C# server must survive the disconnect
   announcement (`ams.AmsTcpCmdPeerClosedNote`, 0x1004).
2. C# `AdsClient` → Go router → Go `SymbolicServer` (read/write round trip).
3. C# on-change device notification on a Go-server symbol, triggered by a
   Go-side write.

## Requirements

- .NET SDK 8 (searched in `PATH`, then `~/.dotnet`). Without it the test
  **skips**.
- The `Beckhoff.TwinCAT.Ads*` 7.0.453 packages restore-able (NuGet cache
  or network).

## Running

```sh
go test ./interop/ -v
```

Fixed ports: router **48994**, C# server **25094**, Go server **25093**.
Never run this suite concurrently with another test suite — the ports and
the router's loopback registration are process-global.