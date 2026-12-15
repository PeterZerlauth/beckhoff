# AMS/ADS protocol notes — hidden and de facto features

Undocumented, de facto details of the Beckhoff AMS/ADS protocol, gathered
while building this stack and checked against the official stack through
cross-stack testing. Each note says what the Go stack does about it.

Sources are marked: **[live]** (cross-stack tests in `interop/` or
`integration/`), **[bench]** (benchmark runs documented in the root README).

## 1. AMS/TCP framing

### TcpHeader — 6 bytes

| Offset | Size | Field |
|---|---|---|
| 0 | 2 | Command / flags word |
| 2 | 4 | `cbSize` — size of everything after this header, LE32 |

Commands in use:

| Value | Meaning |
|---|---|
| `0x0000` | AMS packet (normal traffic) |
| `0x0001` | Port close (deregister) |
| `0x1000` | Port connect (register) |
| `0x1001` | Router notification |
| `0x1002` | Get local NetId |
| `0x1003` | Get runtime type |
| `0x1004` | **Go extension**: peer-closed note (see §4.3) |
| `0x1005` | **Go extension**: router hello (see §4.4) |

### AMS header — 32 bytes

| Offset | Size | Go field | Official name |
|---|---|---|---|
| 0 | 6 | TargetNetId | Target NetId |
| 6 | 2 | TargetPort | Target Port |
| 8 | 6 | SourceNetId | Sender NetId |
| 14 | 2 | SourcePort | Sender Port |
| 16 | 2 | CommandID | CommandId |
| 18 | 2 | StateFlags | StateFlags |
| 20 | 4 | DataLength | `cbData` |
| 24 | 4 | ErrorCode | ErrCode |
| 28 | 4 | InvokeID | `hUser` |

Field order verified by cross-stack interop **[live]**.

### State flags (ushort, bit field)

`Response=0x0001`, `NoReturn=0x0002`, `AdsCommand=0x0004`, `SysCommand=0x0008`,
`HighPriority=0x0010`, `TimeStampAdded=0x0020`, `Udp=0x0040`, `InitCmd=0x0080`,
`Broadcast=0x8000`.

- **Request** := `AdsCommand` set and `Response` clear.
- **Response** := `(flags & 0x0005) == 0x0005`.
- Server pushes (device notifications) travel as **requests** — the official
  client dispatches command 8 only from its request path and drops
  response-flagged frames.

### The reserved router command space (0x1000–0x100F)

The official stack accepts flags `0x0000–0x0001` and `0x1000–0x100F`;
everything else is a protocol error. Within the reserved range,
`0x1000–0x1003` are assigned (PortConnect, Router Notification, GetLocalId,
GetRuntimeType). **Unknown-but-valid flags are consumed frame-by-frame
(exactly `cbSize` bytes) and ignored** — the official receive loop's
fallback. This is the safe channel for Go extensions: `0x1004` carries the
peer-closed note without breaking official stacks.

### Official receive-loop failure modes

Two conditions make the official stack close the connection (its loopback
client) instead of resynchronising:

1. **Invalid TcpHeader flags** (outside the valid ranges above).
2. **CbData mismatch**: the AMS header's `cbData` must equal
   `TcpHeader.cbSize - 32`; a mismatch is treated as corruption.

Any Go extension frame must therefore keep the TCP length and AMS `cbData`
consistent, or the official peer drops the connection.

## 2. Router handshake

### PortConnect / PortClose

- Register: `[cmd 0x1000][len=8][NetId 6][Port LE16]`.
- Response carries the assigned port: `[cmd 0x1000][len=8][NetId 6][Port LE16]`.
- Deregister: `[cmd 0x0001][len=8][NetId 6][Port LE16]`.

### UNFIXEDPORT — dynamic port assignment **[live]**

Clients register with port 0 (`UNFIXEDPORT`); the router assigns a free
dynamic AMS port from **32768–65534**. All local devices share the machine
NetId; devices are told apart by AMS port only.

### GetLocalId (0x1002) **[live]**

Official clients use `GetLocalId` to discover the router's local NetId
before registering. The Go router answers it; without it, official
clients cannot learn the NetId to use in their PortConnect.

