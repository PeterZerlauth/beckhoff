# Specs not found in Beckhoff docs

Details figured out from the beckhoff repo, reverse engineering, or cross-stack testing. Everything here is de facto behavior: published protocol information is in `router_specs.md`, `client_specs.md` and `server_specs.md`.

## Evidence labels

- **[Beckhoff]** — described in Beckhoff documentation or present in Beckhoff's published ADS headers/API references.
- **[Live]** — reported as verified by this repository's cross-stack or integration tests (`compatibility/`, `integration/`). These results are version- and test-specific; run the tests again when changing the router or target version.
- **[Observed]** — reverse-engineered or packet-capture behavior. Not a public protocol guarantee.
- **[Bench]** — measured performance or interoperability behavior. Results depend on hardware, operating system, runtime and test setup.

## 1. AMS state flags beyond the published two

Beckhoff's public AMS header page documents bit `0x0001` (response) and bit `0x0004` (ADS command); the other bits are undefined or internal [Beckhoff]. Protocol dissectors and third-party implementations use these de facto names [Observed]:

| Bit | Commonly observed name | Qualification |
|---:|---|---|
| `0x0002` | `NoReturn` | Internal/de facto flag. |
| `0x0008` | `SysCommand` | Internal/de facto flag. |
| `0x0010` | `HighPriority` | Internal/de facto flag. |
| `0x0020` | `TimeStampAdded` | Internal/de facto flag. |
| `0x0040` | `Udp` | Internal/de facto flag; relates to UDP transport. |
| `0x0080` | `InitCmd` | Internal/de facto flag. |
| `0x8000` | `Broadcast` | Internal/de facto flag. |

Commonly used patterns [Live]: request = `AdsCommand` set, `Response` clear (`0x0004`); response = both set (`0x0005`); notification push (`0x0008`) is sent by the server as a request, not a response. Do not assume the internal bits are accepted by every router/runtime.

## 2. Router control protocol observations

The PortConnect/PortClose/GetLocalId layouts are the implemented and verified local router protocol — `router_specs.md` 3.6. What follows is observation, not specification.

### 2.1 Official managed-router behavior

The tested `TwinCAT.Ads.TcpRouter` build **7.0.453**:

- did **not** bind a UDP discovery socket and did **not** answer the tested ServerInfo or route-management requests [Live];
- **closes a connection** when it receives unsupported router-control commands; values such as `0x1004` and `0x1005` were observed to close it [Live].

Do not generalize into a rule that every value in `0x1000`–`0x100F` is ignored, or that every unassigned value is safe — the original notes contained both claims and they conflict. Safe rules: send only control messages known to be accepted by the peer; keep `cbSize`/`cbData` consistent; treat malformed lengths and unsupported commands as connection-fatal unless the target is known to do otherwise. The Go router instead logs and ignores unsupported control commands (`router_specs.md` 3.6). Results are tied to the named managed-router version, not to every native TwinCAT router [Live].

### 2.2 Router Notification (`0x1001`)

Reverse-engineering notes report that the tested official managed router interprets a `0x1001` notification body as a fixed **four-byte state value**; a longer body can leave the peer's frame stream out of alignment and close the connection [Live] [Observed]. The format is not publicly specified. Do not use `0x1001` for application-defined payloads. The Go stack does not send or handle router notifications.

### 2.3 GetRuntimeType (`0x1003`)

Recognized as a router-control value associated with runtime-type discovery; the Go router does not implement it and no verified payload layout exists [Observed]. Tracked in `Roadmap.md`.

## 3. Remote router links: the no-handshake model

Go routers establish remote links **without a handshake**: an inbound AMS data frame (`0x0000`) is adopted as a remote-router route when its source IP matches a configured `RemoteConnection` and no route for that NetId exists yet; the first connection wins, and a duplicate is closed. The source IP supplies the peer's NetId — this is the official no-handshake model. The tested official managed router identifies an inbound remote link by the configured peer source IP; observed behavior, not a general guarantee [Live].

A dropped Go remote route is re-dialed with exponential backoff, capped at 30 seconds; TCP keepalive detects some half-open connections [Live]. Inbound adoption refuses NetIds that are not configured (`remoteCfg` is the trust anchor), so a dial in flight cannot re-create a deleted route.

