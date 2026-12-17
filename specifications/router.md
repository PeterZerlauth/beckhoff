# ADS Router in Go: Specification

## 0. Sources and confidence

| Mark | Source |
|---|---|
| **[C]** | Your uploaded AdsLib C++ files |
| **[U]** | Headers and `AdsLib.cpp` from github.com/Beckhoff/ADS (commit `e776ec9`), used for struct layouts and UDP |
| **[D]** | Design decision proposed by this spec |
| **[B]** | Beckhoff's description of its .NET package [`Beckhoff.TwinCAT.Ads.TcpRouter`](https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads.TcpRouter) |

## 1. What the C++ code is, and what you need in addition

AdsLib is a **client library with an in-process router** [C]. It manages routes (NetID to TCP connection), up to 128 local ports starting at 30000, request/response matching and notification delivery. It does **not** accept connections from other processes.

A standalone router also has to [D]:

1. Accept local AMS/TCP clients and assign them AMS ports.
2. Accept incoming connections from remote routers.
3. Forward frames by target NetID and port, without interpreting most payloads.
4. Clean up after clients that disappear.

| C++ file | Responsibility | Go package |
|---|---|---|
| `AdsDef.h`, `AmsNetId.cpp` | Types, constants, errors | `ams` |
| `AmsSocket.cpp` | Framing | `ams` |
| `TlsSocket.cpp` | Secure ADS | `secure` |
| `AmsConnection.cpp` | One link to a peer | `peer` |
| `AmsRouter.cpp`, `AmsPort.cpp` | Routes and ports | `router` |
| `NotificationDispatcher.cpp` | Notification parsing | not ported (client side) |
| `AdsLib.cpp` | Client API | not ported (appendix A) |

## 2. Scope

- **M1:** codec, `settings.json`, outgoing routes.
- **M2:** after the capture in 3.6: local server on 48898, port registration for Beckhoff clients and servers, local forwarding.
- **M3:** incoming peers, gateway forwarding, UDP service, saving runtime route changes.
- **M4:** Secure ADS on 8016.

Not in scope: a Go client API, hosting a PLC or system service, EtherCAT AoE, symbol caching, TPM or PKCS#11 keys.

## 3. Wire protocol

All integers are little-endian [C/U].

### 3.1 Addressing

- `NetID`: 6 bytes, written `a.b.c.d.e.f`. It is logical, not an IP address.
- `AmsAddr`: NetID + `uint16` port.
- Default local NetID: the local IPv4 of the first connection + `.1.1` [C]. A router daemon should require it in config [D].
- Parse strictly: exactly 6 parts, each 0 to 255. The C++ parser uses `atoi % 256`, which silently accepts bad input [C].

### 3.2 AMS/TCP header (6 bytes), TCP port 48898

| Offset | Size | Field |
|---|---|---|
| 0 | 2 | reserved, 0 for AMS frames [C/U] |
| 2 | 4 | length of what follows |

### 3.3 AMS header (32 bytes) [U]

| Offset | Size | Field |
|---|---|---|
| 0 | 6 | target NetID |
| 6 | 2 | target port |
| 8 | 6 | source NetID |
| 14 | 2 | source port |
| 16 | 2 | command ID |
| 18 | 2 | state flags: `0x0004` request, `0x0005` response |
| 20 | 4 | data length |
| 24 | 4 | error code |
| 28 | 4 | invoke ID |

Rules:

- AMS/TCP length must equal 32 + data length. AdsLib skips mismatching and short frames [C].
- Enforce a configurable maximum frame size (default 4 MiB) and close the link if it is exceeded [D].
- Invoke ID is never 0 for requests [C].

### 3.4 Commands

Every response starts with `result uint32`.

| ID | Command | Request data | Response data after `result` |
|---|---|---|---|
| 1 | ReadDeviceInfo | none | major u8, minor u8, build u16, name [16] |
| 2 | Read | group u32, offset u32, length u32 | length u32, data |
| 3 | Write | group u32, offset u32, length u32, data | none |
| 4 | ReadState | none | adsState u16, devState u16 |
| 5 | WriteControl | adsState u16, devState u16, length u32, data | none |
| 6 | AddNotification | group, offset, length, mode, maxDelay, cycleTime (u32 each), 16 reserved bytes | handle u32 |
| 7 | DeleteNotification | handle u32 | none |
| 8 | Notification | stream (3.5), no response | not applicable |
| 9 | ReadWrite | group, offset, readLength, writeLength (u32 each), data | length u32, data |

`maxDelay` and `cycleTime` are in 100 ns units. A response may carry an error in the AMS header with no usable payload, so check that first [C].

### 3.5 Notification stream [C]

