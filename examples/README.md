# Examples

This library does not ship separate example programs: the repository's
runnable example **is the root `main.go`**, which demonstrates the full
stack in one process.

What it covers:

- an AMS router started from `settings.json` (the same file works with the
  official Beckhoff `TwinCAT.Ads.TcpRouter`),
- a `SymbolicServer` exposing UDINT/REAL/BOOL/STRING/WSTRING symbols,
- an RPC method (`FB_Math#M_Add`) and a read-only property,
- a background task that mutates the data once a second and pushes
  on-change notifications.

Run it from the repository root:

```sh
go run .
```

See the [repository README](../README.md) for the client-side snippet and
the router configuration reference. For protocol details see
[specs/README.md](../specs/README.md), and for cross-stack tests against
the official C# stack see [interop/](../interop/).