## 4. AMS/UDP discovery codec details

The datagram layout, implemented service set and tags are in `router_specs.md` 3.7. What is not covered there:

- The Go codec also accepts magic cookie `0xDE40F297` in addition to `0x71146603` [Live].
- Observed official tags the Go codec does **not** implement: `2` password, `13` username, `18` TLS fingerprint [Observed]. **Advisory:** the observed official Add-route flow sends the password **in clear text**. If these tags are ever implemented, use them only on a trusted network and never log them; prefer TLS-protected transports. See also Beckhoff Advisory 2017-002 in section 8.3.
- Tag `3` TcVersion (four bytes: version, revision, build) appears in observed traffic [Observed].
- String tags are treated as UTF-8 with a trailing NUL included in the declared length; code-page behavior should be checked against the target runtime [Live].

## 5. Device notification observations

The request/response layout and stream format are in `router_specs.md` 3.4/3.5; server-side behavior is in `server_specs.md` 5. What follows is de facto.

### 5.1 Time-unit caution

Beckhoff's public Add Device Notification page describes Max Delay and Cycle Time in milliseconds; lower-level ADS SDK declarations also expose 100-nanosecond conventions. The unit an application sees depends on the API layer and conversion. The Go wire encoder uses 100 ns ticks; the Go client/server APIs take `time.Duration` and convert [Beckhoff] [Observed] [Live].

Beckhoff recommends avoiding very large numbers of individual subscriptions (the public documentation mentions a recommendation of no more than 550 per device); grouping values into structures or using sum commands reduces notification overhead [Beckhoff].

### 5.2 Notification targets

- **Raw address:** an index group and offset. The Go server matches writes against the registered address [Live].
- **Symbol handle:** `ADSIGRP_SYM_VALBYHND` (`0xF005`) with the variable handle in `IndexOffset` — the path official clients use for name-based notifications [Beckhoff] [Live].
- **Device state:** `ADSIGRP_DEVICE_DATA` (`0xF100`), offset 0, length 4; the sample is `[AdsState LE16][DeviceState LE16]` [Beckhoff] [Live].

For official servers, prefer registering against the symbol handle rather than a raw symbol-memory address: the supplied tests report that official servers reject some raw-address registrations with `0x0701` (`DeviceServiceNotSupported`) [Live].

### 5.3 Invalidation and ordering

If a notification handle becomes invalid, a notification **without data** (zero-size sample) is the documented indication; treat it as invalidation, not an ordinary value [Beckhoff] [Live].

Do not correlate notifications with writes by arrival order — pair them by handle and sample value. Official servers were observed emitting extra or out-of-band samples around registration/change detection, and a push can arrive before the response to the write that caused it. The Go server's reported behavior is one push per actual change [Live].

### 5.4 Handle lifecycle

Releasing a symbol handle with `ADSIGRP_SYM_RELEASEHND` (`0xF006`) also tears down notifications registered against that handle in the Go `SymbolicServer`; the supplied interop notes report the same lifecycle from official servers [Live].

### 5.5 Bulk subscriptions

The Go client provides `SubscribeAll(mode, maxDelay, cycleTime, handler)` and `UnsubscribeAll(handles)` (`client_specs.md` 4). Raw-address bulk registration is intended for Go servers; use name-based registration against official servers when raw-address registration is rejected [Live].

### 5.6 Sum notification commands

`ADSIGRP_SUMUP_ADDDEVNOTE` (`0xF085`) and `ADSIGRP_SUMUP_DELDEVNOTE` (`0xF086`): the Go stack does not implement batched notification registration/de-registration and responds with `DeviceServiceNotSupported`; official clients then fall back to individual operations [Beckhoff] [Live].

### 5.7 Typed notifications and timing

The Go stack sends raw sample bytes; it does not implement the typed `AdsNotificationEx`/`AnyType` delivery abstraction of the official client APIs [Live].

Reported benchmark observations [Bench]:

- Go client inter-arrival jitter: approximately `0.4 ms` at 100 Hz and `0.13 ms` at 1 kHz.
- Official C# client measurement against the same Go server: approximately `0.5 µs`.
- The difference is attributed to Go runtime netpoll/scheduler wake-up latency; decoupled delivery, pooled buffers, GC tuning and thread pinning reportedly did not remove it.

