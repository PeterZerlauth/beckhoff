# AMS Router (Go)

An experimental AMS/TCP router written in Go. It connects ADS clients and
servers across local and remote AMS systems, providing the routing role of
Beckhoff's `TwinCAT.Ads.TcpRouter`.

The router implements the AMS/TCP registration and framing protocol, including
`PortConnect`, `PortClose`, and the `GetLocalId` request (`0x1002`) used by
official clients to discover the router's AMS NetId. Frames use the 6-byte
AMS/TCP header followed by the 32-byte AMS header, including the AMS state
flags.

> **Status:** Experimental. Standalone Linux operation and some Go-specific
> extensions are still evolving. Review the compatibility and security notes
> below before using the router outside a development environment.

## Capabilities

- AMS/TCP client registration and dynamic AMS port allocation.
- Routing between local ADS clients and servers.
- Configurable links to remote AMS routers.
- Automatic reconnection of dropped remote links.
- Optional UDP `ServerInfo` discovery responses.
- Optional TLS protection for Go-to-Go remote router links.
- Go-specific peer-disconnect notifications for local endpoints.

## Quick start

### 1. Install the package

```sh
go get github.com/PeterZerlauth/beckhoff
```

### 2. Create `settings.json`

The router reads `settings.json` from its working directory. The configuration
uses the `appsettings.json` layout of the official Beckhoff
`TwinCAT.Ads.TcpRouter` package. The same configuration file can be used by
both routers; Go-specific fields are ignored by the official router.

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

