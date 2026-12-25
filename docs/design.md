# Design

Status: draft. Milestone M1 is implemented; everything marked M2 or later is a plan.

## 1. Goal

A self-hosted virtual LAN for a small set of personally owned machines, inspired
by ZeroTier but independent of its software and protocol. Every machine gets a
stable virtual IP. A VPS introduces nodes to each other and helps with NAT
traversal, but does not carry their traffic. Nodes talk directly whenever they
can. Where the direct path is missing or bad, another node relays.

It is a virtual LAN and not a tunnel for all traffic: a node installs a route for
the virtual prefix only. It never touches the default route or the system's DNS
settings.

In scope: Linux, Windows, macOS; IPv4 and IPv6 underlay; tens of nodes.

Out of scope for now: mobile clients, a hosted multi-tenant service, a web UI,
exit nodes, subnet routing and any interoperation with ZeroTier.

## 2. Key decisions

| Topic | Choice | Reason |
| --- | --- | --- |
| Language | Go | One static binary per platform, simple cross-compilation, and `wireguard-go` is a Go library. |
| Overlay layer | L3 (IP), not L2 (Ethernet) | macOS has no native TAP device and Wintun on Windows is L3 only. L3 covers SSH, RDP, SMB, HTTP and so on. The cost is no broadcast or LAN discovery; see section 11. |
| Data plane | Embedded `wireguard-go` with a custom `conn.Bind` | Audited protocol and forward secrecy. We do not design our own bulk encryption. |
| Control channel | UDP, on the same socket as data | The VPS has to observe the NAT mapping that peers will actually use. |
| Membership | Explicit allow-list on the VPS | Fits a personal network and leaves no open join endpoint to abuse. |
| User interface | Headless `vlan` binary plus a separate `vlan-ui` front end | Servers get a binary with no UI code at all. macOS and Windows are the targets of the front end; it also builds on Linux. |
| Direct first | A working direct path is left only if a relay is clearly better | Direct paths cost nobody else bandwidth and have the fewest parts that can fail. |
| Relaying | By other nodes. The VPS does not relay unless its `relay` option is on | Gets around symmetric NAT, CGNAT and bad routes. Every node relays by default and can opt out with `no_relay`. |
| Route metric | Latency and packet loss | These are the goals of relaying. Adding up bandwidth is secondary; see section 8. |

## 3. Components

```
        node A                      VPS                      node B
  +----------------+        +------------------+       +----------------+
  | TUN (M2)       |        | vlan server      |       | TUN (M2)       |
  | WireGuard (M2) |        |  - allow-list    |       | WireGuard (M2) |
  | path manager   |<------>|  - rendezvous    |<----->| path manager   |
  | UDP socket     |        |  - no traffic    |       | UDP socket     |
  +-------+--------+        +------------------+       +--------+-------+
          |                                                     |
          +--------------- direct UDP (preferred) --------------+
```

There are two binaries:

- `vlan` is headless and complete on its own. Subcommands: `keygen`, `pubkey`,
  `server`, `node` and `status`.
- `vlan-ui` is the optional graphical front end. It only talks to a running node
  and holds no keys or network logic.

A node serves its state as HTTP on a local control socket (`GET /v1/status`). The
socket is a Unix domain socket on all three platforms, since Windows 10 and later
support them. It sits in a directory only the owner can access. `vlan status` and
`vlan-ui` are both clients of it, and it is read-only for now.

`vlan-ui` serves an embedded page on a random loopback port and opens it in the
default browser. The URL contains a random token and the `Host` header is
checked, so other local users and web pages cannot read the status. A native
window and a tray icon need a third-party toolkit and are planned for M4.

## 4. Identity and packet format

Each node and the server own one X25519 key pair. The public key is the
identity. In M2 the same key becomes the WireGuard static key.

```
magic "VLN1" (4) | sender public key (32) | nonce (12) | AES-256-GCM(type (1) | body)
```