These are measurements, not protocol limits; record CPU, OS, Go version, test duration and benchmark method before using them as a general comparison. The notes also report that a write-then-wait-for-push benchmark hangs against the official C# server (from both clients) while completing against the Go server — an unresolved interoperability/test issue, not defined ADS behavior.

## 6. Symbols and data types

### 6.1 Symbol index groups

Official `ADSIGRP_SYM*` names for the groups the Go stack models (the `ads.IndexGroupSymbol*` constants carry the same values; this is not a complete list of all symbol-related groups in newer ADS versions) [Beckhoff]:

| Index group | Value | Purpose |
|---|---:|---|
| `ADSIGRP_SYMTAB` | `0xF000` | Symbol table access |
| `ADSIGRP_SYMNAME` | `0xF001` | Symbol name |
| `ADSIGRP_SYMVAL` | `0xF002` | Symbol value |
| `ADSIGRP_SYM_HNDBYNAME` | `0xF003` | Resolve name to handle |
| `ADSIGRP_SYM_VALBYNAME` | `0xF004` | Value by name |
| `ADSIGRP_SYM_VALBYHND` | `0xF005` | Value by handle; also a notification target |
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

Newer Beckhoff API references define additional groups beyond `0xF010`. A defined constant does not mean the Go stack implements it, or that every target runtime supports it.

### 6.2 Symbol entry record

The `ADSIGRP_SYM_UPLOAD` record uses a 30-byte fixed header (`ads.SymbolEntryHeaderSize`) followed by NUL-terminated strings [Beckhoff]:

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

Common flags: `Persistent`, `BitValue`, `ReferenceTo`, `TypeGUID`, `TcComIfacePtr`, `ReadOnly`; exact meanings come from the Beckhoff header/API version of the target.

### 6.3 Symbol upload information versions

| Version | Size | Group | Main contents |
|---|---:|---|---|
| v1 | 8 bytes | `0xF00C` | Symbol count and symbol-blob size |
| v2 | 24 bytes | `0xF00F` | v1 fields plus data-type and dynamic-symbol counts/sizes |
| v3 | 64 bytes | `0xF00F` | v2 information plus encoding, flags and reserved fields |

The 8- and 24-byte structures are in Beckhoff examples/headers; the 64-byte v3 layout is described by current third-party ADS clients and is retained as a versioned implementation format, not a public reference [Beckhoff] [Observed]. The v3 layout used by this project:

```c
uint32 symbolCount;
uint32 symbolsBlockSize;
uint32 dataTypeCount;
uint32 dataTypesBlockSize;
uint32 maxDynamicSymbolCount;
uint32 usedDynamicSymbolCount;
uint32 invalidDynamicSymbolCount;
uint32 encodingCodePage;  // 0 is treated as UTF-8 by this implementation
uint32 flags;              // platform/base-type/string-encoding flags
uint32 reserved[7];
```

Some clients choose the information version from the response length and fall back to the legacy group if the extended group is unsupported; exact fallback error codes are client implementation behavior [Observed].

### 6.4 Data-type upload (`0xF00E`)

Beckhoff's dynamic symbol-upload example reads this group using the data-type byte length from the upload-info record [Beckhoff]. The Go parser handles a stream of self-delimiting entries with a 42-byte fixed header: eight 32-bit fields (entry length, version, hash value, base-type hash, size, offset, data type, flags), five 16-bit fields (name/type/comment lengths, array-dimension count, sub-item count), then strings, array dimensions, nested sub-items and optional flag-controlled sections. Optional sections vary with the type-description version and flags; treat unmodeled sections as wire data [Observed].

For large data-type blocks the Go client reads chunks using a resume-offset convention (`0x80000000 | entryCount`); a split entry is re-read from its beginning. Covered by tests against the target runtime, not described in the public overview [Live]. The client parses the stream into records and caches `Symbols()`/`DataTypes()` after upload; full typed marshalling from uploaded type descriptions is not implemented — unsupported values remain raw byte slices [Live].

### 6.5 Symbol handles and by-name operations