### 3. Start the router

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
		log.Fatalf("start router: %v", err)
	}

	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, os.Interrupt)
	defer signal.Stop(shutdown)

	<-shutdown
	r.Stop()
}
```

The example starts the router using the `settings.json` in the process working
directory and stops it when it receives an interrupt signal.

## Configuration

The following fields are read from the `AmsRouter` section of `settings.json`.

| Field | Description |
|---|---|
| `Name` | Informational router name. |
| `NetId` | AMS NetId assigned to this machine. Local devices share this NetId and are distinguished by their AMS ports. |
| `TcpPort` | Local AMS/TCP listen port. `0` or an omitted value selects the standard port `48898` (`0xBF02`). This setting controls the local listener; outbound plain remote links use port `48898`. |
| `ListenAddress` | Local bind address. An empty or omitted value binds to `127.0.0.1`. Set this to an address such as `0.0.0.0` to accept connections from other hosts, including clients outside a container. This is a Go-specific field and is ignored by the official router. |
| `RemoteConnections` | Remote AMS systems reachable over TCP/IP. Each entry defines one remote route. `Address` can be a hostname or IP address. Entries whose `Type` is not `TCP_IP` are skipped. |
| `UdpDiscoveryPort` | Optional UDP port for the AMS/UDP discovery responder. `0` or an omitted value disables discovery. When enabled, the router responds to `ServerInfo` requests with its NetId, host name, and description. A discovery bind failure disables discovery but does not prevent the router from starting. |

Additional configuration sections, such as `Logging`, are ignored if they are
not used by this router. This allows an official router configuration file to
be reused without removing unrelated sections.

### Non-default TCP port

If `TcpPort` is not `48898`, configure ADS clients and servers to use the same
router address:

```go
c.SetRouterAddress("127.0.0.1:50000")       // client
srv.SetRouterAddress("127.0.0.1:50000")     // server
```

### Client port allocation

Clients register with `UNFIXEDPORT` (port `0`). The router assigns a free
dynamic AMS port from `32768` through `65534`. Local devices share the
machine's AMS NetId; the AMS port identifies each device.

## Remote router links

Each entry in `RemoteConnections` defines a route to another AMS system.

### Connection behavior

- **Outbound:** The router connects to the remote system on port `48898` for
  plain AMS/TCP links and sends a router hello (`0x1005`), a Go-specific
  extension, before adopting the connection as a remote route.
- **Inbound:** A Go router accepts a hello only for a configured remote NetId.
  Unconfigured NetIds are refused. An official router does not send this hello;
  it identifies remote routers by source IP instead. An inbound connection
  from a configured remote address can therefore be adopted without a hello.
- **Duplicate links:** If both routers initiate a connection, the first
  connection is kept and the duplicate is closed.
- **Reconnection:** Dropped routes are dialed again automatically using
  exponential backoff capped at 30 seconds. TCP keepalive is used to detect
  half-open connections.

### Connecting to the official Beckhoff router

The official `TwinCAT.Ads.TcpRouter` does not send a router hello. Its frame
parser accepts a fixed set of commands and closes connections on unknown
commands, including the Go router's `0x1005` hello. Configure a remote route
with `OfficialPeer: true` to disable the hello:

```json
{
  "Name": "TwinCATSystem",
  "Address": "192.168.1.21",
  "NetId": "192.168.1.21.1.1",
  "Type": "TCP_IP",
  "OfficialPeer": true
}
```

The official router identifies the connection by its source IP. The Go router
then carries ordinary AMS frames over the link. This behavior was verified
against `TwinCAT.Ads.TcpRouter` version `7.0.453`.

See [specs/README.md](../specs/README.md) §4.4 for the wire-level details.

> Plain remote links are not encrypted. ADS traffic on a route has full AMS
> access; see [Secure remote connections](#secure-remote-connections) before
> exposing a router link to an untrusted network.

## Secure remote connections

The router supports fingerprint-pinned TLS for Go-to-Go remote links. The
transport-security model follows the Secure ADS approach: TLS protects the
router-to-router channel, rather than adding authentication to individual ADS
commands.

### Compatibility

The Go implementation supports self-signed certificate pinning and CA-based
verification between Go routers. The official `TwinCAT.Ads.TcpRouter` package
(version `7.0.453`) does not expose the TLS endpoint used by this implementation,
so secure Go-to-Go links are tested between Go routers. Compatibility with an
official router is available over plain AMS/TCP only.

Pre-shared-key (PSK) support is not implemented.

### Configuration

Add a `Tls` block to a remote connection to enable TLS for that route:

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

A TLS-enabled remote uses port `8016` by default. The Go-specific `TlsPort`
setting overrides this port. The TLS listener starts only when at least one
remote is configured for TLS; plain deployments use the AMS/TCP listener
without requiring the TLS port.

The TLS configuration supports:

- **Fingerprint pinning:** `Fingerprint` is the SHA-256 fingerprint of the
  peer certificate's DER bytes, written as `sha256:<hex>`. A mismatch rejects
  the connection. The router does not silently fall back to plaintext or
  accept a replacement certificate.
- **Trust on first use:** `TrustOnFirstUse` can record the first peer
  fingerprint in `router-tls.known` and verify it on later connections. The
  first connection is trusted without prior verification, so provision
  fingerprints out of band when that initial trust cannot be accepted.
- **CA verification:** `CAFile` optionally supplies a PEM-encoded CA
  certificate. The peer chain is checked against that CA in addition to
  fingerprint pinning.
- **No plaintext downgrade:** A remote configured for TLS is rejected if it
  connects without TLS. For inbound TLS links, the remote NetId is identified
  by the router hello before the configured pin is enforced.

`OfficialPeer` and `Tls` cannot be used together. The official router has no
TLS endpoint compatible with this implementation, so this configuration
causes router startup to fail.

### Certificates and trust data

On first start, the router generates a self-signed ECDSA P-256 certificate in
the configuration directory:

- `router-tls.crt` — certificate.
- `router-tls.key` — private key, written with file permissions `0600`.
- `router-tls.known` — fingerprints recorded by trust-on-first-use.

The certificate and key are reused on subsequent starts. TLS 1.2 is the
minimum supported version. Fingerprints are identifiers, not secrets, and are
stored in `settings.json` or `router-tls.known`.

TLS protects the connection between routers. It does not restrict the AMS
operations available to endpoints behind those routers; treat a trusted route
as access to the AMS traffic carried over it.

## Go-specific protocol extensions

These behaviors are extensions to the official AMS/TCP router protocol. They
are intended for communication with Go endpoints and are not sent to remote
routers that may reject unknown commands.

### Router hello (`0x1005`)

Go routers use a hello frame to identify a configured remote NetId when
establishing Go-to-Go remote links. Set `OfficialPeer: true` to omit this frame
when connecting to the official Beckhoff router.

### Peer-disconnect note (`0x1004`)

When a registered client disconnects, the router sends a peer-closed note to
each local endpoint to which that client had forwarded packets. The note uses
`AmsTcpCmdPeerClosedNote` (`0x1004`) and includes the endpoint's AMS NetId and
port. Servers use it to remove notifications associated with the disconnected
client and invoke lifecycle hooks such as
[`Server.OnClientDisconnect`](../server/README.md).

The router sends this note only to local endpoints, never to remote router
links. It does not use command `0x1001` (Router Notification): official stacks
interpret that command's payload as a fixed four-byte state, so sending a
longer note there would break frame parsing. The `0x1004` command is also not
recognized by the official frame parser, which is why it must remain local.

Peer-disconnect notes are best-effort and optional. The official router does
not send them, Go clients ignore them, and only clients that completed the
`PortConnect` registration handshake trigger the announcement. Remote router
links manage their own clients.

## Limitations and compatibility notes

- Standalone Linux operation is experimental.
- Secure remote links are supported between Go routers; the official router
  compatibility path is plain AMS/TCP.
- PSK-based remote authentication is not implemented.
- Router hello (`0x1005`) and peer-disconnect note (`0x1004`) are Go-specific
  extensions, not commands to send to an official router.
- Remote links carry AMS traffic with full access to the routed AMS system;
  TLS protects the link but does not add per-device authorization.

## Related documentation

- [Repository overview](../README.md)
- [Protocol specifications](../specs/README.md)
- [ADS server](../server/README.md)
- [ADS client](../client/README.md)
