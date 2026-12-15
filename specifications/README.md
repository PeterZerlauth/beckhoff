# AMS/ADS Protocol Notes

Undocumented and de facto details of the Beckhoff AMS/ADS protocol, collected while implementing this Go stack and comparing it with Beckhoff's official software.

This document separates **published protocol information** from **cross-stack observations** and **benchmark results**. It is an implementation notebook, not a replacement for Beckhoff's documentation or a claim that every TwinCAT release behaves identically.

## Evidence labels

- **[Beckhoff]** — described in Beckhoff documentation or present in Beckhoff's published ADS headers/API references.
- **[Live]** — reported as verified by this repository's cross-stack or integration tests. These results are version- and test-specific; run the tests again when changing the router or target version.
- **[Observed]** — reverse-engineered or packet-capture behavior. It is not established as a public protocol guarantee.
- **[Bench]** — measured performance or interoperability behavior. Results depend on hardware, operating system, runtime and test setup.

The `[Live]` and `[Bench]` labels below preserve the evidence claims supplied with this document. They have **not** been independently rerun as part of this rewrite because the preview-branch test suite and benchmark environment were not available here. Publicly checkable claims are linked in [References](#references).

## Contents

1. [AMS/TCP framing](#1-amstcp-framing)
2. [Router registration and local identity](#2-router-registration-and-local-identity)
3. [AMS/UDP discovery](#3-amsudp-discovery)
4. [Router notifications and Go router-link extensions](#4-router-notifications-and-go-router-link-extensions)
5. [ADS device notifications](#5-ads-device-notifications)
6. [Symbols and data types](#6-symbols-and-data-types)
7. [Additional official-stack observations](#7-additional-official-stack-observations)
8. [Security model](#8-security-model)
9. [Go-stack extensions and conventions](#9-go-stack-extensions-and-conventions)
10. [References](#10-references)

## 1. AMS/TCP framing

### 1.1 AMS/TCP header — 6 bytes

A normal AMS/TCP data frame starts with a six-byte header, followed by a 32-byte AMS header and the ADS payload. [Beckhoff]

| Offset | Size | Field | Description |
|---:|---:|---|---|
| 0 | 2 | Reserved / router command word | `0x0000` for ordinary AMS data frames. Router-control frames use values such as `0x0001` and `0x1000`–`0x1005`; see §2 and §4. |
| 2 | 4 | `cbSize` | Number of bytes after the six-byte header, little-endian. For an ordinary AMS data frame this is `32 + cbData`. |

**Terminology matters:** Beckhoff's public AMS/TCP description calls the first two bytes *reserved* and says they must be zero for the documented AMS/TCP data frame. Router-control messages reuse this position as a command/flag word. The control-message behavior below is therefore documented as observed behavior, not as a complete published router protocol. [Beckhoff] [Observed]

### 1.2 AMS header — 32 bytes

| Offset | Size | Go field | Beckhoff field | Size |
|---:|---:|---|---|---:|
| 0 | 6 | `TargetNetID` | Target AMS NetId | 6 |
| 6 | 2 | `TargetPort` | Target AMS port | 2 |
| 8 | 6 | `SourceNetID` | Source AMS NetId | 6 |
| 14 | 2 | `SourcePort` | Source AMS port | 2 |
| 16 | 2 | `CommandID` | Command ID | 2 |
| 18 | 2 | `StateFlags` | State flags | 2 |
| 20 | 4 | `DataLength` | `cbData` | 4 |
| 24 | 4 | `ErrorCode` | AMS error code | 4 |
| 28 | 4 | `InvokeID` | Invoke ID / `hUser` | 4 |

The fields are little-endian where they are multi-byte integers. The AMS NetId is six bytes and the AMS port is two bytes. [Beckhoff]

For an ordinary AMS/TCP frame, the length fields must agree:

```text
TcpHeader.cbSize = 32 + AMSHeader.cbData
```

A mismatch is treated as malformed framing by the implementations tested in this project. [Live]

### 1.3 ADS command IDs

These are the standard ADS command IDs documented by Beckhoff. [Beckhoff]

| Value | Command |
|---:|---|
| `0x0001` | Read Device Info |
| `0x0002` | Read |
| `0x0003` | Write |
| `0x0004` | Read State |
| `0x0005` | Write Control |
| `0x0006` | Add Device Notification |
| `0x0007` | Delete Device Notification |
| `0x0008` | Device Notification (server push) |
| `0x0009` | Read Write |

`0x0000` is not an ADS command ID; it is the ordinary AMS/TCP data-frame value in the outer six-byte header. Do not confuse the outer AMS/TCP field with the ADS `CommandID` inside the AMS header.

### 1.4 AMS state flags

The state-flags field is a 16-bit bit field. Beckhoff's public AMS header page explicitly documents:

| Bit | Meaning |
|---:|---|
| `0x0001` | Response (`0` means request, `1` means response) |
| `0x0004` | ADS command |

The same public page says the other bits are undefined or used internally and should be zero. Other names and values are present in protocol dissectors and third-party implementations, but they should be treated as internal/de facto flags rather than as universally supported public flags. [Beckhoff] [Observed]

| Bit | Commonly observed name | Qualification |
|---:|---|---|
| `0x0002` | `NoReturn` | Internal/de facto flag. |
| `0x0008` | `SysCommand` | Internal/de facto flag. |
| `0x0010` | `HighPriority` | Internal/de facto flag. |
| `0x0020` | `TimeStampAdded` | Internal/de facto flag. |
| `0x0040` | `Udp` | Internal/de facto flag; relates to UDP transport. |
| `0x0080` | `InitCmd` | Internal/de facto flag. |
| `0x8000` | `Broadcast` | Internal/de facto flag. |

For ordinary ADS traffic, the commonly used patterns are:

- **Request:** `AdsCommand` is set and `Response` is clear (`0x0004` in the simple case).
- **Response:** both `AdsCommand` and `Response` are set (`0x0005` in the simple case).
- **Notification push:** command `0x0008` is sent by the server as an ADS request, not as a response. [Live]

Do not assume the internal bits are accepted by every router/runtime. Use only the flags required by the target implementation and the specific message type.

### 1.5 Router-control command values

The following values are used by the router-control protocol observed by this project. They are **not ADS command IDs**.

| Outer value | Meaning | Status |
|---:|---|---|
| `0x0000` | Ordinary AMS data frame | [Beckhoff] |
| `0x0001` | Port close / deregistration | [Live] |
| `0x1000` | Port connect / registration | [Live] |
| `0x1001` | Router notification | [Observed] |
| `0x1002` | Get local NetId | [Live] |
| `0x1003` | Get runtime type | Recognized value; not implemented by this Go router. [Observed] |
| `0x1004` | Go extension: peer-closed note | [Live] |
| `0x1005` | Go extension: router hello | [Live] |

The public Beckhoff material reviewed here documents the six-byte AMS/TCP frame but does not publish a complete command table or parser contract for these router-control values.

### 1.6 Framing and unknown-command behavior

The official managed router behavior in this area is implementation-specific. The supplied interop notes report that the tested `TwinCAT.Ads.TcpRouter` build **7.0.453** closes a connection when it receives unsupported router-control commands, including the Go extensions `0x1004` and `0x1005`. [Live]

Do not generalize this into a rule that every value in `0x1000`–`0x100F` is ignored, or that every unassigned value is safe. The original notes contained both claims, and they conflict. The safe rule for this project is:

- Send only router-control messages known to be accepted by the peer.
- Do not send Go-specific control messages to an official router unless a dedicated interoperability test proves that exact message is tolerated.
- Keep `cbSize` and `cbData` consistent for ordinary AMS frames.
- Treat malformed lengths and unsupported commands as connection-fatal unless the target implementation is known to do otherwise.

The test result is tied to the named managed-router version; it is not a statement about every native TwinCAT router or future release.

## 2. Router registration and local identity

### 2.1 PortConnect and PortClose

The Go stack uses the following router-control messages. [Live]

```text
PortConnect request:
    [command 0x1000][body length 8][NetId: 6 bytes][port: LE16]

PortConnect response:
    [command 0x1000][body length 8][assigned NetId: 6 bytes][assigned port: LE16]

PortClose:
    [command 0x0001][body length 8][NetId: 6 bytes][port: LE16]
```

These layouts are documented here as cross-stack observations. They are not part of the publicly documented ADS command table.

### 2.2 UNFIXEDPORT and dynamic AMS ports

Clients register with `UNFIXEDPORT` (`0`). The router assigns a dynamic AMS port. Beckhoff documents the dynamic client-port range as approximately `32768` through the upper end of the 16-bit port space; current Beckhoff API references expose a last dynamic port of `65534`, while some overview documentation prints `65535`. [Beckhoff]

The Go router allocator described by this project uses **32768–65534**. Treat this as the allocator's range, not as a protocol invariant that every router must implement identically. [Live]

A local AMS router's NetId identifies the machine/router. Local ADS endpoints on that router are distinguished by their AMS port. A NetId is six bytes and is not inherently identical to the host's IP address. [Beckhoff]

### 2.3 GetLocalId (`0x1002`)

Official ADS clients may query the router for its local NetId before registering. The Go router answers `GetLocalId` with a six-byte NetId body:

```text
[command 0x1002][body length 6][local NetId: 6 bytes]
```

The supplied interoperability notes report that this response is required for the tested official client to discover the NetId used in its subsequent `PortConnect`. [Live]

### 2.4 GetRuntimeType (`0x1003`)

`0x1003` is observed as a router-control value associated with runtime-type discovery. The Go router does not implement it. The payload and behavior are not specified here because the project notes do not provide a verified layout. [Observed]

## 3. AMS/UDP discovery

### 3.1 Ports

Beckhoff documents UDP port **48899** (`0xBF03`) for ADS broadcast discovery. The standard AMS/TCP port is **48898** (`0xBF02`); Secure ADS uses TCP port **8016**. [Beckhoff]

### 3.2 Observed discovery datagram layout

The following layout is implemented by this Go stack's `adsutility` codec and is based on interoperability observations. Beckhoff's public documentation reviewed for this rewrite confirms the discovery port, but does not publish this complete datagram structure as a normative specification. [Live] [Observed]

| Offset | Size | Field |
|---:|---:|---|
| 0 | 4 | Magic cookie (`0x71146603`; the Go codec also accepts `0xDE40F297`) |
| 4 | 4 | Invoke ID, echoed in the response |
| 8 | 4 | Service ID in the low 31 bits; response flag in bit 31 |
| 12 | 8 | AMS address: six-byte NetId followed by a 16-bit port |
| 20 | 4 | Tag count |
| 24 | Variable | TLV tags: `uint16 tagId`, `uint16 length`, followed by payload |

The Go codec treats string tag values as UTF-8 with a trailing NUL byte included in the declared length. That is an implementation observation; code-page and string behavior should be checked against the target runtime. [Live]

### 3.3 Service and tag values observed by the Go codec

| Service ID | Name |
|---:|---|
| `1` | ServerInfo |
| `6` | AddRoute |
| `7` | DeleteRoute |
| `8` | ReadRoutes |

| Tag ID | Name / payload |
|---:|---|
| `1` | Result — 32-bit error code |
| `3` | TcVersion — four bytes: version, revision, build |
| `5` | ComputerName — NUL-terminated string |
| `6` | Description — NUL-terminated string |
| `7` | NetId — six bytes |
| `8` | IPAddress |
| `9` | Temporary |
| `12` | RouteName — NUL-terminated string |
| `18` | Fingerprint |
| `20` | FQDNName — NUL-terminated string |

These service/tag identifiers describe the Go codec's current mapping. They should not be presented as a complete or version-independent official registry without additional vendor documentation.

### 3.4 Go router behavior

When `UdpDiscoveryPort` is configured, the Go router responds to ServerInfo requests with its NetId, host name and description. A value of `0` disables the responder. The codec supports request/response encoding and decoding, both cookie values, broadcast or unicast discovery, timeout-bounded lookup and deduplication by NetId. [Live]

Route management through AddRoute, DeleteRoute and ReadRoutes is not implemented by the Go router. Its remote routes come from router configuration.

### 3.5 Managed-router observation

The supplied interop notes report that `TwinCAT.Ads.TcpRouter` **7.0.453** did not bind a UDP discovery socket and did not answer the tested ServerInfo or route-management requests. The test is described as `interop/route_services_test.go` with the `interop/csharp/RouteDiscoHost` fixture. [Live]

This is a result for the tested managed .NET router package and version. It must not be generalized to the native TwinCAT router or other TwinCAT releases. Beckhoff documents UDP discovery as a TwinCAT feature and documents UDP 48899 for broadcast search. [Beckhoff]

## 4. Router notifications and Go router-link extensions

### 4.1 Router Notification (`0x1001`)

The supplied reverse-engineering notes report that the tested official managed router interprets a `0x1001` notification body as a fixed four-byte state value. Sending a longer body may leave the peer's frame stream out of alignment and result in connection closure. [Live] [Observed]

This format is not publicly specified in the Beckhoff material reviewed here. Do not use `0x1001` for application-defined payloads.

### 4.2 Peer-closed note (`0x1004`, Go extension)

When a registered client disconnects, the Go router can notify local endpoints to which that client had forwarded traffic. The frame used by this Go stack is:

```text
[command 0x1004][body length 10]
[note type: LE16 = 1][NetId: 6 bytes][AMS port: LE16]
```

The Go server uses this note to clean up notifications owned by the disconnected client and invoke `Server.OnClientDisconnect`. The note is best-effort; an endpoint that is already gone is skipped. Only registered clients generate the note. [Live]

This is a Go-stack extension, not a documented Beckhoff notification. The supplied interop results report that the tested official managed router closes a connection when it receives `0x1004`; therefore the Go router sends it only to local Go endpoints, never across a remote-router link. [Live]

### 4.3 Router hello (`0x1005`, Go extension)

For Go-to-Go router links, the dialing router sends a hello immediately after connecting:

```text
[command 0x1005][body length 6][announcing NetId: 6 bytes]
```

The receiving Go router adopts the connection only when the announced NetId matches a configured `RemoteConnection` and no route for that NetId already exists. The first connection wins; if both routers dial each other, one link remains and the duplicate is closed. [Live]

The supplied interop notes report that the tested official managed router does not understand `0x1005` and closes the connection. For a Go-to-official link, configure `OfficialPeer: true` so the Go router dials without the hello. The official managed router identifies the inbound remote link by the configured peer source IP; this is an observed behavior of the tested implementation, not a general guarantee for all TwinCAT routers. [Live]

A dropped Go remote route is re-dialed with exponential backoff, capped at 30 seconds. TCP keepalive is used to detect some half-open connections. [Live]

## 5. ADS device notifications

### 5.1 AddDeviceNotification request (`0x0006`)

The documented request body is 40 bytes. [Beckhoff]

| Offset | Size | Field | Meaning |
|---:|---:|---|---|
| 0 | 4 | Index Group | Address space or special index group |
| 4 | 4 | Index Offset | Offset within the group; for `0xF005`, this is a symbol handle |
| 8 | 4 | Length | Sample size in bytes |
| 12 | 4 | Transmission Mode | Notification mode |
| 16 | 4 | Max Delay | Maximum notification buffering delay |
| 20 | 4 | Cycle Time | Sampling interval for server-cycle modes |
| 24 | 16 | Reserved | Must be zero according to Beckhoff documentation |

The response contains a four-byte result code followed by a four-byte notification handle.

**Time-unit caution:** Beckhoff's public Add Device Notification page describes Max Delay and Cycle Time in milliseconds. Lower-level ADS SDK declarations also expose 100-nanosecond timing conventions. The unit seen by an application can depend on the API layer and conversion performed by the client/server. Do not label these values as raw 100-nanosecond ticks without checking the specific Go API and wire encoder. [Beckhoff] [Observed]

Beckhoff recommends avoiding very large numbers of individual subscriptions (the public documentation mentions a recommendation of no more than 550 per device); grouping values into structures or using sum commands can reduce notification overhead. [Beckhoff]

### 5.2 Transmission modes

The commonly used modes are:

| Value | Name | Meaning |
|---:|---|---|
| `0` | `NoTrans` | No notification transmission |
| `1` | `ClientCycle` | Client-driven cyclic mode |
| `2` | `ClientOnChange` | Client-driven change mode |
| `3` | `ServerCycle` | Server-driven cyclic mode |
| `4` | `ServerOnChange` | Server-driven on-change mode |

Beckhoff headers also define additional modes, including `ServerCycle2`, `ServerOnChange2` and `Client1Req`. The Go server described by this project supports modes `0`, `3` and `4`; it rejects modes `1` and `2` with `DeviceTransModeNotSupported`. Do not interpret the subset implemented by this Go server as the complete ADS transmission-mode enumeration. [Beckhoff] [Live]

### 5.3 Notification targets

The following targets are relevant to this stack:

- **Raw address:** an index group and offset. The Go server matches writes against the registered address. [Live]
- **Symbol handle:** `ADSIGRP_SYM_VALBYHND` (`0xF005`) with the variable handle in `IndexOffset`. This is the path used by official clients for name-based notifications after resolving a symbol handle. [Beckhoff] [Live]
- **Device state:** `ADSIGRP_DEVICE_DATA` (`0xF100`), offset `0`, length `4`. The four-byte value is `[AdsState: LE16][DeviceState: LE16]`. [Beckhoff] [Live]

For official servers, prefer registering against the symbol handle (`0xF005`) rather than assuming that a raw symbol-memory address is a valid notification target. The supplied tests report that official servers reject some raw-address registrations with `0x0701` (`DeviceServiceNotSupported`). [Live]

### 5.4 Device state-change notifications

The official state-change flow uses an on-change device notification on `ADSIGRP_DEVICE_DATA` (`0xF100`), offset `0`, length `4`. The sample is the two 16-bit fields `AdsState` and `DeviceState`. [Beckhoff]

The Go stack implements both sides: `Server.SetState`, `Server.SetDeviceState` and `WriteControl` trigger the notification; the Go client's `RegisterStateNotification` subscribes and collapses duplicate states. [Live]

### 5.5 Device Notification push (`0x0008`)

The notification payload is a nested stream of stamps and samples. Beckhoff documents the following layout. [Beckhoff]

```text
Notification stream:
    Length       uint32   number of bytes following this field
    StampCount   uint32   number of stamps
    Stamps       []Stamp

Stamp:
    TimeStamp    uint64   Windows FILETIME (100 ns ticks since 1601-01-01 UTC)
    SampleCount  uint32   number of samples in this stamp
    Samples      []Sample

Sample:
    Handle       uint32   notification handle
    SampleSize   uint32   number of data bytes
    Data         []byte   sample data
```

The Go encoder/decoder uses this format through `ads.BuildNotificationStream` and `ads.ParseNotificationStream`. The client also accepts a classic single-sample layout for compatibility. The client converts FILETIME to `time.Time` and gives the callback a copy of the sample bytes. [Live]

If a notification handle becomes invalid, Beckhoff documents a notification without data as an indication. The Go implementation should treat a zero-size sample as invalidation rather than as an ordinary application value. [Beckhoff] [Live]

### 5.6 On-change baseline and handle lifecycle

The Go server snapshots the current value when a notification is registered and uses it as the comparison baseline. It pushes only when the value changes. If a sample read fails at push time, the server logs a warning and skips that sample. [Live]

Releasing a symbol handle with `ADSIGRP_SYM_RELEASEHND` (`0xF006`) also tears down notifications registered against that handle in the Go `SymbolicServer`. The supplied interop notes report the same lifecycle behavior from official servers. [Live]

### 5.7 Notification ordering and bulk subscriptions

Do not correlate notifications with writes by arrival order. Pair them using the notification handle and sample value. The supplied tests observed that official servers can emit extra or out-of-band samples around registration/change detection, and a push can arrive before the response to the write that caused it. The Go server's behavior is reported as one push per actual change. [Live]

The Go client provides `SubscribeAll(mode, maxDelay, cycleTime, handler)` and `UnsubscribeAll(handles)`. `SubscribeAll` enumerates the server's symbol table and registers one notification per eligible symbol; RPC method entries are skipped. If a registration fails partway through, the client rolls back the registrations it already made. Raw-address registration is intended for Go servers; use name-based registration for official servers when raw-address registration is rejected. [Live]

### 5.8 Sum notification commands

The ADS index-group constants include:

- `ADSIGRP_SUMUP_ADDDEVNOTE` (`0xF085`)
- `ADSIGRP_SUMUP_DELDEVNOTE` (`0xF086`)

The Go stack does not implement batched notification registration/de-registration and responds with `DeviceServiceNotSupported` for these groups. The supplied tests report that official clients then fall back to individual notification operations. [Beckhoff] [Live]

### 5.9 Typed notifications and timing observations

The Go stack sends raw sample bytes. It does not implement the typed `AdsNotificationEx`/`AnyType` delivery abstraction described by the official client APIs. [Live]

Reported benchmark observations:

- Go client inter-arrival jitter: approximately `0.4 ms` at 100 Hz and `0.13 ms` at 1 kHz.
- Official C# client measurement against the same Go server: approximately `0.5 µs`.
- The project attributes the difference to Go runtime netpoll/scheduler wake-up latency. Attempts involving decoupled delivery, pooled buffers, GC tuning and thread pinning reportedly did not remove it. [Bench]

These are measurements, not protocol limits. Add the CPU, operating system, Go version, test duration and benchmark method before using the figures as a general performance comparison.

The supplied notes also report that a write-then-wait-for-push benchmark hangs against the official C# server, from both clients, while the equivalent flow completes against the Go server. Treat this as an unresolved interoperability/test issue, not as a defined ADS behavior. [Bench]

## 6. Symbols and data types

### 6.1 Symbol index groups

The following symbol-related index groups are defined in Beckhoff headers and/or API references. The table lists the groups relevant to this Go stack; it is not a complete list of all symbol-related groups in newer ADS versions. [Beckhoff]

| Index group | Value | Purpose |
|---|---:|---|
| `ADSIGRP_SYMTAB` | `0xF000` | Symbol table access |
| `ADSIGRP_SYMNAME` | `0xF001` | Symbol name |
| `ADSIGRP_SYMVAL` | `0xF002` | Symbol value |
| `ADSIGRP_SYM_HNDBYNAME` | `0xF003` | Resolve name to handle |
| `ADSIGRP_SYM_VALBYNAME` | `0xF004` | Value by name |
| `ADSIGRP_SYM_VALBYHND` | `0xF005` | Value by handle; also used as a notification target |
| `ADSIGRP_SYM_RELEASEHND` | `0xF006` | Release handle |
| `ADSIGRP_SYM_INFOBYNAME` | `0xF007` | Symbol information by name |
| `ADSIGRP_SYM_VERSION` | `0xF008` | Symbol-table version |
| `ADSIGRP_SYM_INFOBYNAMEEX` | `0xF009` | Extended symbol information by name |
| `ADSIGRP_SYM_DOWNLOAD` | `0xF00A` | Symbol download group |
| `ADSIGRP_SYM_UPLOAD` | `0xF00B` | Upload symbol table |
| `ADSIGRP_SYM_UPLOADINFO` | `0xF00C` | Legacy symbol-upload information |
| `ADSIGRP_SYM_DOWNLOAD2` | `0xF00D` | Second symbol-download group |
| `ADSIGRP_SYM_DT_UPLOAD` | `0xF00E` | Upload data-type descriptions |
| `ADSIGRP_SYM_UPLOADINFO2` | `0xF00F` | Extended symbol-upload information |
| `ADSIGRP_SYMNOTE` | `0xF010` | Notification of named handle |

Newer Beckhoff API references define additional groups beyond `0xF010` (for example data-type-by-name and pointer/reference access groups). The fact that an index-group constant is defined does not mean this Go stack implements it, or that every target runtime supports it.

### 6.2 Symbol entry record

The `ADSIGRP_SYM_UPLOAD` record uses a 30-byte fixed header followed by NUL-terminated strings. [Beckhoff]

```c
uint32 entryLength;      // total size of this entry
uint32 indexGroup;
uint32 indexOffset;
uint32 size;              // bytes; zero can represent a bit
uint32 dataType;          // AdsDataTypeId
uint32 flags;             // ADSSYMBOLFLAG_*
uint16 nameLength;        // excludes terminating NUL
uint16 typeLength;        // excludes terminating NUL
uint16 commentLength;     // excludes terminating NUL
// name, type and comment strings follow, each NUL-terminated
```

Common symbol flags include `Persistent`, `BitValue`, `ReferenceTo`, `TypeGUID`, `TcComIfacePtr` and `ReadOnly`. Their exact meaning should be taken from the Beckhoff header/API version used by the target.

### 6.3 Symbol upload information versions

Beckhoff symbol-upload information has evolved. The commonly encountered record sizes are:

| Version | Size | Group | Main contents |
|---|---:|---|---|
| v1 | 8 bytes | `0xF00C` | Symbol count and symbol-blob size |
| v2 | 24 bytes | `0xF00F` | v1 fields plus data-type and dynamic-symbol counts/sizes |
| v3 | 64 bytes | `0xF00F` | v2 information plus encoding, flags and reserved fields |

The 8-byte and 24-byte structures are documented in Beckhoff examples/headers. The 64-byte v3 layout is described by current third-party ADS client implementations and is retained here as a versioned implementation format; it is not fully laid out in the Beckhoff public reference pages linked below. [Beckhoff] [Observed]

The v3 layout used by this project is:

```c
uint32 symbolCount;
uint32 symbolsBlockSize;
uint32 dataTypeCount;
uint32 dataTypesBlockSize;
uint32 maxDynamicSymbolCount;
uint32 usedDynamicSymbolCount;
uint32 invalidDynamicSymbolCount;
uint32 encodingCodePage;  // 0 is treated as UTF-8 by this implementation
uint32 flags;              // includes platform/base-type/string-encoding flags
uint32 reserved[7];
```

Some clients choose the information version from the response length and may fall back to the legacy group if the extended group is unsupported. The exact fallback error codes are client implementation behavior, not a guarantee that every server follows the same sequence. [Observed]

### 6.4 Data-type upload (`0xF00E`)

`ADSIGRP_SYM_DT_UPLOAD` (`0xF00E`) returns data-type descriptions. Beckhoff's dynamic symbol-upload example reads this group using the data-type byte length returned by the upload-info record. [Beckhoff]

The Go parser handles a stream of self-delimiting entries. The fixed header used by the implementation is 42 bytes:

- Eight 32-bit fields: entry length, version, hash value, base-type hash, size, offset, data type and flags.
- Five 16-bit fields: name length, type length, comment length, array-dimension count and sub-item count.
- Followed by strings, array dimensions, nested sub-items and optional sections controlled by flags.

The exact optional sections vary with the type-description version and flags. Treat unmodeled sections as wire data; do not assume the Go type model covers every TwinCAT data-type feature. [Observed]

For large data-type blocks, the Go client reads chunks using the implementation's resume offset convention (`0x80000000 | entryCount`). A split entry is re-read from its beginning. This behavior should remain covered by tests against the target runtime; it is not described in the linked public Beckhoff overview. [Live]

The Go client parses the data-type stream into records and caches `Symbols()` / `DataTypes()` after upload. Full typed marshalling from uploaded type descriptions is not implemented; unsupported values remain raw byte slices. [Live]

### 6.5 Symbol handles and by-name operations

Beckhoff recommends using symbol handles instead of relying directly on a symbol's raw index-group/index-offset address for normal ADS access. The symbol-upload information provides names, types, lengths and addresses; a client can then resolve a handle and access the value through `ADSIGRP_SYM_VALBYHND`. [Beckhoff]

The supplied comparison notes report that the official C# client's common by-name flow resolves and releases a handle per operation, while this Go client caches `name → handle` per client. A repeated Go by-name operation can therefore use the cached handle and avoid another name-resolution round trip. [Live] [Bench]

The Go cache drops/reacquires a handle and retries once when the server reports stale-handle/symbol-version errors, including `0x0703`, `0x0710` or `0x0711` where applicable. `SymbolHandleByName` / `ReleaseSymbolHandle` provide explicit lifecycle control; name-based notification registration retains its own handle until the notification is deleted. [Live]

Symbol names are matched case-sensitively by the Go implementation. [Live]

### 6.6 Symbol download

Beckhoff headers and API references define symbol-download index groups (`0xF00A` and `0xF00D`). However, the Go stack's specific convention—accepting a symbol table in the upload-record format and replacing same-name entries—is an implementation behavior. Do not assume that a TwinCAT runtime accepts this payload or exposes the same replacement semantics. [Beckhoff] [Live]

The Go client/server use a shared `symbol` package for symbol records, upload-entry encoding/decoding, symbol-name wire encoding and string/value helpers. That keeps the Go client and server representations consistent. [Live]

### 6.7 RPC method invocation and properties

The Go client's `InvokeRpcMethod` follows the ADS RPC access-path convention:

```text
<symbolPath>#<methodName>
```

The path is resolved to a symbol handle and invoked through a Read/Write request against the method's value handle. The server-side Go counterpart registers the method through `SymbolicServer.AddRpcMethod`. [Live]

Parameter layout and marshaling are application-defined by the PLC method signature; this protocol path does not provide the Go stack with a complete cross-language type system. The caller must size and encode input/output buffers correctly.

Property access follows the observed `__get` / `__set` naming convention. The prefix is removed from the property path, and the operation is distinguished by the write data. [Live]

### 6.8 Sum commands: batched reads and writes

Beckhoff defines the following sum index groups. [Beckhoff]

| Index group | Value | Operation |
|---|---:|---|
| `ADSIGRP_SUMUP_READ` | `0xF080` | Batch read |
| `ADSIGRP_SUMUP_WRITE` | `0xF081` | Batch write |
| `ADSIGRP_SUMUP_READWRITE` | `0xF082` | Batch read/write |
| `ADSIGRP_SUMUP_READEX` | `0xF083` | Extended batch read |
| `ADSIGRP_SUMUP_READEX2` | `0xF084` | Extended batch read, version 2 |
| `ADSIGRP_SUMUP_ADDDEVNOTE` | `0xF085` | Batch add notifications |
| `ADSIGRP_SUMUP_DELDEVNOTE` | `0xF086` | Batch delete notifications |

For `SUMUP_READ`, the write-data entry header is 12 bytes per item:

```text
[indexGroup: uint32][indexOffset: uint32][length: uint32]
```

The data for each read item follows the headers only for write-style operations; for a read request the header list describes the requested reads. `IndexOffset` in the outer ADS ReadWrite request is the number of entries. Beckhoff's published header also allows zero to mean that the entry count is inferred from the write-data length (`writeLength / 12`). [Beckhoff]

For `SUMUP_WRITE`, the request contains the 12-byte-per-entry header list followed by the concatenated data blocks in entry order. The response contains one result code per entry. The sum-read response contains per-entry result codes and data when the explicit count form is used; the Beckhoff header documents a compact data-only response form when the outer entry-count field is zero. [Beckhoff]

An item whose index group is `ADSIGRP_SYM_VALBYHND` (`0xF005`) addresses a symbol by handle. Other index groups address their corresponding raw or special index-group address spaces.

The Go stack implements `SUMUP_READ` and `SUMUP_WRITE` on the server and exposes `SumRead`, `SumWrite`, `SumReadMap` and `SumWriteMap` in the client. It can split batches that exceed one ADS packet. [Live]

If the target rejects a sum command with one of the errors handled by the Go client, the client falls back to individual operations. Per-entry failures are returned in the result object rather than being promoted to a single batch-level error. Verify the fallback codes against the client version in use; servers and clients may differ. [Live]

The Go stack does not implement `0xF082`–`0xF086` as batch operations. Unsupported groups return `DeviceServiceNotSupported` where that is the implemented response. [Live]

## 7. Additional official-stack observations

This section contains test observations and corrections to common assumptions. It is not a list of protocol guarantees.

### 7.1 ADS version fields and Read Device Info

The ADS device version consists of a one-byte version, a one-byte revision and a 16-bit build number in the wire structure. The version and revision fields therefore have the range `0..255`; the build field is not restricted to that range. [Beckhoff]

Do not conflate the ADS wire structure with .NET's `System.Version` representation, where a missing build component can be represented by `-1`. That sentinel is not a valid unsigned 16-bit build value on the wire.

`ReadDeviceInfo` (ADS command `0x0001`) returns a device name and version information. The Go server's test fixture reportedly answers with version `1.2.3`. [Beckhoff] [Live]

### 7.2 Error code 1876 (`0x754`)

`1876` / `0x0754` is **`ADSERR_CLIENT_SYNCRESINVALID`**: the client received an invalid response. It is a client-side error, not a general server response for an unknown ADS command. [Beckhoff]

Unknown-command behavior must be documented using the actual ADS/AMS error returned by the particular target implementation. Do not use `1876` as a generic server-side unknown-command code.

### 7.3 Stale symbol handles

Beckhoff defines `0x0711` as `DeviceSymbolVersionInvalid`; the Beckhoff ADS header describes the condition as a possible symbol-version change and advises obtaining a new handle. The Go client retries once after reacquiring a stale handle in the relevant by-name paths. [Beckhoff] [Live]

### 7.4 Symbol-info read sizing

The supplied interop notes report that the Go client uses a growing read buffer for symbol information: begin at 4 KiB, grow by a factor of 15 after `DeviceInvalidSize` (`0x0705`), and stop after three attempts. The same notes report that the tested official server rejects a zero-length read with `0x0705`. [Live]

This is a client strategy observed in the tested versions, not a fixed ADS protocol requirement.

## 8. Security model

### 8.1 Plain ADS

Beckhoff states that ADS was designed for protected environments and does not provide cryptographic protection of its own. Plain ADS traffic can be observed, manipulated or forged by an attacker with suitable network access. Beckhoff recommends restricting ADS to protected networks or using an appropriately secured transport. [Beckhoff]

An ADS route should be treated as granting broad access to the connected TwinCAT system, not as a narrowly scoped read-only permission. Network segmentation and firewall rules are part of the security boundary.

### 8.2 Official Secure ADS

Secure ADS is an additional **router-to-router transport channel**. The TwinCAT routers establish a TLS 1.2 connection, and existing ADS applications continue to use the same ADS commands. It is transport encryption, not end-to-end encryption between the client and server applications. [Beckhoff]

| Property | Official Secure ADS |
|---|---|
| Available from | TwinCAT 3.1 Build 4024.0 |
| TCP port | `8016` |
| Transport | TLS 1.2 between AMS routers |
| Scope | Router-to-router, not application-to-application end-to-end |
| Key/trust models | Self-signed certificates with fingerprint verification; pre-shared keys; customer-managed CA certificates |

Beckhoff documents three key models:

- **Self-signed certificate:** TwinCAT creates a local certificate; the remote system's fingerprint must be checked when establishing trust.
- **Pre-shared key (PSK):** a configured per-route secret authorizes incoming routes.
- **Customer CA:** devices that trust a common CA can establish secure routes without manually configuring every peer pair.

Secure ADS protects the transport channel. It does not turn an ADS route into a fine-grained application authorization system. [Beckhoff]

### 8.3 Route-creation credential advisory

Beckhoff Advisory 2017-002 documents a historical issue in which credentials used by remote ADS route creation were encrypted with a fixed key. An attacker with network access during route creation could potentially recover those credentials. Beckhoff's guidance is to create static routes locally, or use Secure ADS where appropriate. This advisory concerns the route-creation credential exchange; it should not be confused with the separate lack of cryptographic protection for ordinary plain ADS traffic. [Beckhoff]

### 8.4 Go implementation status

The Go router implementation described by this project supports fingerprint-pinned TLS for Go-to-Go remote links, using self-signed ECDSA P-256 certificates, a Trust On First Use (TOFU) store and an optional CA file. The supplied notes do not establish interoperability between this Go TLS link and the official Secure ADS router. Treat the implementation as Go-to-Go until a specific official-router interop test proves otherwise. [Live]

TOFU has an important limitation: the first connection is not authenticated by a previously trusted fingerprint. Verify the fingerprint through a trusted out-of-band channel before accepting it. A mismatched pin must fail closed; it must not silently downgrade to plaintext.

The Go implementation does not support the official PSK model. The notes attribute this to the absence of public TLS-PSK configuration in Go's standard `crypto/tls` API. `OfficialPeer` and the Go TLS mode should be treated as mutually exclusive unless an interoperability test proves a supported combination. [Live]

## 9. Go-stack extensions and conventions

The following behaviors are Go-stack-specific or are not part of the public ADS command definitions.

| Feature | Go component | Status / interoperability note |
|---|---|---|
| Peer-closed note (`0x1004`) | `ams`, `router`, `server` | Go extension; sent only to local Go endpoints. |
| Router hello (`0x1005`) | `ams`, `router` | Go extension for Go-to-Go router links. Official peers use a different observed identification path. |
| Router-to-router TLS | `router` | Go-to-Go fingerprint-pinned TLS; official Secure ADS interoperability is not established here. |
| Remote route reconnect/backoff | `router` | Go implementation behavior. |
| Symbol-table download convention | `server`, `client` | Uses the upload-record format; do not assume every TwinCAT server accepts it. |
| Name-to-handle cache | `client` | Go client optimization; handle invalidation/retry is implementation behavior. |
| Dynamic port allocation | `router` | Go allocator uses 32768–65534. |
| Notification on-change baseline | `server` | Go server snapshots the value at registration. |
| Client-driven notification modes | `server` | Modes `1` and `2` are not supported by this Go server. |
| Batch notification registration | `client`, `server` | `0xF085` / `0xF086` not implemented by the Go stack. |

Everything else should be treated according to the evidence labels in this document. A matching numeric constant does not by itself prove matching semantics or interoperability.

## 10. References

### Beckhoff documentation

1. [AMS/TCP Packet](https://infosys.beckhoff.com/content/1033/tcadscommon/12440280843.html) — six-byte AMS/TCP header, 32-byte AMS header and ADS payload.
2. [AMS/TCP Header](https://infosys.beckhoff.com/content/1033/tcadscommon/12440282379.html) — reserved field and length.
3. [AMS Header](https://infosys.beckhoff.com/content/1033/tcadscommon/12440283915.html) — AMS address fields, command IDs and public state-flag description.
4. [ADS Commands](https://infosys.beckhoff.com/content/1033/tcadscommon/12440286859.html) — standard ADS command descriptions.
5. [ADS Device Notification](https://infosys.beckhoff.com/content/1033/tc3_grundlagen/115883019.html) — stamp/sample stream and FILETIME format.
6. [ADS Add Device Notification](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/115880971.html) — registration request fields, reserved bytes and response.
7. [ADS Device Identification](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/116159883.html) — AMS NetIds and dynamic client ports.
8. [AmsPort Enumeration](https://infosys.beckhoff.com/content/1033/tc3_ads.net/9408352011.html) — AMS port assignments and dynamic port constants.
9. [IndexGroupSymbolAccess Enumeration](https://infosys.beckhoff.com/content/1031/tc3_ads.net/12209198859.html) — symbol-access index groups.
10. [Upload PLC-variable declaration (dynamic)](https://infosys.beckhoff.com/content/1033/tcadsdll2/12470801547.html) — symbol upload and data-type upload flow; recommendation to use handles.
11. [Beckhoff ADS source headers](https://github.com/Beckhoff/ADS/blob/master/AdsLib/standalone/AdsDef.h) — command IDs, index groups, ADS version structure, notification attributes and symbol-entry layout.
12. [Secure ADS — General Description](https://infosys.beckhoff.com/content/1033/tc3_grundlagen/6798091787.html) — TLS 1.2 router-to-router transport.
13. [Secure ADS — Requirements](https://infosys.beckhoff.com/content/1033/tc3_grundlagen/6798095243.html) — availability from TwinCAT 3.1 Build 4024.0 and TCP port 8016.
14. [Secure ADS — Key Exchange](https://infosys.beckhoff.com/content/1033/secure_ads/6801109899.html) — self-signed certificates, PSKs and customer CA certificates.
15. [Beckhoff Security Advisory 2017-001](https://download.beckhoff.com/download/document/product-security/Advisories/advisory-2017-001.pdf) — ADS is intended for protected environments and does not itself provide cryptographic security.
16. [Beckhoff Security Advisory 2017-002](https://download.beckhoff.com/download/Document/product-security/Advisories/advisory-2017-002.pdf) — fixed-key encryption in remote route-creation credential exchange; mitigation guidance.
17. [TwinCAT ADS firewall ports](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/115824651.html) — TCP 48898, UDP 48899 and TCP 8016.
18. [ADS Error Codes](https://infosys.beckhoff.com/content/1033/tc3_ads.net/9408165643.html) — includes `ClientResponseInvalid` (1876 / `0x754`).
19. [AdsUploadInfo interface](https://jisotalo.fi/ads-client/interfaces/AdsUploadInfo.html) — third-party reference for 8-, 24- and 64-byte upload-info record versions.

### Project evidence

The following repository test and benchmark artifacts are named by the supplied notes. Keep these links aligned with the actual paths and test names in the branch where this document is committed:

- `interop/` — cross-stack protocol and behavior tests.
- `interop/route_services_test.go` — managed-router UDP route/discovery observation.
- `interop/csharp/UdpDisco` — UDP discovery codec comparison.
- `interop/csharp/RouteDiscoHost` — managed-router discovery host fixture.
- Root README — benchmark environment and performance results.

If a result no longer has a runnable test or reproducible benchmark, change its label from `[Live]` / `[Bench]` to `[Observed]` or remove it.
