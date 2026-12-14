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

Official files with extra sections (e.g. `Logging`) load as-is — unknown keys
are ignored. If the router is configured with a non-default `TcpPort`, point
clients and servers at it with `SetRouterAddress("host:port")`:

```go
c.SetRouterAddress("127.0.0.1:50000") // client
srv.SetRouterAddress("127.0.0.1:50000") // server
```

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
`AmsTcpCmdRouterNote` (0x1001) carrying a peer-closed note (note type 1, the
endpoint's AMS NetId and port — see `ams.BuildRouterNotePeerClosed`). Servers
use this to reap the disconnecting client's device notifications and fire
lifecycle hooks (see `Server.OnClientDisconnect` in
[server/README.md](../server/README.md)).

Notes are a **Go-stack extension**: the official router never sends them,
and Go endpoints treat them as optional (clients drop them). The announcement
is best effort — a peer that is gone or unreachable is skipped — and only
registered clients (those that completed the PortConnect handshake) announce;
remote-router connections manage their own clients.

## Limitations

The router for standalone operation on Linux is **experimental**.

See the [repository README](../README.md) for the project overview and the
[server](../server/README.md) / [client](../client/README.md) READMEs for the
other components.