# AMS Router (Go)

An experimental AMS/TCP router for Go — the component that connects ADS
clients and servers on one (or several) machines, in the role of the official
Beckhoff `TwinCAT.Ads.TcpRouter`.

It speaks the official AMS/TCP wire protocol: the `PortConnect`/`PortClose`
registration handshake (including the `GetLocalId` 0x1002 request official
clients send to discover the router's NetId), the 6-byte AMS/TCP + 32-byte AMS
header framing, and the AMS state flags. Clients register with `UNFIXEDPORT`
(port 0) and the router assigns them a free dynamic AMS port from the client
range (32768–65534), together with the machine NetId that all local devices
share; devices are told apart by their AMS port.

## Router configuration

The router reads its configuration from `settings.json` in the working
directory. The layout follows the `appsettings.json` schema of the official
Beckhoff `TwinCAT.Ads.TcpRouter` package, so the **same file works with both
routers**:

```json
{
  "AmsRouter": {
    "Name": "MyLocalSystem",
    "NetId": "192.168.1.20.1.1",
    "TcpPort": 48898,
    "RemoteConnections": [
      {
        "Name": "RemoteSystem1",
        "Address": "192.168.1.21",
        "NetId": "192.168.1.21.1.1",
        "Type": "TCP_IP"
      }
    ]
  }
}
```

| Field | Meaning |
|---|---|
| `Name` | Router name (informational). |
| `NetId` | AMS NetId of this machine; all local devices share it. |
| `TcpPort` | Optional AMS/TCP listen port; `0` or absent selects the standard port **48898** (`0xBF02`), matching the official router default. Remote connections are always reached on 48898 — the official route schema carries no per-route port. |
| `ListenAddress` | Optional local bind address; empty selects loopback (`127.0.0.1`), the development default. Set it (e.g. to `0.0.0.0`) to accept connections from other hosts — needed when running in a container. The official router ignores the unknown field, so the same file keeps working with both routers. |
| `RemoteConnections` | Other AMS systems reachable over TCP/IP. `Address` may be a hostname or an IP address. Entries with a `Type` other than `TCP_IP` are skipped, like the official router does. |
| `UdpDiscoveryPort` | Optional UDP port of the AMS/UDP discovery responder (official field; `0` or absent disables it). When set, the router answers `ServerInfo` discovery requests with its NetId, host name and description — wire format and codec in [specs/README.md](../specs/README.md) §3. A bind failure only disables discovery; the router still starts. |

Official files with extra sections (e.g. `Logging`) load as-is — unknown keys
are ignored. If the router is configured with a non-default `TcpPort`, point
clients and servers at it with `SetRouterAddress("host:port")`:

```go
c.SetRouterAddress("127.0.0.1:50000") // client
srv.SetRouterAddress("127.0.0.1:50000") // server
```

## Remote router links

Each `RemoteConnections` entry is one route to another AMS system:

* **Outbound**: the router dials the peer's standard port (48898 — the
  official route schema carries no per-route port), announces itself with a
  router hello (command 0x1005, a Go extension) and adopts the connection as
  a remote route. Remotes flagged `OfficialPeer` skip the hello: official
  routers close connections carrying frames they do not know, hello
  included.
* **Inbound**: a peer that announces itself with a hello for a *configured*
  NetId is adopted as a remote route; unconfigured NetIds are refused. An
  official router sends no hello — it identifies remote links by source IP
  at accept time — so an inbound link whose source IP matches a configured
  remote is adopted the same way (first one wins). When both sides dial each
  other, the first connection wins and the other one closes: the two routers
  converge on a single link.
* **Reconnection**: a dropped route is re-dialed automatically (exponential
  backoff, capped at 30 s); TCP keepalive detects half-open links.

The official router identifies remote-router connections by source address
and never sends a hello (verified against TcpRouter 7.0.453). Its frame
parser knows a fixed set of commands and **closes the connection on
anything else** — Go extensions like the hello (0x1005) included — so a link
to an official router is configured with `OfficialPeer: true`: the Go router
dials hello-less, the official side adopts the connection by source IP, and
the link then carries plain AMS frames in both directions. The wire details
are in [specs/README.md](../specs/README.md) §4.4.