Beckhoff recommends symbol handles over raw index-group/offset access [Beckhoff]. The official C# client resolves and releases a handle per by-name operation; the Go client caches `name → handle` per client, so a repeated operation can skip the resolution round trip [Live] [Bench]. The cache drops/reacquires and retries once on stale-handle/symbol-version errors (`0x0703`, `0x0710`, `0x0711` where applicable); name-based notification registration retains its own handle until deleted. Names are matched case-sensitively [Live].

### 6.6 Symbol download

The Go stack's download convention — accept a symbol table in the upload-record format and replace same-name entries — is implementation behavior; do not assume a TwinCAT runtime accepts this payload or the same replacement semantics [Beckhoff] [Live]. Client and server share the `symbol` package for records and wire encoding [Live].

### 6.7 RPC method invocation and properties

`InvokeRpcMethod` follows the `<symbolPath>#<methodName>` convention: resolve the path to a symbol handle, invoke through Read/Write against the method's value handle. The server-side counterpart registers via `SymbolicServer.AddRpcMethod`. Parameter layout and marshalling are application-defined by the PLC method signature [Live]. Property access follows the observed `__get`/`__set` naming convention [Live].

### 6.8 Sum commands

Official sum index groups [Beckhoff]:

| Index group | Value | Operation |
|---|---:|---|
| `ADSIGRP_SUMUP_READ` | `0xF080` | Batch read |
| `ADSIGRP_SUMUP_WRITE` | `0xF081` | Batch write |
| `ADSIGRP_SUMUP_READWRITE` | `0xF082` | Batch read/write |
| `ADSIGRP_SUMUP_READEX` | `0xF083` | Extended batch read |
| `ADSIGRP_SUMUP_READEX2` | `0xF084` | Extended batch read, version 2 |
| `ADSIGRP_SUMUP_ADDDEVNOTE` | `0xF085` | Batch add notifications |
| `ADSIGRP_SUMUP_DELDEVNOTE` | `0xF086` | Batch delete notifications |

`SUMUP_READ` entries use a 12-byte header (`indexGroup`, `indexOffset`, `length`, each u32); the outer ADS ReadWrite `IndexOffset` is the entry count (zero can mean "infer from write-data length / 12"). `SUMUP_WRITE` carries the header list followed by concatenated data blocks; the response has one result code per entry. A `SUMUP_READ` response carries per-entry result codes and data in the explicit-count form; the Beckhoff header documents a compact data-only form when the entry-count field is zero [Beckhoff]. An entry with group `0xF005` addresses a symbol by handle.

The Go stack implements `SUMUP_READ`/`SUMUP_WRITE` on the server and `SumRead`/`SumWrite`/`SumReadMap`/`SumWriteMap` on the client, splitting batches that exceed one ADS packet; unsupported groups (`0xF082`–`0xF086`) return `DeviceServiceNotSupported`. The client falls back to individual operations when the target rejects a sum command; per-entry failures are returned in the result object, not promoted to a batch error. Verify fallback codes against the client version in use [Live].

## 7. Official-stack observations and corrections

### 7.1 ADS version fields

The device version is a one-byte version, one-byte revision, 16-bit build; version/revision range `0..255`, build is not restricted [Beckhoff]. Do not conflate the wire structure with .NET's `System.Version`, where a missing build can be `-1` — that sentinel is not a valid u16 on the wire. The Go server's test fixture answers ReadDeviceInfo with version `1.2.3` [Beckhoff] [Live].

### 7.2 Error code 1876 (`0x754`)

`0x0754` is `ClientSyncResInvalid` (`ADSERR_CLIENT_SYNCRESINVALID`): the **client** received an invalid response. It is a client-side error, not a general server response for an unknown ADS command; document unknown-command behavior using the actual error returned by the particular target [Beckhoff].

### 7.3 Stale symbol handles

`0x0711` is `DeviceSymbolVersionInvalid`; the header describes a possible symbol-version change and advises obtaining a new handle. The Go client retries once after reacquiring a stale handle in the relevant by-name paths [Beckhoff] [Live].

### 7.4 Symbol-info read sizing

The Go client uses a growing read buffer for symbol information: begin at 4 KiB, grow by a factor of 15 after `DeviceInvalidSize` (`0x0705`), stop after three attempts. The tested official server rejects a zero-length read with `0x0705`. This is a client strategy observed in the tested versions, not a protocol requirement [Live].

