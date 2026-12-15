# AdsUtil — Linux AMS route manager

A Linux-native AMS route manager — the equivalent of the TwinCAT XAE
**Add Route** dialog — for managing AMS routes without the Windows
engineering stack. The layout mirrors the official dialog as documented in
the [Beckhoff Infosys](https://infosys.beckhoff.com/content/1033/tc3_system/5211773067.html);
see [WIREFRAME.md](WIREFRAME.md) for the screen layout.

Two frontends share one core:

* **CLI** — scriptable: search, list, add/edit routes, dump the router's
  effective route table.
* **GUI** — immediate-mode, dark, raddebugger-style (native, panel/tree
  layout), typeset in
  [JetBrains Mono](https://www.jetbrains.com/lp/mono/) (SIL Open Font
  License — bundleable, fits the minimal-deps requirement). **Minimal
  dependencies** are a hard requirement, matching the
  [RAD Debugger](https://github.com/EpicGames/raddebugger) footprint: no
  cgo-heavy framework, no webview. Candidate approaches, lightest first:
  1. a tiny hand-rolled immediate-mode layer over X11/OpenGL + a font
     (true raddebugger parity, most work);
  2. [Gio](https://gioui.org) — pure-Go immediate-mode toolkit, no cgo for
     the common path (closest fit, least effort);
  3. Dear ImGui via cgo bindings — visually closest, but pulls in a C++
     toolchain and complicates cross-compilation (last resort).

## Capabilities (mirroring the Add Route dialog)

* **Discovery** — broadcast search for TwinCAT targets on the subnet
  (host name, AmsNetId, IP, TwinCAT version/OS, connection state); builds
  on the package's own `Discover` broadcast helper (the AMS/UDP discovery
  codec lives here now).
* **Route editing** — add/edit a route: name, AmsNetId, virtual NetId (NAT),
  transport type, address (host name or IP), connection timeout, max
  fragment size, and target/remote route kind (project / static /
  temporary). Written to the router's `settings.json` (official schema, so
  both routers read it).
* **Secure ADS** — certificate / PSK route setup; TLS landed (see
  [router docs](../router/README.md)), PSK is deferred.

## Placement

`adsutility/` in this repo, importing the `router`/`client`/`ams` packages —
no new library surface. The binary builds as `adsutil`.

## Status

Wireframe done ([WIREFRAME.md](WIREFRAME.md)); implementation not started.
Tracked in the repository [roadmap](../roadmap.md) (P2).