Remote links carry plain AMS traffic — the channel itself is not protected;
see [Secure remote connections](#secure-remote-connections-planned) below.

## Programmatic use

```go
package main

import (
	"log"

	"github.com/PeterZerlauth/beckhoff/router"
)

func main() {
	r := router.NewRouter()
	if err := r.Start(); err != nil {
		log.Fatalf("Failed to start router: %v", err)
	}
	defer r.Stop()

	select {} // keep running
}
```

## Peer disconnect notes (Go extension)

When a registered client disconnects, the router announces it to every local
endpoint that client had forwarded packets to: an AMS/TCP frame with command
`AmsTcpCmdPeerClosedNote` (0x1004) carrying a peer-closed note (note type 1,
the endpoint's AMS NetId and port — see `ams.BuildRouterNotePeerClosed`).
Servers use this to reap the disconnecting client's device notifications and
fire lifecycle hooks (see `Server.OnClientDisconnect` in
[server/README.md](../server/README.md)). The note deliberately avoids
command 0x1001 (Router Notification): official stacks parse a 0x1001 body as
a fixed 4-byte state, so a longer payload there desynchronises their frame
stream. 0x1004 sits in the reserved router-note space but is unknown to the
official frame parser, which closes connections on unrecognized commands —
so Go sends 0x1004 **only to local endpoints**, never to a remote router
link.

Notes are a **Go-stack extension**: the official router never sends them,
and Go endpoints treat them as optional (clients drop them). The announcement
is best effort — a peer that is gone or unreachable is skipped — and only
registered clients (those that completed the PortConnect handshake) announce;
remote-router connections manage their own clients.

## Secure remote connections

Remote connections can be secured with **fingerprint-pinned TLS**. The
official stack solves trust at the transport layer, not the application
layer — the official C# client/server libraries carry no authentication of
their own: **Secure ADS** (TwinCAT 3.1 Build 4024+) wraps the
router-to-router channel in TLSv1.2 on a separate port (8016), with three
key models:

- **Self-signed certificates** — generated on first start; trust is
  established by checking the **fingerprint** of the peer certificate.
- **Pre-shared keys (PSK)** — stored per route, authorising incoming routes.
- **Customer CA** — devices trusting a common CA connect without per-pair
  configuration.

The Go implementation mirrors the self-signed and CA models as a **Go↔Go
secure link**: the official TcpRouter package (7.0.453) carries no TLS
endpoint, so secure links are exercised end-to-end by the Go test suite
(Go router ↔ Go router) — against an official router only plain
compatibility can be verified. PSK is deferred: Go's `crypto/tls` has no
public TLS-PSK configuration.

```json
{
  "Name": "RemoteSystem1",
  "Address": "192.168.1.21",
  "NetId": "192.168.1.21.1.1",
  "Type": "TCP_IP",
  "Tls": {
    "Fingerprint": "sha256:1f2e3d..."
  }
}
```

A remote with a `Tls` block dials and is dialed on the router TLS port
(**8016**, the Secure ADS port; the Go-extension `TlsPort` field overrides
it). The TLS listener comes up only when a remote is configured for TLS —
plain deployments keep port 48898 to themselves.

- **Certificate** — generated on first start as a self-signed ECDSA P-256
  certificate in the config directory: `router-tls.crt` / `router-tls.key`
  (mode 0600 — the private key stays on the host); reloaded on later
  starts.
- **Pin enforcement** — the peer certificate is verified against the
  configured `Fingerprint` (`sha256:<hex>` over the DER bytes). A mismatch
  refuses the connection — no silent fallback to plaintext or to a new
  certificate. An optional `TrustOnFirstUse` bootstraps the pin SSH-style:
  the first connection records the fingerprint in `router-tls.known` (the
  store); later connections are checked against it. Trust-on-first-use
  carries the usual caveat — the first connection is trusted unverified.
- **CA model** — an optional `CAFile` additionally verifies the peer chain
  against a PEM CA file; pinning applies on top.
- **Inbound links** — the peer's NetId arrives in the router hello, so the
  pin is enforced right after the hello; a remote configured for TLS that
  arrives plaintext is refused (no downgrade).
- `OfficialPeer` and `Tls` are mutually exclusive (official routers have no
  TLS endpoint) — the start fails on the contradiction.

Fingerprints are not secret and live in `settings.json` /
`router-tls.known`; TLS 1.2+ is the floor.

Like every ADS route, a secure link carries full-access AMS traffic — it
protects the channel between routers, not the endpoints behind them.

## Limitations

The router for standalone operation on Linux is **experimental**.

See the [repository README](../README.md) for the project overview and the
[server](../server/README.md) / [client](../client/README.md) READMEs for the
other components.