## 8. Security model

### 8.1 Plain ADS

Beckhoff states ADS was designed for protected environments and provides no cryptographic protection of its own: plain traffic can be observed, manipulated or forged with suitable network access. Restrict ADS to protected networks or use a secured transport [Beckhoff]. Treat an ADS route as broad access to the connected system, not a scoped read-only permission.

### 8.2 Official Secure ADS

Secure ADS is a **router-to-router transport channel**: TLS 1.2 between AMS routers (TCP 8016, TwinCAT 3.1 Build 4024.0+); existing ADS applications keep using the same commands. Transport encryption, not end-to-end. Key/trust models: self-signed certificates with fingerprint verification, pre-shared keys, customer-managed CA certificates [Beckhoff]. The wire design (`TlsConnectInfo`, frame-in-TLS rules) is in `router_specs.md` 3.8.

### 8.3 Route-creation credential advisory

Beckhoff Advisory 2017-002 documents a historical issue where credentials used by remote ADS route creation were encrypted with a fixed key; an attacker with network access during route creation could potentially recover them. Guidance: create static routes locally, or use Secure ADS. This concerns the route-creation credential exchange, not the general lack of protection for plain ADS [Beckhoff].

### 8.4 Go implementation status

The Go stack implements Secure ADS as a router-to-router TLS channel (self-signed certificates with SHA-256 fingerprint pinning; `router_specs.md` 3.8, `router/secure.go`): two Go routers exchange AMS traffic over TLS on port 8016 while client↔router and server↔router stay plain AMS/TCP. Official Secure ADS interoperability is therefore still not established here — the official C# stack does not implement Secure ADS; coverage is Go-router-to-Go-router plus spec conformance [Live].

## 9. Go-stack extensions and conventions

Behaviors that are Go-stack-specific or not part of the public ADS command definitions:

| Feature | Go component | Status / interoperability note |
|---|---|---|
| Route management over UDP (AddRoute/DeleteRoute/ReadRoutes) | `router` | Go-stack extension; the tested official managed router does not answer these services (2.1). |
| Remote route reconnect/backoff | `router` | Go implementation behavior. |
| Symbol-table download convention | `server`, `client` | Upload-record format; do not assume every TwinCAT server accepts it (6.6). |
| Name-to-handle cache | `client` | Go client optimization; invalidation/retry is implementation behavior (6.5). |
| Dynamic port allocation 32768–65534 | `router` | Go allocator range (`router_specs.md` 4.3). |
| Notification on-change baseline | `server` | Go server snapshots the value at registration (5.4). |
| Client-driven notification modes | `server` | Modes 1 and 2 are not supported. |
| Batch notification registration | `client`, `server` | `0xF085`/`0xF086` not implemented (5.6). |
| Router ignores unsupported control commands | `router` | Official managed router closes instead (2.1). |

A matching numeric constant does not by itself prove matching semantics or interoperability.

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
15. [Beckhoff Security Advisory 2017-001](https://download.beckhoff.com/download/document/product-security/Advisories/advisory-2017-001.pdf) — ADS is intended for protected environments.
16. [Beckhoff Security Advisory 2017-002](https://download.beckhoff.com/download/Document/product-security/Advisories/advisory-2017-002.pdf) — fixed-key encryption in route-creation credential exchange.
17. [TwinCAT ADS firewall ports](https://infosys.beckhoff.com/content/1033/tc3_ads_intro/115824651.html) — TCP 48898, UDP 48899 and TCP 8016.
18. [ADS Error Codes](https://infosys.beckhoff.com/content/1033/tc3_ads.net/9408165643.html) — includes `ClientSyncResInvalid` (1876 / `0x754`).
19. [AdsUploadInfo interface](https://jisotalo.fi/ads-client/interfaces/AdsUploadInfo.html) — third-party reference for 8-, 24- and 64-byte upload-info record versions.

### Project evidence

- `compatibility/` — cross-stack protocol and behavior tests (and `compatibility/csharp/` harnesses driven by them).
- `integration/` — end-to-end flows through the router.
- `benchmark/` and the root README — benchmark environment and C#/Go/C++ performance results.

If a result no longer has a runnable test or reproducible benchmark, change its label from `[Live]`/`[Bench]` to `[Observed]` or remove it.