```
length   u32          bytes following this field
stamps   u32
  timestamp u64       Windows FILETIME
  samples   u32
    handle  u32
    size    u32
    data    [size]
```

Validate every length before reading. On a malformed frame, drop that frame only. An unknown handle skips `size` bytes. A size that differs from the registered one drops the frame.

### 3.6 Local router protocol: to be captured

Local programs built on Beckhoff's clients and servers need to register a port with the router. **Beckhoff/ADS does not define this exchange:** AdsLib has its router inside the process, sends 0 in the first two bytes of the AMS/TCP header, and has no port registration.

The router needs these operations. Their command values and payloads are **unknown in this spec**:

| Operation | Needed for |
|---|---|
| Port connect | assign a free or requested port, return the local NetID |
| Port close | release the port |
| Get local NetID | clients that ask before connecting |
| Router state notification | tell clients and servers that the router starts or stops |

Capture task, required before M2:

1. Run Beckhoff's .NET TCP router [B].
2. Connect a `TwinCAT.Ads` client and server to it over loopback.
3. Record the traffic for start, port registration, a request, shutdown and a router restart.
4. Write the observed bytes into this section and turn them into golden tests.

### 3.7 UDP service, port 48899 [U]

```
cookie    u32 = 0x71146603
invokeId  u32
serviceId u32        1 = server info, 6 = add route; response sets 0x80000000
source    AmsAddr
tagCount  u32
tags      { id u16, length u16, value }
```

Tag IDs: 1 status (u32, in responses), 2 password, 5 computer name or address, 7 NetID, 12 route name, 13 username, 18 TLS fingerprint. Strings are NUL-terminated.

Add route sends the password **in clear text**. Use it only on a trusted network, and never log it.

### 3.8 Secure ADS, TCP port 8016 [C/U]

- TLS 1.2 to 1.3.
- **Shared CA mode:** client certificate, peer verified against the CA. The C++ code configures no hostname check.
- **Self-signed mode:** client certificate, peer pinned by SHA-256 certificate fingerprint. In Go use `InsecureSkipVerify` together with `VerifyConnection`, which must reject a mismatch.
- After the handshake, exchange `TlsConnectInfo` before any AMS frame.
- **Frames inside TLS have no 6-byte AMS/TCP header.** They start with the AMS header, and its data length delimits them.

`TlsConnectInfo`, 64 bytes fixed:

| Offset | Size | Field |
|---|---|---|
| 0 | 2 | total length |
| 2 | 2 | flags |
| 4 | 1 | version = 1 |
| 5 | 1 | error |
| 6 | 6 | NetID |
| 12 | 1 | username length incl. NUL |
| 13 | 1 | password length incl. NUL |
| 14 | 2 | hostname length incl. NUL, only if it exceeds 32 bytes |
| 16 | 16 | zero |
| 32 | 32 | hostname, first part |

After it: rest of hostname, username, password. Maximum hostname 1024 incl. NUL.

Flags: `0x01` response, `0x02` AMS allowed, `0x04` server info, `0x08` own file, `0x10` self-signed, `0x20` IP address, `0x40` ignore CN, `0x80` add remote, `0x100` force password check. Self-signed sets `0x10`; with a username also `0x20|0x40|0x80|0x100`.

Errors: 1 version, 2 hostname mismatch, 3 unknown certificate, 4 bad credentials. Require flags `response` and `AMS allowed`, and error 0.

## 4. Router behavior [D]

### 4.1 Route table

- `NetID -> route{name, address, type}`, loaded from and saved to `settings.json` (section 6); several NetIDs may share one peer connection.
- One connection per `(peer IP, plain or TLS)`. TwinCAT rejects or replaces duplicates from one address.
- Adding a NetID with a different host or TLS settings returns `0x506` [C].
- Sharing a connection requires matching TLS settings [C].
- Resolve DNS and dial **outside** the table lock. Concurrent adds for one NetID wait for the first attempt [C].
- Delete removes that NetID, and closes the connection when no NetID uses it.

### 4.2 Forwarding

For each frame from any link:

1. Target NetID is local: deliver to the client owning the target port, or to the router's own handler.
2. Otherwise: look up the route and send it there.
3. No route or no port: for a request, reply with error `0x07` (route) or `0x06` (port). Drop responses and notifications, and count them.

Additional rules:

- A local client may only send with its own assigned port and the router's NetID. Overwrite or reject anything else.
- Keep invoke IDs unchanged. The pair (source port, invoke ID) identifies a request.
- **Gateway forwarding is required.** A frame from one remote system for another is sent over the target's route. Both ends must be configured routes, and the source NetID must belong to the link it arrived on, so the daemon is not an open relay.
- Never send a frame back over the link it arrived on.
- Each PLC needs its own route to the other PLC's NetID, pointing at this router.
- Track forwarded requests, so that the requester gets `0x1A` at once if the target link drops.
- Accept incoming peers only if their IP matches a configured route.