### GetRuntimeType (0x1003)

Last assigned command in the reserved space. Payload not reproduced here;
the Go router does not implement it.

## 3. AMS/UDP broadcast discovery

### Message format (UDP 48899)

TwinCAT tooling discovers routers and targets over UDP broadcast on port
**48899** (0xBF03, the official `UDPDISCO_PORT`). Every message is a flat
little-endian struct:

| Offset | Size | Field |
|---|---|---|
| 0 | 4 | magic cookie: `0x71146603` (`0xDE40F297` also accepted) |
| 4 | 4 | invoke ID (echoed in the response) |
| 8 | 4 | service ID (low 31 bits) \| response flag (bit 31) |
| 12 | 8 | AMS address: NetId (6 bytes) + port (u16) |
| 20 | 4 | tag count |
| 24 | … | tags: `{u16 tag ID, u16 length, payload}` × count |

String payloads are UTF-8 with a trailing NUL (the length includes it).
Official services: ServerInfo (1), AddRoute (6), DeleteRoute (7),
ReadRoutes (8). Notable tags: Result (1, i32 error code), TcVersion (3,
4 bytes: u8 version, u8 revision, u16 build), ComputerName (5),
Description (6), NetId (7, 6 bytes), IPAddress (8), Temporary (9),
RouteName (12), Fingerprint (18), FQDNName (20).

### Go implementation **[live]**

`adsutility` implements the codec (both cookie variants, both directions)
plus a `Discover` client helper (broadcast or unicast, dedup by NetId,
timeout-bounded). The Go router answers ServerInfo requests with its
NetId, host name and description when `UdpDiscoveryPort` is configured
(official field; 0 disables the responder). The route-management services
(AddRoute/DeleteRoute/ReadRoutes) are not implemented — Go router routes
come from its configuration, not from discovery. Codec compatibility is
checked in both directions against the official
`UdpDiscoveryTagFactory`/`StringMarshaler` (`interop/csharp/UdpDisco`).

**Official router behaviour (verified empirically, 2026-12):** the managed
`AmsTcpIpRouter` (TwinCAT.Ads.TcpRouter 7.0.453) binds **no UDP socket at
all** — it stores the configured discovery port but never listens on it —
so it answers no UDP discovery service, not even ServerInfo, and its route
table is managed only through the in-memory `IAmsRouter` API. UDP route
management belongs to the native TwinCAT router that XAE uses. Pinned by
`interop/route_services_test.go` (`interop/csharp/RouteDiscoHost`): the
test sends all four services to a running official router (liveness proven
via its TCP loopback port) and requires silence; the Go router behaves the
same for the route services.

## 4. Router notes

### 4.1 Command 0x1001 (Router Notification)

The official router's note format is **not publicly documented**: a 0x1001
frame's body is parsed as a **fixed 4-byte state**. A longer payload on 0x1001
desynchronises the official frame stream — the next bytes are parsed as a
garbage TcpHeader, which (per §1) closes the connection.

### 4.2 Consequence for extensions

Any Go-specific router note **must not** use 0x1001. `0x1004` (unassigned,
reserved space, officially ignored) is the safe slot.

### 4.3 Peer-closed note (Go extension)

When a registered client disconnects, the Go router announces it to every
local endpoint that client had forwarded packets to: frame
`[cmd 0x1004][len=10][noteType=1 LE16][NetId 6][Port LE16]` (see
`ams.BuildRouterNotePeerClosed`). Go servers use it to reap device
notifications and fire `Server.OnClientDisconnect`. Official routers never
send notes like this, and the official frame parser rejects unknown command
flags — 0x1004 included — by closing the connection (verified with raw
sockets against 7.0.453), so Go sends 0x1004 **only to local endpoints**,
never to a remote router link. Verified end-to-end in `interop/` scenario
1b **[live]**.

### 4.4 Router hello (Go extension)

Router-to-router links are announced with a hello:
`[cmd 0x1005][len=6][NetId 6]` (see `ams.BuildRouterHello`). The dialing
router sends it right after connecting; the peer adopts the connection as a
remote route — but only for a NetId that is a configured `RemoteConnection`
(gate), and only if no route for that NetId exists yet (**first wins**: two
routers that dial each other converge on one link, the loser closes). The
connection then carries plain AMS frames in both directions.