- Key: `HKDF-SHA256(X25519(self, peer), info = label | sender | receiver)`. Each
  direction has its own key, so a reflected packet does not authenticate.
- Magic and sender key are additional authenticated data.
- A receiver looks up the sender key first and drops unknown senders before any
  public-key work. The server never answers unauthenticated packets.
- WireGuard messages start with bytes 1 to 4, so the magic separates control
  packets from WireGuard packets on the shared socket.

Known limits of this layer:

- The keys are static, so control *metadata* (endpoints, names) has no forward
  secrecy. User traffic will have it, through WireGuard.
- Random 96-bit nonces are safe for about 2^32 messages per key. That is ample
  for control traffic but not for bulk relay data. M2 must therefore use
  per-session keys, or an authenticated relay session, for relayed WireGuard
  packets.

## 5. Rendezvous

1. Every 25 s a node sends `Register` with its local endpoints. If the server
   name has both A and AAAA records, it registers over both families.
2. The server records the source address it saw (the NAT mapping) and answers
   `Registered` with the observed endpoint and the node's virtual IP.
3. The server sends one `Peer` message for each other online node. Using one
   message per peer keeps datagrams below the MTU.
4. When a node comes online or its endpoints change, the server pushes its
   `Peer` record to all others at once. Both sides then start punching at
   roughly the same time.

`Register` carries a strictly increasing timestamp per address family, so a
captured one cannot be replayed to a running server. The server keeps these
timestamps in memory only: after a restart, an old packet could set a wrong
endpoint until the next genuine registration.

## 6. Path selection

- Candidates: local interface addresses, server-observed addresses, and the
  source addresses of authenticated pings (peer-reflexive).
- Interfaces of other VPNs (ZeroTier, Tailscale, WireGuard and generic tunnels) are
  skipped, by name. A path through one would look direct but depend on it.
- On new candidates a node pings all of them every 500 ms for 10 s, and repeats
  that burst every 60 s while no direct path exists.
- A path counts as usable only after a `Pong` that echoes a random transaction
  ID, so spoofed or replayed packets cannot redirect traffic.
- The direct path is pinged every 2 s, which also keeps the NAT mapping open, and
  is declared dead after 12 s of silence.
- Punching is retried every minute while a peer is reachable only through a relay.

Expected result by NAT type, which the simulated-network tests check:

| A | B | Path |
| --- | --- | --- |
| Port-restricted cone | Port-restricted cone | direct |
| Full cone | Symmetric | direct, via a peer-reflexive candidate |
| Port-restricted cone | Symmetric | none; needs a relay |
| Symmetric | Symmetric | none; needs a relay |

If both sides have working IPv6 and their firewalls allow punching, the NAT type
does not matter.

## 7. Relaying through other nodes

Implemented in M1:

- A node forwards a packet between two peers if it has a direct path to both. A
  packet therefore crosses at most one other node and cannot loop. The relay sees
  who talks to whom, but only ciphertext.
- Each path has a cost: `rtt + loss * 1 s + (10 ms if relayed)`. Thus 1% loss
  weighs as much as 10 ms. RTT and loss are measured end to end with pings and
  smoothed. These weights are first guesses, to be tuned on real networks.
- A node leaves a working direct path for a relay only if that at least halves the
  cost and saves more than 50 ms. In practice this means roughly 7% loss or more,
  or a large detour in the direct route. It returns once the relay's cost is no
  longer at least 25% lower.
- Relays not in use are compared once a minute, and every 2 s while the active
  path loses more than 2% or is missing.
- The VPS relays only if `relay` is on in its configuration. It is then treated
  like any other relay. **With it off, two nodes that cannot be punched and share
  no third node that reaches both have no connection at all.** `vlan status` shows
  such a peer with the path `none`.
- Existing direct and relayed paths keep working while the VPS is down. Only new
  introductions and changed addresses need it.

