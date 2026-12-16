# AMS Router (Go)

An experimental AMS/TCP router for Go. It connects ADS clients and servers on
one or more machines and is intended to fill the same role as Beckhoff's
`TwinCAT.Ads.TcpRouter`.

The router implements the AMS/TCP registration and framing protocol used by
TwinCAT clients and servers. It also supports links to other AMS routers,
including compatibility with the official Beckhoff router for plain TCP
connections.

> **Status:** Experimental. In particular, standalone Linux operation and
> secure remote links are still subject to the limitations described below.

## What it does

- Accepts local ADS client and server connections over AMS/TCP.
- Handles the `PortConnect` / `PortClose` registration handshake, including
  `GetLocalId` (`0x1002`) so official clients can discover the router's AMS
  NetId.
- Assigns dynamic AMS ports to clients that register with `UNFIXEDPORT`
  (port `0`).
- Forwards AMS traffic between local endpoints and configured remote systems.
- Maintains remote-router links and reconnects after a link is lost.
- Optionally responds to AMS/UDP `ServerInfo` discovery requests.
- Supports fingerprint-pinned TLS for Go-to-Go remote-router links.

## Quick start

The router reads `settings.json` from the process working directory. Create a
configuration file first; see [Configuration](#configuration) for the available
settings.

Start the router from Go:

```go
package main

import (
	"log"
	"os"
	"os/signal"

	"github.com/PeterZerlauth/beckhoff/router"
)

func main() {
	r := router.NewRouter()
	if err := r.Start(); err != nil {
		log.Fatalf("start AMS router: %v", err)
	}
	defer r.Stop()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	defer signal.Stop(stop)

	<-stop
}
```

The router is stopped when the process receives an interrupt signal (for
example, Ctrl+C).

## Configuration

The router loads `settings.json` from the working directory. Its base layout
follows the `appsettings.json` schema used by Beckhoff's
`TwinCAT.Ads.TcpRouter` package, so the same base configuration can be used
with either router.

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

### Configuration fields

| Field | Meaning |
|---|---|
| `Name` | Router name. Informational. |
| `NetId` | AMS NetId of this machine. All local devices share this NetId and are distinguished by their AMS ports. |
| `TcpPort` | Local AMS/TCP listen port. If absent or `0`, the router uses the standard port `48898` (`0xBF02`). Plain remote connections use port `48898`; TLS remotes use the TLS port described below. The official route schema has no per-route plain TCP port. |
| `ListenAddress` | Go-router extension. Local bind address; defaults to loopback (`127.0.0.1`). Set to `0.0.0.0` to accept connections from other hosts, for example in a container. The official router ignores this additional field. |
| `RemoteConnections` | Remote AMS systems reachable over TCP/IP. `Address` can be a hostname or IP address. Entries whose `Type` is not `TCP_IP` are skipped. |
| `UdpDiscoveryPort` | Optional AMS/UDP discovery port. Absent or `0` disables discovery. When enabled, the router answers `ServerInfo` requests with its NetId, host name, and description. A discovery bind failure disables discovery but does not prevent the router from starting. |

Additional sections in an official configuration file, such as `Logging`, are
ignored when they are not recognized by this router. Go-specific fields are
also ignored by the official router.

### Using a non-default TCP port

When `TcpPort` is not `48898`, configure the ADS client and server to connect
to that router address:

```go
c.SetRouterAddress("127.0.0.1:50000")   // ADS client
srv.SetRouterAddress("127.0.0.1:50000") // ADS server
```

See the [client README](../client/README.md) and
[server README](../server/README.md) for their connection setup.

## AMS/TCP protocol behavior

The router uses the standard 6-byte AMS/TCP header followed by the 32-byte AMS
header and the corresponding payload. It handles the AMS state flags and the
standard router registration commands.

Clients register with `UNFIXEDPORT` (port `0`). The router assigns a free
client port from `32768` through `65534` and returns the machine's AMS NetId.
All local devices share that NetId; the AMS port identifies each endpoint.

Official clients also send `GetLocalId` (`0x1002`) to discover the router's
NetId. The router responds with the `0x1002` command, a six-byte payload length,
and the six-byte NetId.

## Remote router connections

Each entry in `RemoteConnections` defines a route to another AMS system.

### Go-to-Go links

For a configured **plain TCP** remote, the Go router:

- Dials the peer on the standard AMS/TCP port `48898`.
- Sends a router hello (`0x1005`), a Go implementation extension, and adopts
  the connection as a remote route.
- Reconnects after a dropped link using exponential backoff, capped at
  30 seconds. TCP keepalive is used to detect half-open connections.

TLS-configured remotes use the separate TLS listener and port described in
[Secure remote connections](#secure-remote-connections).

An inbound Go router link is accepted when its hello identifies a configured
remote NetId. Unknown NetIds are refused. If both routers dial each other, the
first connection is kept and the duplicate is closed so the routers converge
on one link.

### Links to the official Beckhoff router

The official router does not send the Go-specific hello. It identifies remote
routers by the source IP address and closes connections when it receives an
unknown AMS/TCP command. For this reason, configure an official peer with
`OfficialPeer: true` on its `RemoteConnections` entry.

With `OfficialPeer: true`, the Go router omits the hello. The official router
can then identify the connection by source IP, and the link carries ordinary
AMS frames. An inbound link from an official router is associated with a
configured remote by its source IP; the first matching connection wins.

The behavior described here was checked against `TwinCAT.Ads.TcpRouter`
version `7.0.453`. The Go router's `0x1005` hello is a Go-to-Go extension and
must not be sent to the official router.

## Secure remote connections

Remote router traffic is plain AMS/TCP unless TLS is configured. The Go router
supports fingerprint-pinned TLS for Go-to-Go links. The official
`TwinCAT.Ads.TcpRouter` package version `7.0.453` does not expose the TLS
endpoint used by this implementation, so secure links are currently verified
end-to-end between Go routers; compatibility with the official router is
limited to plain connections.

The implementation follows the Secure ADS transport model: TLS 1.2 or later
on a separate router port (default `8016`). It supports self-signed
certificate fingerprint pinning and customer CA verification. Pre-shared keys
(PSK) are not implemented.

A remote entry can enable TLS with a `Tls` block:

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

A remote with a `Tls` block uses the TLS port `8016`. The Go-specific
`TlsPort` field can override that port. The TLS listener starts only when at
least one TLS remote is configured; a plain deployment continues to use the
AMS/TCP port `48898`.

### Certificates and trust

- **Local certificate:** On first start, the router creates a self-signed
  ECDSA P-256 certificate in the configuration directory:
  `router-tls.crt` and `router-tls.key`. The private key is created with mode
  `0600` and reloaded on subsequent starts.
- **Fingerprint pinning:** `Fingerprint` is a `sha256:` digest over the peer
  certificate's DER bytes. A mismatch rejects the connection. There is no
  fallback to plaintext or to a different certificate.
- **Trust on first use:** `TrustOnFirstUse` can store the first observed
  fingerprint in `router-tls.known`; later connections are checked against
  that stored value. The first connection is trusted without prior
  verification, which carries the usual trust-on-first-use risk.
- **Customer CA:** `CAFile` optionally adds peer-chain verification against a
  PEM CA file. Fingerprint pinning still applies.
- **Inbound links:** A TLS-configured remote arriving without TLS is refused;
  the router does not downgrade that route to plaintext.

`OfficialPeer` and `Tls` are mutually exclusive. Starting the router with both
set for the same remote is an error because the official router has no TLS
endpoint supported by this implementation.

Fingerprints are not secrets. They are stored in `settings.json` or
`router-tls.known`. TLS 1.2 is the minimum version.

TLS protects the channel between routers; it does not restrict access for
endpoints behind those routers. A secure route still carries full-access AMS
traffic.

## Go-specific extensions

The following behaviors extend the standard router interaction and are used
by the Go client and server packages.

### Peer disconnect notes

When a registered client disconnects, the router sends a peer-closed note to
each local endpoint to which that client had forwarded packets. The note uses
AMS/TCP command `AmsTcpCmdPeerClosedNote` (`0x1004`) and includes the endpoint's
AMS NetId and port (see `ams.BuildRouterNotePeerClosed`).

The Go server uses this note to remove notifications belonging to the
disconnecting client and invoke lifecycle hooks such as
`Server.OnClientDisconnect` (see the [server README](../server/README.md)).
The note is sent only to local endpoints, never across a remote-router link.

The router does not use command `0x1001` (Router Notification) for this note:
official stacks parse that command's payload as a fixed four-byte state, so a
longer payload would desynchronize the frame stream. The `0x1004` note is
unknown to the official parser, so it is restricted to local Go endpoints.

Peer-closed notes are optional Go-stack extensions. The official router does
not send them, and Go clients treat them as optional. Delivery is best-effort;
unreachable endpoints are skipped. Only clients that completed the
`PortConnect` handshake trigger a note. Remote-router connections manage their
own clients.

## Limitations

- Standalone Linux operation is experimental.
- Secure remote links are currently Go-to-Go only; secure interoperability
  with the official router is not supported by this implementation.
- PSK-based remote authentication is not implemented.
- Remote AMS traffic has full endpoint access; TLS protects the router-to-router
  transport but does not provide per-device authorization.

## Related documentation

- [Repository overview](../README.md)
- [ADS client](../client/README.md)
- [ADS server](../server/README.md)
- [Protocol specifications](../specifications/README.md)