The official stack identifies remote-router connections **by source address**
instead — no handshake at all: an inbound connection is matched against the
configured routes' IP addresses **at TCP-accept time**, before any frame is
read, and the dialing side just connects. The official frame parser knows
only a fixed set of commands (AMS data, port connect/close, GetNetId,
GetRuntimeType) and **closes the connection on anything else** — 0x1005
included (verified with raw sockets against 7.0.453). A Go router therefore
dials official peers **hello-less** (`OfficialPeer: true` in the remote
connection): the official side adopts the link by source IP, and the
connection then carries plain AMS frames in both directions. The hello
remains the default for Go↔Go links, where the NetId announcement is the
trust anchor (also useful behind NAT, where source-IP matching cannot work).

A dropped route is re-dialed automatically (exponential backoff, capped);
TCP keepalive detects half-open links.

## 5. Device notifications

### Registration — AddDeviceNotification (command 0x0006)

Official request layout **[live]**:

| Offset | Size | Field |
|---|---|---|
| 0 | 4 | Index Group |
| 4 | 4 | Index Offset (the symbol handle when registered on 0xF005) |
| 8 | 4 | Length (sample size) |
| 12 | 4 | TransMode |
| 16 | 4 | Max Delay (100ns ticks; advisory) |
| 20 | 4 | Cycle Time (100ns ticks; SERVERCYCLE only) |
| 24 | 16 | reserved (official servers expect zero; Go does not enforce) |

The response carries `[Result 4][Notification Handle 4]`.

Trans modes: `0` no-trans, `3` server-cycle, `4` server-on-change
(`1`/`2` are client-driven; the Go server rejects them with
`DeviceTransModeNotSupported`).

### Index groups for notification targets

- Raw address: any index group/offset (the Go server matches writes at the
  registered address).
- **By symbol handle**: `ADSIGRP_SYM_VALBYHND (0xF005)` with the variable
  handle as index offset — the flow the official client uses for path-based
  notifications. The official client resolves the symbol path to a handle
  first (`CreateVariableHandle`), then registers on 0xF005; on error `0x0711`
  (DeviceSymbolVersionInvalid) it resurrects the handle and retries once.
- **Device state**: `ADSIGRP_DEVICE_DATA (0xF100)`, offset 0, 4 bytes — the
  official state-change flow, see below.

### Device state-change notification **[live]**

The official client raises `AdsStateChanged` whenever the target's ADS state
changes. It registers an on-change device notification on
`ADSIGRP_DEVICE_DATA (0xF100)` (offset 0, 4 bytes); the server pushes
`[adsState u16][deviceState u16]` — the official `StateInfo` layout — whenever
the state changes. The official client collapses duplicate pushes against its
cached state.

The Go stack implements both sides: `Server.SetState`/`SetDeviceState` and a
`WriteControl` request (the official 8-byte layout `[adsState u16][deviceState
u16][length u32]`; the device word is optional for older clients) fire the
notification, and the client's `RegisterStateNotification` subscribes with the
same client-side dedupe.

### Push format — command 0x0008 (server → client)

```
Length     4 bytes   size of everything after this field
Stamps     4 bytes   stamp count (1 per push in practice)
TimeStamp  8 bytes   Windows FILETIME (100 ns since 1601-01-01)
Samples    4 bytes   sample count
  per sample:
  Handle   4 bytes   notification handle
  Size     4 bytes   sample size
  data     n bytes
```

Official parser: the first uint32 is skipped, the second is the stamp count,
then stamps are read as `[FileTime 8][SampleCount 4]` + samples. The Go
encoder/decoder matches exactly (`ads.BuildNotificationStream`,
`ads.ParseNotificationStream`).

### On-change baseline semantics **[live]**

The Go server snapshots the current value as baseline at registration and
pushes only on actual change. A sample read that fails at push time is
logged (warn) and skipped — a silent skip once made an interop failure
invisible (`interop/` scenario 3).

### Handle lifecycle **[live]**

