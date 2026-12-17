# ADS in Go

An ADS router, client library and server library in Go, for Linux and Windows. These documents specify the implemented stack; the code lives in this repository. Where a behavior is de facto rather than officially documented, `undocumented_specs.md` carries it with an evidence label.

## Documents

| Document | Contents |
|---|---|
| [router_specs.md](router_specs.md) | Router, wire protocol, `settings.json`, error codes |
| [client_specs.md](client_specs.md) | Client library: requests, notifications, symbol access |
| [server_specs.md](server_specs.md) | Server library: request handlers, notifications |
| [undocumented_specs.md](undocumented_specs.md) | Specs not in official Beckhoff docs |

Start with `router_specs.md`. Its section 3 defines the wire format for all three.

## How the parts fit

```
your client ──┐                          ┌── PLC
your server ──┼── router ── TCP 48898 ───┼── PLC
Beckhoff apps ┘   (settings.json)        └── other ADS router
```

- The **router** connects local programs to remote systems and forwards between remote systems.
- The **server** always runs through the router.
- The **client** connects through the local router and targets any NetID the router can reach, including PLCs.

## Layout

```
ams/        NetID, address, header, codec (used by all three)
ads/        shared ADS types, payloads, error codes
router/     route table, port allocation, forwarding, UDP discovery, route services
client/     client API: requests, notifications, symbol access
server/     server API: request handlers, notifications, symbol server
sum/        sum-command payloads shared by client and server
symbol/     symbol records and upload encoding shared by client and server
allocator/  recycling arena for packet buffers
logger/     structured logging setup
```

`compatibility/`, `integration/` and `benchmark/` hold the cross-stack and performance test suites; see the repository root README.

## Status and open points

- The router, client and server are implemented and interop-tested against Beckhoff's .NET `TwinCAT.Ads` stack (`compatibility/`, `integration/`).
- Local port registration is verified behavior, not a capture task: `router_specs.md` section 3.6.
- Secure ADS (TCP 8016) is specified (`router_specs.md` section 3.8) but **not implemented**; remote links are plain AMS/TCP.
- Open: which Beckhoff clients and servers (and versions) matter, expected load, and whether a PLC or TwinCAT VM is available for testing. Tracked in the repository's `Roadmap.md`.

## Sources

The specs are based on the AdsLib C++ files and [Beckhoff/ADS](https://github.com/Beckhoff/ADS). The `settings.json` format follows Beckhoff's [.NET TCP router](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.TcpRouter). Cross-stack observations are labeled `[Live]`, `[Observed]` or `[Bench]` in `undocumented_specs.md`; its References section links the Beckhoff documentation and the repository artifacts behind each claim.