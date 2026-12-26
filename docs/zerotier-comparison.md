# Virtual LAN features compared with ZeroTier

What ZeroTier offers as a virtual LAN, and how much of it this project has. Use it to
pick the next feature, and update the row in the same commit that adds one.

The ZeroTier column follows its [official documentation](https://docs.zerotier.com/)
as read on 2026-12-26. "Not stated" means that the pages read do not say it.

| Mark | Meaning |
| --- | --- |
| ✅ | Done and tried on real machines |
| 🧪 | Done, but tested only in simulations or not at all |
| 🟡 | Partly done; the note says what is missing |
| ❌ | Missing |
| ➖ | Left out on purpose |

## The virtual network

| Feature | ZeroTier | Here | Notes |
| --- | --- | --- | --- |
| Layer | [Emulates an Ethernet switch](https://docs.zerotier.com/protocol/) | ➖ | IP only. macOS and Windows have no suitable L2 device without a driver of our own; see [design, section 5](design.md#5-virtual-lan). |
| Protocols other than IP | [Yes, by EtherType](https://docs.zerotier.com/rules/) | ➖ | Follows from the layer. |
| IPv4 unicast | Yes | ✅ | MTU 1280. |
| IPv6 inside the network | [RFC 4193, 6PLANE](https://docs.zerotier.com/protocol/) or [a range](https://docs.zerotier.com/exitnode/) | ❌ | IPv6 is used only between the machines, underneath. |
| Broadcast | [A multicast group that all members join](https://docs.zerotier.com/protocol/) | 🟡 | UDP only, at most 100 packets/s per sender. Works from Linux to macOS. From macOS to Linux the packets arrived at the interface, but the firewall there dropped them. |
| Multicast | [Groups with subscriptions and a recipient limit](https://docs.zerotier.com/protocol/) | 🟡 | UDP only. Sent to every reachable device, without subscriptions. Fine for tens of devices. |
| Broadcasts to 255.255.255.255 from any program | Not stated | 🧪 | `capture_broadcast`, on Linux and Windows only. |
| Bonjour, `.local` names | Not stated | ❌ | macOS ignores this kind of interface. Needs an mDNS responder in the node. |
| Bridge to a physical LAN | [Yes, by an appointed member](https://docs.zerotier.com/bridging/) | ➖ | Needs L2. Routing to a subnet, below, covers most uses. |
| Several networks at once | [Yes](https://docs.zerotier.com/config/) | ❌ | One network per machine. |

## Addresses, routes and names

| Feature | ZeroTier | Here | Notes |
| --- | --- | --- | --- |
| Automatic IPv4 address | [From a pool](https://docs.zerotier.com/controller/) | 🟡 | `vlan member add` picks the next free one. Tried on the VPS by the user. |
| Fixed address | Indirectly described | 🧪 | `vlan member add NAME KEY IP`. An address never changes by itself. |
| Several addresses per device | Not stated | ❌ | |
| Routes to a physical subnet | [Managed routes](https://docs.zerotier.com/route-between-phys-and-virt/) | ❌ | WireGuard accepts only the one address of each device so far. |
| Default route, exit node | [Opt-in](https://docs.zerotier.com/exitnode/) | ➖ | This is a virtual LAN and not a tunnel for all traffic. |
| DNS settings | [Opt-in, limited on Linux](https://docs.zerotier.com/dns-management/) | ➖ | DNS stays untouched. |
| Names for devices | [Not by itself](https://docs.zerotier.com/dns-management/); a separate program | ❌ | Planned, through the hosts file or opt-in DNS (M5). |

## Connections

| Feature | ZeroTier | Here | Notes |
| --- | --- | --- | --- |
| Direct connections through NAT | [Yes](https://docs.zerotier.com/protocol/) | ✅ | Over IPv4 and IPv6, from a mobile hotspot to a home LAN. |
| Direct connections within a LAN | [Yes, with discovery](https://docs.zerotier.com/protocol/) | 🟡 | Works, but the server has to introduce the devices once. |
| Symmetric NAT on both sides | [Port prediction](https://docs.zerotier.com/protocol/) | ❌ | Falls back to a relay. |
| UPnP and NAT-PMP | [On by default](https://docs.zerotier.com/config/) | ❌ | |
| Relay by the server | [By root servers](https://docs.zerotier.com/protocol/) | 🧪 | Off by default: the VPS only introduces devices. |
| Relay by other devices | Not stated | ✅ | On by default, off with `no_relay`. |
| Leave a bad direct path | [With bonding of links](https://docs.zerotier.com/multipath/) | ✅ | By latency and loss, through any device. Took 1.3 s after an outage and 4.8 s after 30% loss began, in one test. |
| Several links at once | [Five policies](https://docs.zerotier.com/multipath/) | ❌ | One path at a time. Sending twice under loss is planned (M3). `internal/flow` can plan a split over several paths but is not in use. |
| TCP when UDP is blocked | [Yes, slow](https://docs.zerotier.com/relay/) | ❌ | |
| Change of network | Not stated | ✅ | From Wi-Fi to a hotspot and back, without a restart. |

## Access and security

| Feature | ZeroTier | Here | Notes |
| --- | --- | --- | --- |
| Members need approval | [Yes, in private networks](https://docs.zerotier.com/controller/) | ✅ | Always. There are no public networks. |
| Remove a member at once | [Yes](https://docs.zerotier.com/protocol/) | 🟡 | **Gap:** devices that know it accept it until their node restarts. |
| Membership signed for the devices | [Certificates by the controller](https://docs.zerotier.com/protocol/) | ❌ | The devices trust what the VPS says. Planned (M5). |
| Rules for the traffic | [Rules, tags and capabilities](https://docs.zerotier.com/rules/), in paid plans | ❌ | Only the firewall of each machine. |
| Single sign-on | [Paid](https://docs.zerotier.com/sso/) | ➖ | Of no use for one person's devices. |
| Encryption between devices | [Salsa20 and Poly1305](https://docs.zerotier.com/protocol/) | ✅ | WireGuard. |
| Forward secrecy | [No](https://docs.zerotier.com/protocol/) | ✅ | From WireGuard, for the traffic. Control messages do not have it. |

## Operation

| Feature | ZeroTier | Here | Notes |
| --- | --- | --- | --- |
| Self-hosted controller | [Yes](https://docs.zerotier.com/controller/) | ✅ | `vlan server` with `vlan member`. |
| Self-hosted introduction of devices | ["Enterprise engagement"](https://docs.zerotier.com/protocol/) for own roots | ✅ | The same server. Nothing depends on a third party. |
| API to manage the network | [Yes](https://docs.zerotier.com/controller/) | ❌ | `vlan status -json` only reads the state of a node. |
| Skip chosen interfaces | [Configurable](https://docs.zerotier.com/config/) | 🟡 | Those of other VPNs are always skipped; the list is fixed. |
| Background service | Yes | 🟡 | Linux and macOS are done. Windows is 🧪. |
| Restart by itself after a reboot | Yes | ✅ | Tried on Linux. |
| Mobile devices | [Yes, without broadcasts](https://docs.zerotier.com/bridging/) | ➖ | Out of scope for now. |

## Suggested order for what is missing

Chosen for a few devices of one person. The first two close gaps that such a user is
likely to notice.

| | Feature | Why | Where to start | Effort |
| --- | --- | --- | --- | --- |
| 1 | Remove a member at once | The only security gap in everyday use, for example after losing a laptop | The server reports the member list and nodes drop the rest: `internal/coord`, `internal/node`, `internal/tunnel` | Small |
| 2 | Names for devices | `ssh desktop` instead of an address | Nodes know all names already; write a marked block in the hosts file: new package next to `internal/netif` | Small |
| 3 | Bonjour and mDNS | Finds file shares and AirPlay by itself on macOS | An mDNS responder in the node; it also needs a decision on which interface answers | Medium |
| 4 | Routes to a physical subnet | Reaches printers and NAS boxes that cannot run a node | Member entries with extra prefixes; allowed IPs in `internal/tunnel`, routes in `internal/netif` | Medium |
| 5 | UPnP and NAT-PMP | More direct connections where punching fails | One more source of candidates in `internal/node/endpoints.go` | Medium |
| 6 | Send twice under loss | Best protection for games and calls, for twice the traffic | `SendTunnel` in `internal/node` | Medium |
| 7 | TCP when UDP is blocked | Works in strict networks. Goes against "the VPS does not relay", so it has to stay opt-in | A second transport between node and server | Large |
| 8 | IPv6 inside, several networks, traffic rules | No present need | | Large |