Releasing a symbol handle (`ADSIGRP_SYM_RELEASE_HANDLE 0xF006`) tears down
the device notifications registered on it — official servers stop pushing
once a handle is invalid. The Go SymbolicServer mirrors this.

### Notification invalidation (zero-size pushes)

Official servers send zero-size notifications when a notification handle
becomes invalid (e.g. after a PLC program download); the official C# client
raises `AdsNotificationsInvalidated` for them.

### Sum notifications (batch registration)

The official client supports `SumAddNotifications` / `SumDeleteNotifications`
— batch (de)registration of many notifications in one command
(`ADSIGRP_SUMUP_ADD_NOTIFICATION` / `..._DEL_NOTIFICATION`, 0xF085/0xF086).
The Go stack does not implement the notification batches; its servers answer
those groups with `DeviceServiceNotSupported`, so official clients fall back
to discrete registrations. The SumRead/SumWrite batch commands are
implemented — see §6.

### Typed notifications (AdsNotificationEx)

The official client can register notifications with an `AnyType` description,
delivering typed values (`AdsNotificationEx` event). The Go stack pushes raw
samples only.

### Official cyclic notification behaviour **[bench]**

- Raw index-group cyclic registration: rejected by the official C# server
  with `DeviceServiceNotSupported (0x0701)` — reproduced from both the Go
  and the official C# client.
- Symbol-path cyclic notifications: accepted, but the official server merges
  or skips a fifth to a quarter of the requested cycles (77–83 Hz of 100 Hz).

### Notification delivery jitter **[bench]**

The Go client shows ~0.4 ms inter-arrival jitter under cyclic push load at
100 Hz (~0.13 ms at 1 kHz); the official C# client measures ~0.5 µs against
the same server. Cause: Go runtime wake-from-idle latency (netpoll →
scheduler), confirmed not reducible by decoupling delivery, pooled buffers,
GC tuning, or thread pinning.

### Write + push-wait against the official server **[bench]**

The write-then-wait-for-push benchmark flow hangs against the official C#
server from both clients (killed after minutes; the one run that finished
recorded corrupted negative latencies). The same flow completes in seconds
against the Go server.

## 6. Symbols

### Index group map (ADSIGRP_SYM* family) **[live]**

| Group | Value | Purpose |
|---|---|---|
| SymTab | 0xF000 | symbol table access |
| SymName | 0xF001 | name |
| SymVal | 0xF002 | value |
| SymHandleByName | 0xF003 | resolve name → handle |
| SymValueByName | 0xF004 | value by name |
| SymValueByHandle | 0xF005 | value by handle (also the notification target) |
| SymReleaseHandle | 0xF006 | release a symbol handle |
| SymInfoByName | 0xF007 | symbol info by name |
| SymVersion | 0xF008 | symbol version (watch target) |
| SymInfoByNameEx | 0xF009 | extended info by name |
| SymDownload | 0xF00A | download a table (Go convention — see below) |
| SymUpload | 0xF00B | upload the table |
| SymUploadInfo | 0xF00C | upload info |
| SymDownload2 | 0xF00D | download v2 |
| SymDtUpload | 0xF00E | data type upload (see below) |
| SymUploadInfo2 | 0xF00F | upload info v3 (see below) |
| SymNote | 0xF010 | symbol note |

### Symbol entry record (upload/download)

A symbol table entry (the `ADSIGRP_SYM_UPLOAD` record, mirrored by the Go
download convention) is a fixed 30-byte header followed by NUL-terminated
name, type and comment strings:

```
uint32 entryLength;    // total length of the complete entry
uint32 indexGroup;
uint32 indexOffset;
uint32 size;           // in bytes (0 = bit)
uint32 dataType;       // AdsDataTypeId
uint32 flags;          // ADSSYMBOLFLAG_*
uint16 nameLength;     // excluding the NUL terminator
uint16 typeLength;     // excluding the NUL terminator
uint16 commentLength;  // excluding the NUL terminator
```

Flags include `Persistent`, `BitValue`, `ReferenceTo`, `TypeGUID`,
`TcComIfacePtr`, `ReadOnly`.

### Upload info v3 record (0xF00F) **[live]**

The version-3 `ADSIGRP_SYM_UPLOADINFO2` record is 64 bytes:

