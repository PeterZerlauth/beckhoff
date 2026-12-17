# ADS in Go

An ADS router, client library and server library in Go, for Linux and Windows. These are specifications; no code has been written yet.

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
- The **client** can connect through the router, or directly to a PLC.

## Shared layout

```
ams/       NetID, header, codec (used by all three)
ads/       shared ADS types, payloads, error codes, router connection
router/    route table, port table, forwarding
client/    client API
server/    server API
```

`router_specs.md` section 5 lists the router's further packages.

## Build order

1. Router M1: codec, `settings.json`, routes to PLCs.
2. Client C1 to C3, using direct mode.
3. Capture the port registration traffic (`router_specs.md` section 3.6).
4. Router M2 and M3: local programs, incoming peers, gateway forwarding.
5. Server S1 and S2, and client C4 (router mode).
6. Secure ADS.

## Open points

- **Port registration** is not defined in Beckhoff/ADS. It has to be captured from Beckhoff's .NET router before local programs can register.
- Which Beckhoff clients and servers must work, and in which versions?
- How much traffic is expected?
- Is a PLC or TwinCAT VM available for testing?
- Should the server expose raw index group and offset, or named variables?
- Is symbol access needed in the first client release?

## Sources

The specs are based on the AdsLib C++ files and [Beckhoff/ADS](https://github.com/Beckhoff/ADS). The `settings.json` format follows Beckhoff's [.NET TCP router](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.TcpRouter).
