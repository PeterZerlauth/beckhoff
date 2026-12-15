# AdsUtil wireframe — Add Route dialog

Screen layout for the GUI frontend, mirroring the official TwinCAT XAE
**Add Route** dialog ([Infosys](https://infosys.beckhoff.com/content/1033/tc3_system/5211773067.html)).
The CLI exposes the same operations as subcommands (see the bottom of this
file). Every field lists its data source; `settings.json` writes follow the
official router schema, so both routers read the result.

## Main dialog

```
┌─ Add Route ──────────────────────────────────────────────────────────────────────────┐
│                                                                                      │
│  Host name / IP ┌────────────────────────────┐ ┌────────┐ ┌─────────┐                │
│                 │                            │ │ Search │ │ Refresh │                │
│                 └────────────────────────────┘ └────────┘ │ Status  │                │
│                                                           └─────────┘                │
│        ┌────────────┐                                                                │
│        │ Broadcast  │                                                                │
│        │ Search     │                                                                │
│        └────────────┘                                                                │
│                                                                                      │
│  ┌─ Target systems ───────────────────────────────────────────────────────────────┐  │
│  │ Host Name     Connected  Address        AmsNetId            TwinCAT   OS       │  │
│  │ PLC-1         ● run      192.168.1.10   192.168.1.10.1.1    3.1.4024  Lin      │  │
│  │ PLC-2         ● config   192.168.1.11   192.168.1.11.1.1    3.1.4024  Win      │  │
│  │ ▸PLC-3        ● run      192.168.1.12   192.168.1.12.1.1    4024.56   Win      │  │
│  │ …                                                                              │  │
│  └────────────────────────────────────────────────────────────────────────────────┘  │
│                                                                                      │
│  ┌─ Data of selected target system ───────────────────────────────────────────────┐  │
│  │ Route name (target)     PLC-3                                                  │  │
│  │ AmsNetId                192.168.1.12.1.1                                       │  │
│  │ Virtual AmsNetId (NAT)  (empty)                                                │  │
│  │ Transport type          TCP/IP                                                 │  │
│  │ Address info            192.168.1.12    ◉ Host name   ○ IP address             │  │
│  │ Connection timeout (s)  10                                                     │  │
│  │ Max fragment size (kB)  3072                                                   │  │
│  └────────────────────────────────────────────────────────────────────────────────┘  │
│                                                                                      │
│ Route related settings                                         [ Advanced settings ] │
│  ┌─ (expanded) ───────────────────────────────────────────────────────────────────┐  │
│  │ Route name (remote)   PLC-3                                                    │  │
│  │ Target route          ◉ Project    ○ Static    ○ Temporary                     │  │
│  │ Remote route          ○ None       ○ Static    ○ Temporary                     │  │
│  │ ☐ Unidirectional  (directed ADS communication; calls from the                  │  │
│  │                     opposite system are not created)                           │  │
│  └────────────────────────────────────────────────────────────────────────────────┘  │
│                                                                                      │
│                                                            ┌───────────┐   ┌───────┐ │
│                                                            │ Add Route │   │ Close │ │
│                                                            └───────────┘   └───────┘ │
└──────────────────────────────────────────────────────────────────────────────────────┘
```

### Field sources

| Field | Source |
| --- | --- |
| Host name / IP + Search | single-target lookup (DNS/IP resolve + AMS connect probe) |
| Refresh Status | re-probes the listed targets (connection state column) |
| Broadcast Search | `adsutility.Discover` broadcast on UDP 48899 — fills the list (host name, NetId, IP, TwinCAT version/OS, state) |
| Target list columns | exactly the Infosys columns: Host Name, Connected, Address, AmsNetId, TwinCAT, OS Version |
| Route name (target) | editable, defaults to the selected host name |
| AmsNetId / Virtual AmsNetId (NAT) | from the discovery entry, editable |
| Transport type | TCP/IP (the only transport this stack implements); selector kept for dialog parity |
| Address info + Host name/IP kind | route address kind: store the route by name or by IP |
| Connection timeout (s) / Max fragment size (kB) | route settings, written to `settings.json` |
| Route name (remote) | name under which the remote system stores this route |
| Target route (Project/Static/Temporary) | route persistence kind on the local side |
| Remote route (None/Static/Temporary) | route persistence kind on the remote side; None = Secure-ADS-only routes (certificate/PSK) |
| Unidirectional | directed-route flag |
| Add Route | validates, writes the route, then the login dialog below |
| Close | closes the dialog |

## Login dialog (after Add Route)

TwinCAT ≥ 3.1.4024 without Secure ADS — user name and password with
administrator rights, stored in the route so they are only needed once:

```
┌─ Login ────────────────────────────────────┐
│                                            │
│  User      ┌──────────────────────┐        │
│  Password  ┌──────────────────────┐        │
│                                            │
│            ┌────────┐   ┌─────────┐        │
│            │   OK   │   │ Cancel  │        │
│            └────────┘   └─────────┘        │
│                                            │
└────────────────────────────────────────────┘
```

With **Secure ADS** switched on, the dialog offers the three official key
provisioning modes instead (self-signed certificate, shared CA, preshared
key); this stack implements the certificate/PSK route setup, PSK is
deferred (see the roadmap):

```
┌─ Secure ADS route ─────────────────────────┐
│                                            │
│  Key provisioning:                         │
│  ◉ Self-signed certificate                 │
│  ○ Shared certificate authority (CA)       │
│  ○ Preshared key (PSK)   [deferred]        │
│                                            │
│  Certificate ┌────────────────────┐        │
│              └────────────────────┘        │
│                                            │
│            ┌────────┐   ┌─────────┐        │
│            │   OK   │   │ Cancel  │        │
│            └────────┘   └─────────┘        │
│                                            │
└────────────────────────────────────────────┘
```

## CLI mapping

The CLI exposes the same operations as subcommands:

```
adsutil discover                     # broadcast search (UDP 48899)
adsutil list                         # the router's effective route table
adsutil add <name> <netid> [flags]   # add a route (name, NAT, timeout,
                                     #   fragment size, route kinds, …)
adsutil edit <name> [flags]          # edit an existing route
adsutil remove <name>                # remove a route
```

Both frontends write the router's `settings.json` (official schema) and
reload the router — the same file the official router reads.