```
uint32 symbolCount;
uint32 symbolsBlockSize;      // bytes of the 0xF00B blob
uint32 dataTypeCount;
uint32 dataTypesBlockSize;    // bytes of the 0xF00E blob
uint32 maxDynamicSymbolCount; // 0: no dynamic symbols
uint32 usedDynamicSymbolCount;
uint32 invalidDynamicSymbolCount;
uint32 encodingCodePage;      // 0: the names are UTF-8
uint32 flags;                 // Is64BitPlatform=1, IncludesBaseTypes=2,
                              // Utf8EncodedStringData=4
uint32 reserved[7];
```

Official clients detect the record version from the response length (8 = v1
over 0xF00C, 24 = v2, 64 = v3) and fall back to 0xF00C on
`DeviceServiceNotSupported`/`DeviceSymbolNotFound`.

### Data type upload (0xF00E) **[live]**

The data type stream is a sequence of self-delimiting entries — each carries
its total length in the first `uint32`, followed by a 42-byte header
(version, hash values, size, offset, base type id, flags, string lengths,
array dimension and sub-item count), the NUL-terminated name/type/comment
strings, the array dimensions, the sub items (struct members, recursive
entries) and the optional sections the flags gate (type GUID, copy mask,
enum values, extended flags; the remaining official sections are consumed
but not modeled). A malformed entry is skipped on its declared length, the
way the official reader resyncs.

A block too large for one read is walked chunk by chunk: the read offset
`0x80000000 | entryCount` resumes after that many entries, so an entry split
across reads is re-read whole from its start.

The client's `UploadDataTypes` parses the stream into type records; the
loader-style accessors `Symbols()`/`DataTypes()` serve the cached lists
after an upload (the symbol-loader pattern). Typed marshalling from the type
descriptions is not built yet — values still come back as raw bytes.

### Official by-name convenience flow

The official client's by-name operations (`CreateVariableHandle` → read →
`DeleteVariableHandle`) create and release a symbol handle **per call** —
three wire round trips. The Go client caches name → handle resolution, so a
repeated by-name read costs one round trip.

### Symbol download is a Go convention **[live]**

`ADSIGRP_SYM_DOWNLOAD` fills a table from records in the upload format
mirrored back. The official stack exposes **no download API** — the flow
migrates tables between Go servers, not with TwinCAT tooling. Data *type*
definitions travel over the official `ADSIGRP_SYM_DT_UPLOAD` (0xF00E) — see
above — but neither stack marshals typed values from them yet.

### RPC invocation **[live]**

PLC methods are addressed by the access path `<symbolPath>#<methodName>`
with a Read/Write command on the method's value handle (the official
`AdsClient.InvokeRpcMethod` flow, `TcRpcEnable`). Properties follow the
official `__get` / `__set` convention (case-insensitive prefix stripped). The
parameter layout is application-defined until a type system lands.

### Sum commands (batch read/write) **[live]**

The official stack bundles many memory accesses into a single Read/Write
request to the reserved index groups `ADSIGRP_SUMUP_READ` (`0xF080`) or
`ADSIGRP_SUMUP_WRITE` (`0xF081`): `indexOffset` is the entry count and the
write data the entry header list — 12 bytes per entry,
`[indexGroup u32][indexOffset u32][length i32]` — followed, for writes, by
the concatenated entry data blocks in entry order. An entry with index group
`ADSIGRP_SYM_VALBYHND` (`0xF005`) addresses a symbol by handle; any other
index group addresses raw memory.

A sum read answers with the per-entry result codes (4 bytes each) followed by
every entry's data block — failed entries keep their slot — and a sum write
answers with the result codes only. The response error field stays `NoError`;
per-entry failures travel in the payload. The Go stack implements both groups
server-side and a client batch API with fallback to discrete operations when
the server answers `UnknownAmsCommand` (0x0B), `DeviceServiceNotSupported`
(0x0701) or `DeviceInvalidGroup` (0x0702) — the codes the official client
falls back on. The remaining sum groups (`0xF082`…`0xF086`: read/write
batches, extended reads, notification batches) are answered with
`0x0701`, so official clients fall back to discrete sub-commands.

## 7. Official-stack quirks (verified)

