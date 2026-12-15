# AdsUtil — Linux AMS route manager

A Linux-native AMS route manager — the equivalent of the TwinCAT XAE
**Add Route** dialog — for managing AMS routes without the Windows
engineering stack. The layout mirrors the official dialog as documented in
the [Beckhoff Infosys](https://infosys.beckhoff.com/content/1033/tc3_system/5211773067.html);
see [WIREFRAME.md](WIREFRAME.md) for the screen layout.

Two frontends share one core:

* **CLI** — shipped as [`examples/adsutil/`](../examples/adsutil/):
  `discover`, `list`, `add`, `edit`, `remove` and `probe` over the shared
  core (route files, AMS/UDP discovery, TCP probes). Scriptable: plain
  tab-separated output, exit codes, flags before positional arguments.
* **GUI** — shipped as [`examples/adsutilgui/`](../examples/adsutilgui/) on
  the immediate-mode toolkit in [`gui/`](gui/), in the spirit of the
  [RAD Debugger](https://github.com/EpicGames/raddebugger) (hand-rolled
  draw/UI/font layers, dark theme, panel layout, typeset in
  [JetBrains Mono](https://www.jetbrains.com/lp/mono/), SIL Open Font
  License — bundled). **Minimal dependencies** are a hard requirement,
  matching the RAD Debugger footprint: no cgo-heavy framework, no webview —
  one pure-Go font dependency and Xlib via cgo. The app renders the layout
  of [WIREFRAME.md](WIREFRAME.md): target list with broadcast/single-host
  search and status refresh, route add/edit form, advanced settings.

## Core (`adsutility` package)

* **Route files** — `RouteFile` loads/edits/saves the router's
  `settings.json` (`AmsRouter:RemoteConnections`, official RouteConfig
  schema). The file is carried as a generic JSON tree, so router-specific
  and unknown fields survive edits; numbers keep their formatting.
* **Discovery** — `Discover` broadcast search for TwinCAT targets on the
  subnet (host name, AmsNetId, IP, description); the AMS/UDP discovery
  codec lives here.
* **Probes** — `Probe`/`ProbeAll` resolve a target and dial its AMS/TCP
  router port (48898) with a timeout, reporting reachability.

## GUI toolkit (`adsutility/gui`)

Immediate-mode, display-free and fully testable: widgets render draw
commands into an ARGB framebuffer each frame, persistent widget state
(cursor, scroll, focus) lives in a per-widget state map, and the X11
backend (`gui/x11/`) presents the framebuffer and feeds input — raw Xlib,
no toolkit. Bundled fonts: JetBrains Mono Regular/Bold (`gui/assets/`,
OFL license text included).

## Capabilities (mirroring the Add Route dialog)

* **Discovery** — broadcast search for TwinCAT targets on the subnet
  (host name, AmsNetId, IP, TwinCAT version/OS, connection state); builds
  on the package's own `Discover` broadcast helper.
* **Route editing** — add/edit a route: name, AmsNetId, transport type,
  address (host name or IP), connection timeout, max fragment size. Written
  to the router's `settings.json` (official schema, so both routers read
  it). Route kinds (project / static / temporary) and virtual NetId (NAT)
  are deferred — they have no counterpart in the official TcpRouter schema.
* **Secure ADS** — certificate / PSK route setup; TLS landed (see
  [router docs](../router/README.md)), PSK is deferred.

## Placement

Core and GUI toolkit live in `adsutility/`; the CLI builds as
`examples/adsutil` and the GUI app as `examples/adsutilgui`. No new library
surface beyond the package itself.

## Status

CLI and GUI app shipped; Secure ADS route configuration in the route editor
is the open work. Tracked in the repository
[roadmap](../roadmap.md).