# Examples

Three runnable programs, one per stack component, plus the AdsUtil route
manager (command line and GUI). Start the first three in this order, each in
its own terminal:

1. **router** — the AMS router, from the bundled `settings.json`:

   ```sh
   cd examples/router
   go run .
   ```

   Listens on `127.0.0.1:48898` with NetId `192.168.1.20.1.1`. The file
   layout matches the official Beckhoff router's `appsettings.json`, so the
   same configuration drives both routers. The bundled configuration also
   declares one remote (`cpp-harness`, NetId `192.168.1.21.1.1`,
   `OfficialPeer: true`) so the official C++ stack can connect without a
   PortConnect handshake — see [benchmark/cpp](../benchmark/cpp/).

2. **server** — a `SymbolicServer` on port 25000:

   ```sh
   go run ./examples/server
   ```

   Exposes three symbols (UDINT/REAL/STRING) with read, write and
   ReadWrite (0x09) callbacks, an RPC method (`FB_Math#M_Add`), and a
   background task that bumps the counter once a second and pushes
   on-change notifications.

3. **client** — connects through the router and exercises the read/write
   surface:

   ```sh
   go run ./examples/client
   ```

   Typed read, name-based read/write round trip, the RPC call, and an
   on-change notification subscription; prints the results and exits.

4. **adsutil** — the command-line face of AdsUtil: edits the AMS route table
   of a router settings file, discovers routers on the local network and
   probes route targets:

   ```sh
   go run ./examples/adsutil discover
   go run ./examples/adsutil list -file settings.json
   go run ./examples/adsutil add -file settings.json -type TCP_IP plc-9 10.0.0.9 10.0.0.9.1.1
   go run ./examples/adsutil probe -file settings.json
   ```

   Flags precede positional arguments; every command writes tab-separated
   lines and exits non-zero on failure, so it composes in scripts.

5. **adsutilgui** — the graphical face of AdsUtil (Linux, X11): a dark,
   immediate-mode window over the same core — broadcast search, single-host
   search, status refresh, the route table and a route form with advanced
   settings, written to the router's `settings.json`:

   ```sh
   go run ./examples/adsutilgui -file settings.json
   ```

   Built on the hand-rolled UI layer in [adsutility/gui](../adsutility/gui/)
   (no toolkit, JetBrains Mono); needs X11 headers to build.

The repository root additionally ships a single-process demo that runs
router + server together (`go run .`). See the [repository
README](../README.md) for the client-side snippet and the router
configuration reference, [specifications/README.md](../specifications/README.md) for protocol
details, and [interop/](../interop/) for cross-stack tests against the
official C# stack.