### AdsVersion range **[live]**

`TwinCAT.Ads.AdsVersion` only supports field values **0..255**; the default
`Version{}` (Build = -1) makes `AdsVersionConverter` throw
`ArgumentOutOfRangeException`. A C# `AdsServer` with an unset version
survives but never answers `ReadDeviceInfo` — raw index-group access is
unaffected. The Go interop harness hits this; the Go server answers with an
explicit version.

### ReadDeviceInfo **[live]**

Command 1. The Go server answers with its name and version 1.2.3. Official
servers answer with name + version + service context; the official client's
`AdsVersion` parsing constrains what a Go server may report (keep fields
0..255).

### Error 1876 fallback

The official dispatcher returns error code 1876 for unknown commands and as
an internal-error fallback (e.g. a mismatched notification response).

### Handle resurrection

Path-based notification registration retries once after `0x0711`
(DeviceSymbolVersionInvalid): the official client resurrects the variable
handle and re-registers. Relevant for servers whose symbol table changes
underneath live clients.

### Symbol info read-size strategy

The official client reads symbol info with a growing buffer: start with
4 KiB, on `DeviceInvalidSize (0x0705)` grow ×15 and retry, three attempts at
most; official servers reject a zero read length with 0x0705. The Go client
mirrors the strategy.

### Connection-close behaviours

See §1 "Official receive-loop failure modes". Notably: the official stack
prefers closing the connection over resynchronising on framing errors — a
reason Go extensions must stay inside the reserved command space and keep
length fields consistent.

## 8. Security model

### No application-layer authentication

The official C# client/server libraries carry **no authentication of their
own**: the AMS command surface (read/write/notifications/symbols/RPC) is
unauthenticated. Security lives at the transport/route layer — Beckhoff's own
guideline states ADS "was not designed with security in mind" and routes
grant full access to the connected system.

### Secure ADS (official) **[web: Beckhoff TE1000 / Infosys]**

- TLSv1.2 **router-to-router** (not end-to-end), separate TCP port **8016**,
  from TwinCAT 3.1 Build 4024.0. Implemented inside the TwinCAT router —
  applications need no changes; routes are parameterised to use it.
- Three key models: **self-signed certificates** (generated on first start,
  trust via **fingerprint check** of the peer certificate), **pre-shared
  keys** (per route, in `StaticRoutes.xml`, stored unhashed), **customer CA**.
- Route configuration carries a `<Tls>` element; routes also support a
  `Unidirectional` flag (accept requests only).
- Advisory 2017-002: route-creation credentials were encrypted with a fixed,
  extractable key — add routes locally or use Secure ADS.

### Go stack status

Remote connections trust the network by default (dial + assume NetId);
**fingerprint-pinned TLS** is implemented as a Go↔Go secure link — port
8016, self-signed ECDSA P-256 certificates generated on first start, pin
enforcement with a TrustOnFirstUse store and an optional CA file, mirroring
the official self-signed/CA models. Documented in
[router/README.md](../router/README.md) ("Secure remote connections").

## 9. Go-stack extensions and conventions

Summary of everything in this document that is **not** official protocol:

| Feature | Where | Official behaviour |
|---|---|---|
| Peer-closed note on 0x1004 | `router`, `ams`, `server` | connection closed on unknown flags; Go sends notes to local endpoints only |
| Router hello on 0x1005 | `router`, `ams` | connection closed on unknown flags; official links identify routers by source address, no handshake (Go dials them hello-less, `OfficialPeer`) |
| TLS router-to-router links | `router` | Secure ADS: TLSv1.2 on 8016 with per-route key models; Go mirrors the self-signed fingerprint model (+ TOFU store, CA file), Go↔Go only |
| Route re-dial with backoff + keepalive | `router` | n/a |
| Symbol download (0xF00A) | `server`, `client` | no official download API |
| Name → handle cache | `client` | official client re-resolves per call |
| Dynamic port range 32768–65534 | `router` | same convention, range is this stack's choice |
| On-change warn logging | `server` | n/a |
| Trans modes 1/2 rejected | `server` | client-driven modes unsupported |

Everything else in this document describes official protocol behaviour,
verified as marked.