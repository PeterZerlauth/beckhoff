# Examples

Three runnable programs, one per stack component. Start them in this order,
each in its own terminal:

1. **router** — the AMS router, from the bundled `settings.json`:

   ```sh
   cd examples/router
   go run .
   ```

   Listens on `127.0.0.1:48898` with NetId `192.168.1.20.1.1`. The file
   layout matches the official Beckhoff router's `appsettings.json`, so the
   same configuration drives both routers. The bundled configuration also
   declares one remote (`cpp-harness`, NetId `192.168.1.21.1.1`): the
   official C++ stack connects without a PortConnect handshake, and the
   router adopts it by source IP — see [benchmark/cpp](../benchmark/cpp/).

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

The repository root additionally ships a single-process demo that runs
router + server together (`go run .`). See the [repository
README](../README.md) for the client-side snippet and the router
configuration reference, [specifications/README.md](../specifications/README.md) for protocol
details, and [compatibility/](../compatibility/) for cross-stack tests against the
official C# stack.