### 4.3 Local ports

- Dynamic range 30000 to 30127 (configurable size). Exhaustion returns `0x508`.
- A requested fixed port is granted if free, else `0x506`.
- A port is released on port close or socket loss.
- **Local ADS servers** register their fixed port this way. The router then delivers requests for that port to them and routes their responses and notifications back.

### 4.4 Notification tracking

The router forwards notifications unchanged, but must remember handles:

- On a successful AddNotification response, record `(local port, remote AmsAddr, handle)`.
- On a successful delete, remove it.
- On client disconnect, send DeleteNotification for each remaining handle, with a timeout.
- Keep the port reserved until this cleanup ends, so a new client does not receive old notifications.

### 4.5 Connection lifecycle

- On peer loss, fail every pending request at once with `0x1A` [C].
- Close gracefully: `CloseWrite`, wait up to 1 s for the peer's EOF, then close [C]. TwinCAT may reject a quick reconnect otherwise.
- Reconnect with exponential backoff (1 s to 30 s). Notifications are lost on reconnect; report this to affected clients by closing their socket.
- Default request timeout 5 s, connect timeout 20 s [C/U].

## 5. Go design [D]

```
cmd/adsrouterd/     settings.json, signals, service, logging
ams/                NetID, Addr, Header, codec, errors
ads/                payloads needed for notification tracking
config/             load, validate and save settings.json
router/             route table, port table, forwarding
peer/               remote connection
local/              local client server
secure/             TLS and TlsConnectInfo
udp/                discovery and add route
```

```go
type NetID [6]byte
type Addr struct{ NetID NetID; Port uint16 }

type Frame struct {
    Header Header
    Data   []byte
}

type Link interface {
    Send(ctx context.Context, f Frame) error
    Receive() (Frame, error)
    Close() error
}

type Router interface {
    AddRoute(ctx context.Context, id NetID, cfg RouteConfig) error
    DeleteRoute(id NetID) error
    Forward(from Link, f Frame) error
}
```

Concurrency:

- One reader and one writer goroutine per link. The writer is fed by a bounded channel, so frames never interleave.
- A full queue must not block the reader of a shared peer. Disconnect the slow local client.
- Pending requests: `map[{port, invokeID}]chan result` with a mutex. This removes the C++ limit of one request in flight per port and connection.
- Use `context.Context` for timeouts and cancellation.

## 6. Configuration: `settings.json`

One file holds the router settings **and is the store for routes**. It is the same on Linux and Windows. The format follows Beckhoff's .NET TCP router [B].

```json
{
  "AmsRouter": {
    "Name": "MyLocalSystem",
    "NetId": "192.168.1.20.1.1",
    "TcpPort": 48898,
    "RemoteConnections": [
      {
        "Name": "RemoteSystem1",
        "Address": "RemoteSystem1",
        "NetId": "192.168.1.21.1.1",
        "Type": "TCP_IP"
      },
      {
        "Name": "RemoteSystem2",
        "Address": "192.168.1.22",
        "NetId": "192.168.1.22.1.1",
        "Type": "TCP_IP"
      }
    ]
  },
  "Logging": {
    "LogLevel": {
      "Default": "Information",
      "System": "Information",
      "Microsoft": "Information"
    },
    "Console": {
      "IncludeScopes": true
    }
  }
}
```

### Fields

| Key | Required | Default | Meaning |
|---|---|---|---|
| `AmsRouter.Name` | no | host name | name of this router |
| `AmsRouter.NetId` | yes | none | local NetID |
| `AmsRouter.TcpPort` | no | 48898 | port for **remote** routers |
| `AmsRouter.LoopbackIP` | no | `127.0.0.1` | address for **local** programs [B] |
| `AmsRouter.LoopbackPort` | no | 48898 | port for **local** programs [B] |
| `RemoteConnections[].Name` | yes | none | unique route name |
| `RemoteConnections[].Address` | yes | none | host name or IP |
| `RemoteConnections[].NetId` | yes | none | NetID of the remote system |
| `RemoteConnections[].Type` | no | `TCP_IP` | only `TCP_IP` in the first release |
| `Logging.LogLevel.Default` | no | `Information` | `Trace`, `Debug`, `Information`, `Warning`, `Error`, `Critical`, `None` |
| `Logging.LogLevel.System`, `.Microsoft` | no | ignored | .NET categories, accepted and preserved |
| `Logging.Console.IncludeScopes` | no | `false` | add connection context (route, peer, local port) to log lines |

### Ports and listeners