Planned for M3:

- *Duplicate sending.* When every single path is lossy, send each packet over the
  two best paths. With independent loss rates p and q, the combined loss is p*q.
  WireGuard drops the second copy by itself, because it repeats a counter. The
  cost is twice the traffic, so it applies only above a loss threshold.
- *Several hops.* Nodes gossip their measured links and run a shortest-path search
  over the mesh. The value over one hop is probably small in a personal network,
  so measurements from M2 decide whether this is worth it.
- Limits per relay, for example for metered or battery-powered machines.

Probing costs O(N) packets per peer, so O(N^2) per node. This is fine for tens of
nodes.

## 8. Splitting traffic (maximum flow)

Package `internal/flow` computes how to split traffic between two nodes over many
paths at once. It solves a minimum-cost maximum-flow problem with latency as the
cost, and limits both links and the uplink and downlink of each machine.

It is tested but deliberately not connected, for these reasons:

- It answers how to add up *bandwidth*. For latency and loss, the best single path
  or duplicate sending is the right tool, and splitting tends to hurt.
- By the max-flow min-cut theorem, relays never lift the total above the sender's
  own uplink, since that is a cut every path crosses. Splitting helps only if the
  direct route is slower than that uplink.
- It needs bandwidth estimates, and it reorders packets, which slows TCP. That
  requires a resequencing buffer or keeping each connection on one path.

## 9. Trust model

- Relays carry only ciphertext they cannot read.
- The VPS **is** trusted to report the right public key for each peer. A
  compromised VPS could introduce a rogue node or swap a key and intercept new
  connections. ZeroTier controllers have the same property.
- Planned fix (M5): an offline network key signs each membership record and
  nodes verify the signature, which removes the need to trust the VPS.
- Private keys live in files with mode 0600. Windows does not enforce that mode,
  so the installer (M4) has to set an ACL.

## 10. Milestones

| | Content | Done when |
| --- | --- | --- |
| M1 | Identity, rendezvous, punching, relay, relaying through any node, route choice by latency and loss, simulated-NAT tests, control socket, `vlan status`, browser-based `vlan-ui` | Tests pass; two real machines behind different NATs report a direct path |
| M2 | TUN on three platforms, `wireguard-go`, address and virtual-prefix route setup, MTU | `ping` and `iperf3` work between all platform pairs, direct and through another node |
| M3 | Duplicate sending under loss, relay limits, perhaps several hops | Measured latency and loss between real nodes improve over direct paths alone |
| M4 | systemd, launchd and Windows service, installers, native window and tray icon for `vlan-ui`, control socket access when the daemon runs as root | Survives reboot, sleep and network change unattended |
| M5 | Signed membership, enrolment without a restart, ACLs, peer names (through the hosts file or opt-in DNS) | A node can be added and revoked without touching the others |
| Later | TCP/443 fallback, UPnP/NAT-PMP, flow splitting, mobile | |

M2 needs two third-party Go modules (`golang.zx2c4.com/wireguard` and its
Windows counterpart) plus the signed `wintun.dll`. M1 uses only the standard
library.

## 11. Open questions

1. **Does the virtual LAN need broadcast or discovery** (LAN games, Bonjour,
   Windows network neighbourhood)? To be decided before M2. If so, the preferred
   design keeps the L3 device and forwards broadcast and multicast IP packets to
   all nodes. A real L2 device would need a TAP driver on Windows and an
   undocumented interface on macOS, and is needed only for non-IP protocols.
2. How many nodes are there, and which are usually online to relay for others?
3. Do any networks block or throttle UDP? If so, the TCP fallback moves up.

## 12. Alternatives considered

Headscale with Tailscale clients, NetBird, Nebula, EasyTier and a self-hosted
ZeroTier controller already solve much of this. They are the better choice if the
only aim is a working network soon. Building our own makes sense for full
control, relaying through every node by measured quality, and a small auditable
code base.
