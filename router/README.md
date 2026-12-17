# AMS Router (Go)

An experimental AMS/TCP router for Go. It connects ADS clients and servers on
one or more machines and is intended to fill the same role as Beckhoff's
`TwinCAT.Ads.TcpRouter`.

The router implements the AMS/TCP registration and framing protocol used by
TwinCAT clients and servers. It also supports links to other AMS routers,
including compatibility with the official Beckhoff router for plain TCP
connections.

> **Status:** Experimental. In particular, standalone Linux operation is
> still subject to the limitations described below.

## What it does

- Accepts local ADS client and server connections over AMS/TCP.
- Handles the `PortConnect` / `PortClose` registration handshake, including
  `GetLocalId` (`0x1002`) so official clients can discover the router's AMS
  NetId.
- Assigns dynamic AMS ports to clients that register with `UNFIXEDPORT`
  (port `0`).
- Forwards AMS traffic between local endpoints and configured remote systems.
- Tracks device notification handles and deletes a disconnecting client's
  registrations, so stale samples never reach a new client on a reused port
  (see [Device notification tracking](#device-notification-tracking)).
- Maintains remote-router links and reconnects after a link is lost.
- Optionally secures router-to-router links with Secure ADS (TLS on port
  `8016`, self-signed certificates pinned by SHA-256 fingerprint); client and
  server connections stay plain AMS/TCP.
- Optionally responds to AMS/UDP `ServerInfo` discovery requests.
- Optionally manages remote routes at runtime over AMS/UDP route services
  (AddRoute / DeleteRoute / ReadRoutes), persisting changes to
  `settings.json`.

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
| `TcpPort` | Local AMS/TCP listen port. If absent or `0`, the router uses the standard port `48898` (`0xBF02`). Plain remote connections use port `48898`. The official route schema has no per-route plain TCP port. |
| `ListenAddress` | Go-router extension. Local bind address; defaults to loopback (`127.0.0.1`). Set to `0.0.0.0` to accept connections from other hosts, for example in a container. The official router ignores this additional field. |
| `RemoteConnections` | Remote AMS systems reachable over TCP/IP. `Address` can be a hostname or IP address. Entries whose `Type` is not `TCP_IP` are skipped. An entry may set `TLSEnabled` and `TLSFingerprint` to dial that remote over Secure ADS instead; see [Remote router connections](#remote-router-connections). |
| `UdpDiscoveryPort` | Optional AMS/UDP discovery port. Absent or `0` disables discovery. When enabled, the router answers `ServerInfo` requests with its NetId, host name, and description, and handles the route-management services described in [Runtime route management](#runtime-route-management). A discovery bind failure disables discovery but does not prevent the router from starting. |
| `TLSEnabled` | Go-router extension. Enables the Secure ADS listener for router-to-router links on `TLSPort` (default `8016`); requires `TLSCertFile`/`TLSKeyFile`. The official router ignores this field. |
| `TLSCertFile` / `TLSKeyFile` | Go-router extension. PEM certificate and key of the router's self-signed Secure ADS certificate. Required when TLS is enabled or any remote is dialed over TLS. |
| `TLSPort` | Go-router extension. Secure ADS listen port; defaults to the standard port `8016`. |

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

## Device notification tracking

The router watches the Add/DeleteDeviceNotification commands that pass through
it. When a client registers a device notification, the router records the
server-assigned handle against that client; handles the client deletes itself
are forgotten. When the client disconnects — even if it never deleted its
registrations — the router sends a `DeleteDeviceNotification` to every server
the client still holds a handle with, so the servers stop pushing to the dead
route. The disconnected client's port is then held out of the dynamic
assignment pool for a short cleanup window, so a new client cannot reuse it and
receive the old client's stale samples.

This covers local clients. Handles that remote subscribers hold on a local
server are not cleaned up when a remote link drops (see
[the spec](../specifications/router_specs.md)).

## Remote router connections

Each entry in `RemoteConnections` defines a route to another AMS system.

The Go router dials each configured remote on the standard AMS/TCP port
`48898`, adopts the connection as a remote route, and reconnects after a
dropped link using exponential backoff, capped at 30 seconds; TCP keepalive
detects half-open connections.

Remote links use the official no-handshake model: the connection carries
ordinary AMS frames and the source IP supplies the peer's NetId. An inbound
connection is adopted as a remote route when its source IP matches a
configured `RemoteConnections` entry and no route for that NetId exists yet.
The first matching connection wins and a duplicate is closed, so two routers
that dial each other converge on one link. Unknown source IPs are refused. A
remote configured with the router's own listen address is skipped, because the
outbound dial would be a self-connection; its route can only come up inbound.
This is the same identification path the official router uses; it was checked
against `TwinCAT.Ads.TcpRouter` version `7.0.453`.

### Secure ADS (router-to-router TLS)

A remote entry with `TLSEnabled` is dialed over Secure ADS instead: the
router connects to the peer's TLS port (`8016` by default), verifies the
peer's self-signed certificate against its pinned `TLSFingerprint` (SHA-256,
lowercase hex), and exchanges `TlsConnectInfo` before any AMS frame. Frames
inside TLS carry no 6-byte AMS/TCP header. The peer adopts the inbound link
by the NetId carried in `TlsConnectInfo`, but only when that NetId is a
configured TLS remote whose pinned fingerprint matches the certificate the
peer presented — a certificate never authenticates a route for a different
NetId. Client-to-router and server-to-router connections are never affected;
they stay plain AMS/TCP.

The official Beckhoff router does not implement Secure ADS, so TLS links only
exist between Go routers; a TLS-configured remote cannot talk to the
official router.

## Runtime route management

When `UdpDiscoveryPort` is enabled, the router also answers the AMS/UDP
route-management services on that port, so routes can be managed on a running
router instead of only through its configuration file:

- **AddRoute** (service `6`) adds a remote route: the request carries the
  peer's NetId and IP address, optionally a route name (it defaults to the
  NetId string). The router starts the outbound link to the peer and writes
  the route to `settings.json`.
- **DeleteRoute** (service `7`) removes a route by NetId or route name, ends
  its connect loop, closes the live link, and updates `settings.json`.
- **ReadRoutes** (service `8`) lists the configured routes as NetId, IP
  address and route name.

Every answer carries a result code; `0` means success. The non-zero codes
are implementation-defined for this router: the tested official managed
router (`TwinCAT.Ads.TcpRouter` 7.0.453) does not answer these services, so
they are a Go-stack extension in the native TwinCAT model.

Route changes are persisted back to the configuration file the router was
started with, atomically and without dropping fields the router does not
model. If a change cannot be persisted, it is rolled back, so the live route
table and `settings.json` stay consistent.

## Limitations

- Standalone Linux operation is experimental.
- Remote AMS traffic has full endpoint access; the router provides no
  per-device authorization.
- Secure ADS links only exist between Go routers: the official Beckhoff
  router does not implement Secure ADS, so interoperability with it is not
  established.

## Related documentation

- [Repository overview](../README.md)
- [ADS client](../client/README.md)
- [ADS server](../server/README.md)
- [Protocol specifications](../specifications/README.md)