- `TcpPort` overrides the port for remote systems, `LoopbackPort` the port for local programs [B].
- When both are equal, open one listener and treat connections from loopback addresses as local.
- A loopback connection that never sends port connect (for example AdsLib's `adstool`) is handled as a remote peer and needs a route.
- Outgoing connections still go to 48898 on the remote system, and remote systems will expect 48898 here.

### Loading

- Path: `--config <file>`, otherwise `settings.json` next to the executable.
- Validate before starting: valid NetIDs, port 1 to 65535, unique route names and NetIDs, no route using the local NetID, known `Type`. On failure, exit with a message naming the field.
- A host name that does not resolve, or an unreachable PLC, is not a startup error. The router retries that route.

### Saving routes

- Routes added or deleted at runtime are written back to `RemoteConnections`.
- One goroutine does all writes. Write a temporary file in the same directory, sync it, then rename it over `settings.json`.
- Preserve keys the router does not know.
- If saving fails, the route change fails and the old route table stays.
- Manual edits take effect after a restart. A runtime save overwrites edits made since startup.

### Linux and Windows

- Build and test both in CI.
- Run under systemd on Linux and as a Windows service on Windows.
- The account needs write access to the directory of `settings.json`.
- On Windows with TwinCAT installed, 48898 is taken: set other `TcpPort` and `LoopbackPort` values, and configure local programs to match.

## 7. Error codes [C]

| Code | Meaning |
|---|---|
| `0x06` | target port not found |
| `0x07` | missing route |
| `0x19` | no memory |
| `0x1A` | TCP send error |
| `0x506` | port already in use |
| `0x507` | port not registered |
| `0x508` | no more ports |
| `0x701` | service not supported |
| `0x705` | invalid size |
| `0x741` | invalid parameter |
| `0x745` | timeout |
| `0x748` | port not open |
| `0x752` | notification handle not found |
| `0x754` | invalid response |

## 8. C++ behavior not to copy [C]

These come from reading the code; none were reproduced by running it.

1. **Route deletion on shared connections:** `DelRoute` erases the mapping only when the connection's total `refCount` reaches 0, so a deleted NetID can stay routable.
2. **Early notifications:** the handle is registered after the Add response wakes the caller, so a fast first sample can be dropped. In Go, register it in the reader before processing the next frame.
3. **Unlocked access:** `AmsRouter::AdsRequest` reads the port timeout without a lock and uses a raw connection pointer that `DelRoute` could destroy.
4. **Timeout mid-frame:** `ReceiveFrame` may skip the full remaining length after a partial read, which would desynchronize the stream. In Go, read the whole frame first, then dispatch.
5. **No frame size limit** on incoming data.

## 9. Testing and acceptance

- Golden byte tests for every header and payload.
- Fuzz (`go test -fuzz`) the frame, notification, UDP and `TlsConnectInfo` decoders.
- Fake peer tests: timeout, late response, disconnect, short and oversized frames.
- `go test -race` in CI.
- Interop, local: a client and a server built with Beckhoff's .NET `TwinCAT.Ads` library, and your own programs.
- Interop, remote: `adstool` and, if available, a PLC or TwinCAT VM.
- Gateway: two remote peers exchange requests and notifications through the router.
- Compare behavior with Beckhoff's .NET TCP router, which offers neither port 10000 nor Secure ADS [B].
- Native `TcAdsDll` clients are unverified. Test them before promising support.

Done when: 100 concurrent requests from one test client all match correctly; killing a client removes its PLC notifications; unplugging the PLC fails pending requests immediately; no race detector findings.

## 10. Decisions and open points

Decided:

- The router runs on Linux and Windows.
- `settings.json` configures the router, can override the ports, and stores the routes.
- Local programs are your own and official Beckhoff clients and servers, on the same machine.
- Gateway forwarding between remote systems is required.
- On PLC connection loss, affected clients are disconnected.
- Plain ADS first, Secure ADS later (it will need extra keys per route).
- The Go client API is **not** part of this project.

Open: which Beckhoff clients and servers (and versions) you use, expected load, and whether a PLC or TwinCAT VM is available.

## Appendix A: method names for a later client library

Not part of this project. Recorded so the names are not lost.

| C++ | Go method |
|---|---|
| `AdsPortOpenEx` / `CloseEx` | `Open` / `Close` |
| `AdsSyncReadReqEx2` | `Read` |
| `AdsSyncWriteReqEx` | `Write` |
| `AdsSyncReadWriteReqEx2` | `ReadWrite` |
| `AdsSyncReadStateReqEx` | `ReadState` |
| `AdsSyncWriteControlReqEx` | `WriteControl` |
| `AdsSyncReadDeviceInfoReqEx` | `ReadDeviceInfo` |
| `...AddDeviceNotificationReqEx` | `AddDeviceNotification` |
| `...DelDeviceNotificationReqEx` | `DeleteDeviceNotification` |
