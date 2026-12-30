# Design

See [Self-hosted LAN decisions](lan-roadmap.md) for current operator choices
and the measurements behind them.

Status: draft. M1 and the code of M2 are implemented. The services of M4
are implemented too, and so is M6, which was only tested on single machines. Everything
else marked M3 or later is a plan. Tested on real machines so far (2026-12-26): macOS 27 (arm64) and
Ubuntu 26.04 (amd64) on one LAN, with a server on a VPS. Ping, full-size packets and TCP
work in both directions, at about the speed of the Wi-Fi underneath (230 to 300
Mbit/s). Broadcast and multicast work from Linux to macOS. In the other direction
the packets reached the Linux interface, but its firewall dropped them. Not tested
on real networks: `capture_broadcast`, and broadcasts on Windows.

NAT traversal worked between an iPhone hotspot and the home LAN. One side used IPv6
and the other IPv4 through a NAT that rewrote the port. 40 pings had no loss and the
same latency as Tailscale on the same link (68 ms on average). Short TCP transfers
reached 6 to 15 Mbit/s, against 9 to 16 for Tailscale. That is too few and too noisy
a sample to tell whether there is a real difference.

The services were installed on both machines and the VPS. Both nodes started while
the server was down, kept trying for more than three minutes, and connected by
themselves within a second of each other once it was up. After a reboot of the Ubuntu
machine, its service started and had a direct path to the Mac 17 seconds after boot.
Restarting after a crash has not been tried yet.

Relaying was tested with a relay-only node on the VPS, while a firewall rule on the
Ubuntu machine dropped packets from the Mac (ping every 0.2 s). The same test ran
once with commit 38286d7, and once with the faster switching of sections 7 and 8:

| Direct path | Version | Until the relay took over | Lost before | Lost after | Back to direct |
| --- | --- | --- | --- | --- | --- |
| Blocked | 38286d7 | 11 s | 100% | 0% | 47 s after the block ended |
| Blocked | faster | 1.3 s | 100% | 0% | 53 s after the block ended |
| 30% loss | 38286d7 | 26 s | 32% | 0% | 66 s after the loss ended |
| 30% loss | faster | 4.8 s | 26% | 0% | 149 s after the loss ended |

The relay added about 10 ms. In simulations the faster version needs 0.9 to 1.9 s
after a direct path in use is blocked. After 30% loss begins, it typically needs 6 s;
90% of 1200 runs took at most 14 s, and the slowest took 36 s. Nothing was lost while
waiting for the return to the direct path.

The return after loss has been made faster since then, which is only simulated so far:
in 100 runs with 30% loss it took 26 s after the loss ended, and at most 30 s, instead
of about 2 minutes. With a steady loss of 5% or 8% the path also changes less often: 3
times and less than once in 20 minutes, instead of 11 and 10 times.

`vlan update` was tried in an isolated environment on Ubuntu, with a systemd that did
nothing: it replaced the program and kept the key. The installer for Windows set up one
machine, which got direct paths to the three others, without loss in 10 pings from each.
WSL on it reached the Mac by name without a node of its own. After a restart of that
machine the service came back by itself, about 25 s after the others had noticed that it
was gone. Updating worked there too, as the user reported. Uninstalling has not been
tried on Windows.

That restart showed an error: the probes that were lost while the machine was off counted
as loss of the direct path, about 50%. The Mac therefore used relays to it for three
minutes. Now more than ten lost probes in a row count as an interruption and not as loss.
In simulated restarts of 10 to 60 s the loss was 66 to 82% before, and at most 5% now.
When the same machine restarted with this version, it was gone for 23 s, and all three
others then had a direct path at once, with 0% loss. A break of about 2 s can still look
like some loss.

Finding each other without the server was tried with real programs that had no network
interface. On one computer, two of three nodes restarted with other ports while the server
was down; 20 s later all three were connected directly. Between a Mac at home and a Linux
machine in another network, both restarted with other ports while the server was down.
Without the mailbox they did not find each other within 40 s. With it, at Cloudflare, they
had a direct path between their public addresses about 9 s after the start. Each was tried
once.

It was also tried once with the installed services of six devices and version 0.7.1. The
server was stopped, then the Mac and the Linux machine in the other network restarted
within 7 s, both with other ports. Counted from its start, each had direct paths to all
five others after 4.4 s and 4.0 s, of which about 3 s were the wait for the server. Both
used the mailbox only afterwards: the other four devices were online all the time, so what
the nodes remember and the introductions were enough.

A port of the home router (Asus, MiniUPnPd 2.2) was opened with UPnP, while the Linux
machine in the other network sent it a packet every 0.4 s. None arrived before, and 20 in
the 8 s that the port was open. Afterwards the router still let that flow through, which
it already knew, but no packet of a new one, and had no entry for the port. A connection
that is possible only with such a port has not been tried yet.

With such ports, devices in one LAN can also reach each other through the public address of
their router, and in version 0.7.1 they often did. Seven alternating rounds between two
devices on Wi-Fi, measured without the tunnel, showed no clear difference: a median
round-trip time of 4.7 and 4.8 ms, and between 221 and 234 Mbit/s either way. Nor did
seven rounds between a wired device and one on Wi-Fi: 3.6 and 3.7 ms, 299 and 293 Mbit/s
to the one on Wi-Fi, 348 and 347 Mbit/s from it. Two wired devices were not measured. The
next version prefers the local network. When the same two
devices started four times with each version, 2 of 8 paths led through the public address
with version 0.7.1, and none with the change.

Removing a member was tried once, with a node on the VPS that had direct paths to both
machines. They dropped it 0.6 s and 1.0 s after the start of `vlan member remove`. It did
not come back, and their own direct path was not affected.

The installer updated both machines from the public release and kept their keys. It also
set up a new one, an Ubuntu machine in another network. That got direct paths to the
other two within a second of being let in, and 360 pings lost nothing.

Discovery ran with version 0.5.0 on all four machines. The two Ubuntu machines were seen
with SSH, the Windows machine with file sharing, and the Mac with all three services.
Finder on the Mac showed the Windows machine, and its port answered under the registered
name. Whether logging in to the share works has not been recorded. Finder called the
machine a Mac; section 5 has the remedy, which so far was only tried with test entries.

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
| Overlay layer | L3 (IP), not L2 (Ethernet), plus forwarding of broadcast and multicast | macOS has no native TAP device and Wintun on Windows is L3 only. Forwarding covers most discovery; section 5 lists what it does not. |
| Data plane | Embedded `wireguard-go` with a custom `conn.Bind` | Audited protocol and forward secrecy. We do not design our own bulk encryption. |
| Control channel | UDP, on the same socket as data | The VPS has to observe the NAT mapping that peers will actually use. |
| Membership | Explicit allow-list on the VPS | Fits a personal network and leaves no open join endpoint to abuse. |
| Without root rights | A TCP/IP stack in the process, on Linux and only on request | Works for any user, but only for TCP and not for all programs; see the end of section 5. |
| User interface | Headless `vlan` binary plus a separate `vlan-ui` front end | Servers get a binary with no UI code at all. The front end is published for macOS and Windows and installed with the node; it also builds on Linux. |
| Direct first | A working direct path is left only if a relay is clearly better | Direct paths cost nobody else bandwidth and have the fewest parts that can fail. |
| Relaying | By other nodes. The VPS does not relay unless its `relay` option is on | Gets around symmetric NAT, CGNAT and bad routes. Every node relays by default and can opt out with `no_relay`. |
| Route metric | Latency and packet loss | These are the goals of relaying. Adding up bandwidth is secondary; see section 9. |

## 3. Components

```
        node A                      VPS                      node B
  +----------------+        +------------------+       +----------------+
  | TUN            |        | vlan server      |       | TUN            |
  | WireGuard      |        |  - allow-list    |       | WireGuard      |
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

A node serves its state as HTTP on a local control socket (`GET /v1/status`, and
`GET /v1/history` for section 7). The
socket is a Unix domain socket on all three platforms, since Windows 10 and later
support them. Only the owner can access it. A node that runs as root uses
`/var/run/vlan/control.sock` and gives access to the user who ran `sudo`, or who
installed the service. `vlan status` and `vlan-ui` are both clients of it. It is
read-only, except that a node without an interface also opens connections through it
(`GET /v1/connect`, see the end of section 5).

`vlan service install` sets up a service of systemd, launchd or Windows. It copies the
program, configuration and key to directories that only administrators can write to,
because a service must not run a program that an ordinary user can replace. On Linux
the node keeps only the capabilities it needs, and the server runs as a temporary
user without privileges.

The unit of the server has `Type=notify`: the server tells systemd that it is ready once it
has its port. After a restart, `vlan` waits for that and reports an error if the server ends
or keeps restarting. A unit from an older version cannot tell, so `vlan` then watches for a
moment whether the process stays. `scripts/test-systemd.sh` tests this with the real systemd in
GitHub Actions.

`vlan update` writes down which services still have to be restarted (`vlan-update.json`, beside
the program, where everyone may read it) before it replaces the program, and keeps the old
program as `vlan-previous` until all of them run. If it is interrupted, the next run finishes the rest.

If Homebrew has installed the `vlan` that runs, `vlan update` copies the programs of that
version and downloads nothing, so that Homebrew alone decides about the version. The service
does not run them where they are, because the user who owns the directory of Homebrew could
then change a program that runs as root. For the same reason `brew upgrade` cannot update the
service, and the step with `sudo` remains. The front ends compare their version with that of
the service and show the command if the service is older. Installing and upgrading with the
formula were tried with a separate copy of Homebrew on macOS 27, and `vlan update` from there
only as far as `-check`.

**Signatures.** For a complete local directory, see the [offline bundle check](release-bundle.md).
The list of the published files (`SHA256SUMS`, with the installers and
licences) is signed, and `vlan update` checks that (`SHA256SUMS.sig`) before it uses the list
for anything. There is no option to skip this.

- The signature is ML-DSA-87 (FIPS 204) from the standard library of Go. Its keys stay in the
  installed programs for years, so it should also resist a quantum computer. The context
  string `vlan release` keeps signatures for other purposes from being accepted.
- `internal/release/keys.txt` has the public keys and is part of the programs. One signature
  by any of them is enough, so there can be a second key that is kept offline. Keep a copy of
  a private key too: without any, every device has to be updated by hand once.
- To replace a key that was lost or stolen, publish a version without it, signed with another
  one that the devices trust. Until a device has that version, it still trusts a stolen key.
- After checking the signed digest, `vlan update` reads the Go build information
  for each selected CLI and UI, including matching local copies. It requires
  the expected module, command, GOOS and GOARCH, a release tag, and clean
  Git metadata. Both programs must agree on tag, revision and commit time.
  These checks apply before staging, including with Homebrew and `-check`.
- Each replacement must have a commit time at least as recent as the
  installed program's known commit time. A lower numeric release version
  also stops the update, even at a later commit time. Older installations
  may lack either comparison point. Candidates must provide both.
  These checks cannot prove freshness, tag ancestry or the actual machine
  instructions. A same-version replay can pass. The signed list has no
  independent release version against which to check a consistent pair.
- This does not help a first installation, whose installer comes from the same place as the
  programs, nor against someone who controls the computer that builds and signs. Someone who
  controls the account can also keep new versions back.
- Versions before 0.9.0 do not check signatures, the update from them to 0.9.0 included.
- With Homebrew, the formula installs the signed list too, and `vlan update` checks the
  programs with it in the same way. But the `vlan` that checks then comes from Homebrew itself,
  so this does not help against a formula that someone else has changed.

`vlan member` edits the configuration of the server and restarts it. It holds a lock on
`server.json.lock` from reading to writing, so that commands at the same time do not lose
each other's changes. The restart interrupts
no connection, since nodes keep their direct paths and register again. The server
does not answer unknown nodes, but logs the key of one at most every 30 seconds, so
that a forgotten device can be told from a blocked port. Such a key is not proven to
belong to anyone; compare it with the device before adding it.

`vlan-ui` serves an embedded page on a random loopback port and opens it in the
default browser. The URL contains a random token and the `Host` header is
checked, so other local users and web pages cannot read the status. The page shows text from
other devices only as text. It makes links only for `http` and `https`, and requests nothing
from them by itself.

`VLAN.app` shows the same page in a native window on macOS, with the web view of the system. It
serves the page on a URL scheme that only its own window can reach, so it needs no port and no
token. It is built with MyGo, a third-party toolkit that is still in beta. `desktop/` is therefore
a Go module of its own: neither the toolkit nor its newer versions of `golang.org/x` get into
`vlan` and `vlan-ui`. A tray icon is planned for M4.

## 4. Identity and packet format

Each node and the server own one X25519 key pair. The public key is the
identity. The same key is the WireGuard static key. The control protocol derives its
keys with its own labels, so the two protocols never share a symmetric key.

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
  secrecy. User traffic has it, through WireGuard.
- Random 96-bit nonces are safe for about 2^32 messages per key. That is ample for
  control traffic but not for bulk data, so relayed WireGuard messages use a frame
  of their own:

```
magic "VLNT" or "VLNF" (4) | sender key (32) | other key (32) | MAC (16) | WireGuard message
```

The other key is the destination on the way to a relay (`VLNT`) and the origin on
the way out (`VLNF`). The MAC is HMAC-SHA256, truncated to 128 bits, with a key per
hop and direction. It makes sure that only members can use a relay. It has no nonce
to wear out. A replayed frame leads to a duplicate that WireGuard drops.

## 5. Virtual LAN

**Interface.** A node creates a TUN device and assigns the address it gets from the
server, with a route to the virtual prefix only. The prefix has to be a private IPv4
range, which nodes check themselves: a rogue server cannot capture other traffic.
The node also refuses a prefix that overlaps a network in use. All of this vanishes
with the interface when the node stops. IPv6 inside the virtual network is not
supported; the underlay can be IPv6.

**Encryption.** Packets go through `wireguard-go`. Each peer may only use its own
virtual IP. WireGuard sees peers instead of addresses: the node picks the path for
each message, so a path can change without a new handshake. A node accepts only
packets addressed to itself; it is not a router.

**MTU.** The virtual IPv4 network defaults to 1280 bytes. A full packet at this
size can grow to 1476 bytes, which fits PPPoE. The optional `mtu` in `node.json`
sets the same limit on a TUN interface or the userspace stack (576–1420 bytes).
For other values allow up to 20 bytes for a broadcast wrapper, 15 for padding,
32 for WireGuard, 84 for relay framing and 48 for UDP over IPv6. An MTU of 1080
leaves room for these on a 1280-byte path. The setting is local to the sender
and does not change control packets or negotiate an MTU with peers.

**Broadcast and multicast.** WireGuard sends a packet to the one owner of its
destination address. The node therefore wraps each broadcast or multicast in one
packet per reachable peer (IP in IP, RFC 2003), and the receiver unwraps it.

- It covers the subnet's broadcast address, 255.255.255.255 and 224.0.0.0/4.
- Only UDP is forwarded, at most 100 packets per second with bursts of 200, since
  each one costs a copy per peer.
- The receiver checks that the inner packet has the peer's own source address and
  really is a broadcast. Nothing is forwarded twice, so there are no loops.

Whether a program's broadcasts reach the virtual interface at all is up to the
program and its operating system:

| Case | Works? |
| --- | --- |
| Programs that use the interface's broadcast address or bind to its IP | Expected on all platforms |
| Programs that send to 255.255.255.255 without choosing an interface, as many games do | The system picks one interface, normally the physical one. `capture_broadcast` redirects these to the virtual network on Linux and Windows, and away from the physical LAN. Not available on macOS, where it would mean changing existing routes; sending to 255.255.255.255 from the virtual IP fails there with "No route to host". |
| Bonjour on macOS (`.local` names) | **No.** The system service skips point-to-point interfaces. Checked on macOS 27: it had joined 224.0.0.251 on Ethernet and ZeroTier's L2 interface, but not on a utun interface. The node registers some services itself, see below. |
| Avahi on Linux | Only with `allow-point-to-point=yes` in `avahi-daemon.conf`; the default is `no`. |

**Names.** The node writes the names of all known devices to the hosts file, as `NAME`
and `NAME.vlan`. This needs no DNS server and no change to the DNS settings.

- Only lines with the mark `# added by vlan` are changed. They are removed when the
  node stops, and again when the service is uninstalled, in case it had crashed. The
  file is checked once a minute, since others may change it too.
- The names come from the server, so a rogue one could choose them. It can only use
  single labels, and they can only point into the virtual network. A short name never
  replaces one that is in the file, the name of the machine, `localhost`, `wpad` or
  `isatap`. It can still hide a short name that only DNS knows; `no_hosts` avoids that.
- The service on Linux may write to `/etc/hosts` but not to the rest of `/etc`. It
  therefore changes the file in place. If another program replaces the file, this
  permission is lost until the service restarts; the log says so. The loss was only
  tried with the same mounts in bubblewrap, not with the service.
- On one Mac and two Ubuntu machines all names worked in all directions. A short name
  takes precedence over the same name from DNS, such as that of Tailscale's MagicDNS.
- The node locks the file, and reads it again right before it writes, since other programs
  change it without a lock. A change in the moment of writing can still get lost.
- A name that cannot be used, for example because the file has another entry for it, is part
  of the status, so that `vlan status`, `vlan-ui` and `vlan doctor` can tell what to use.
- A device that has been offline since the node started has no name yet.

**Discovery.** File shares, screen sharing and SSH of the other devices appear by
themselves on macOS, for example in Finder. Each node tells the others, in its answers
to their probes, which of these run on it: ports 445, 5900 and 22. The node on the Mac
registers them with the system's Bonjour service, under the name and virtual IP of the
device, as long as it can reach the device.

- The registration is for the own machine only (`LocalOnly`), so nothing reaches the
  physical network. It runs through `/usr/bin/dns-sd -lo -P`, one process for each
  service, since the C interface would need cgo. It ends with the process.
- Forwarding mDNS instead would not help: macOS does not listen on this kind of
  interface, records would point to addresses of the other device's own LAN, and
  Windows does not announce its shares that way.
- The server does not learn the services. Only the three known ports are believed, the
  name has to be a valid host name and the address has to be in the virtual network. A
  member can at most claim to have a service that it does not have.
- A service counts only if it can be reached at the virtual IP. Linux and Windows have
  a list of open ports. On macOS the node instead tries to take the port at its virtual
  IP, without listening, because `netstat` gave an empty list on macOS 27 when some
  programs started it. Neither way connects to the service, which would leave
  traces in its log. A firewall that blocks the service is not noticed.
- Finder takes a device without a `_device-info` record for a Mac. Nodes with services
  therefore also tell their operating system, and the Mac registers `model=Windows` for
  those that are not Macs, so that Finder shows a PC. There is no model for Linux. On
  macOS 27 Finder read the record only when the device appeared, so it is registered one
  second before the services. A record with port 0 had no effect.
- Not done: Avahi on Linux and WS-Discovery on Windows for showing services there, and
  passing on what devices announce themselves, such as printers and AirPlay.

**Services that the owner lists.** `services` in `node.json` has names, ports and protocols of
services that the other devices show, on every system.

- Each answer to a probe (`Pong`) carries a number that changes with the list. A node that does
  not know this list yet asks for it in its next probe (`Ping`). So the list costs nothing
  while it stays the same, and a lost packet only delays it. An answer without the number, as
  from an older version, empties the list.
- With 8 services and names of 40 bytes, the longest answer has 1063 bytes when it is relayed,
  headers included.
- The receiver checks the list like the sender: a name can only have printable
  characters, and the protocol has to be `tcp`, `udp`, `http` or `https`. The address is always
  the virtual IP of the device that sent it, so a member cannot point to another one.
- The list is independent of `no_discovery`, since the owner wrote it down on purpose. It is
  not registered with Bonjour.

### Without root rights on Linux

This is for machines where the user has an account but no
`sudo`, such as a shared server. The aim is TCP in both directions, with everything
installed in the user's own home directory. Creating a TUN device, setting its address and
route, writing the hosts file and installing a system service all need root rights, so this
mode does none of them. `vlan node` works this way on macOS and Windows too, but it is not
meant for them, and the service is for Linux only.

**Network stack.** With `"userspace": true` in `node.json`, the node uses the TCP/IP stack of
gVisor inside the process (`internal/userspace`) instead of a TUN device, behind the same
interface `tun.Device`. Rendezvous, punching, relaying, encryption and the server stay as they
are.

- The option is never chosen automatically. A node that quietly lost its interface because
  it was started without `sudo` would be hard to explain.
- `wireguard-go` has a package `tun/netstack` with the same stack, but it hides what this
  needs: setting the address later, since a node learns it only from the server, answering
  a connection only after the local service did, and keepalives.
- `no_interface` and `capture_broadcast` contradict the option and are refused with it.
  `no_hosts` is implied.
- The status has a field for this mode, so that `vlan doctor` does not take the node for one
  that only relays.
- The stack has a route to the virtual network only, and no UDP.

It was tried with real programs as an ordinary user on one Mac: a server, two nodes and an SSH
server that listened on 127.0.0.1 only. SSH reached it through `vlan nc`, and 200 MB arrived at
371 Mbit/s, in a single run. That says nothing about a real network. On Linux,
`scripts/test-systemd.sh` installs such a node with the real systemd in GitHub Actions, as an
ordinary user, and connects to it from another node on the same machine. Two machines and
a reboot have not been tried.

**Connections to other devices.** The system has no route to the virtual network, so
programs have to go through the node. `vlan nc HOST PORT` connects its input and output to a
port of a device, which is what SSH needs:

```
Host *.vlan
    ProxyCommand vlan nc %h %p
```

- The node resolves the names of its members, with and without `.vlan`, and connects only to
  their virtual addresses. It is not a way into other networks.
- `vlan nc` asks the node through the control socket. So whoever can open the socket can also
  connect as this device. It has mode 0600.
- With a normal node, `vlan nc` connects through the system, so that the same SSH
  configuration works on every machine.
- A SOCKS5 proxy for browsers and other programs comes later and is off by default. On a
  shared machine every user can connect to a port on 127.0.0.1, and would then be in the
  virtual network as this device. It therefore needs a password or a Unix socket.

**Connections from other devices.** The node accepts connections to the ports in
`services`, and passes each one on to the same port on 127.0.0.1. All other ports
refuse connections, and so does one whose service does not run. An idle connection to a
device that has disappeared ends after about 2 minutes.

- Passing on every port would be simpler, but would open programs that listen on 127.0.0.1
  because they rely on being local, such as databases and notebooks. So in this mode the
  list decides what is reachable, while with an interface it only informs.
- The firewall of the machine does not see these connections as coming from the virtual
  network, so its rules for `vlan-net` do not apply. Every member can reach the listed
  ports until there are ACLs (M5).
- The service sees 127.0.0.1 as the origin. Its log does not show which device connected,
  rules by address do not work, and a service that trusts local connections trusts all
  members. The node logs the device and the port instead.
- If the service does not run, another user of the machine can take its port and receive the
  connections. SSH notices this through the host key; plain HTTP does not.
- UDP is not passed on at first, so a service with the protocol `udp` is an error.
- Discovery does not look at the open ports of the system, which others cannot reach here.
  It reports those of its three known ports that are in `services` with a TCP protocol.

**Service.** `vlan service install node -user` first checks whether the user's systemd
answers `systemctl --user show --property=Version`. If it does, the installation uses
the user service below without `sudo`.

| | System service | User service |
| --- | --- | --- |
| Program | `/usr/local/bin/vlan` | `~/.local/bin/vlan` |
| Configuration and key | `/etc/vlan` | `~/.config/vlan` |
| Unit | `/etc/systemd/system` | `~/.config/systemd/user` |
| Runs | from boot | while the user is logged in, or from boot with lingering |

- Lingering is turned on with `loginctl enable-linger`. Whether users may do that for
  themselves depends on the system. The installation tries it and says so if it fails; the
  node then still runs during a login. Uninstalling leaves it on, since other services of the
  user may need it.
- The systemd of the user can have another `XDG_CONFIG_HOME` than the shell, and then does not
  look into `~/.config`. The installation therefore enables the unit by its path, which makes
  systemd link it to where it does look.
- Only the installation needs `-user`. The other commands choose the service of the user if
  there is one, unless root runs them.
- A system service must not run a program that an ordinary user can replace. This does not
  apply here, since the service has only the rights of that user. But every program of the
  user can read the key and replace `vlan`.
- `vlan update` replaces the program in the home directory and checks the signature as
  before.
- Some clusters share one home directory between machines. Two nodes with the same key would
  take the address from each other, so the unit is bound to one machine with
  `ConditionHost=`, a second one refuses the installation, and the control socket is in
  `$XDG_RUNTIME_DIR`.
- If root runs a node on the same machine and denies access to it, `vlan status` takes the
  node of the user.
- The node makes the machine reachable from outside. On a machine that belongs to someone
  else, the user should check that this is allowed.

**Without user systemd.** A detached copy of the installed binary supervises the node
and pipes its output through the same rotating log writer used on macOS and Windows.
It retries after five seconds. A lifetime lock excludes a second supervisor. Removing
`daemon.pid` requests shutdown, and the supervisor waits for the child before releasing
the lock. On Linux the child also dies if the supervising thread is killed.

The `daemon` marker in `~/.config/vlan` stores the machine ID and keeps updates on the
same backend. The control socket stays beside it across logins. A generated unit left
by a failed install can be removed if it has no enable link and the node is idle.
An explicit `-reboot` requests a user crontab entry. Cron starts the supervisor only
on the matching machine. Neither surviving logout nor running at boot is guaranteed
on machines with restrictive session policies or an unavailable home directory.

**What is missing compared with an interface:**

| Case | Without root rights |
| --- | --- |
| SSH, HTTP and other TCP to other devices | Through `vlan nc`, later also SOCKS5 |
| TCP from other devices | Only to the ports in `services` |
| Ping from other devices | Answered by the node, even if no service runs |
| `ping` to other devices | No. `vlan status` shows the latency; a command `vlan ping` is possible |
| Names in all programs | No, only in `vlan nc` and the proxy |
| UDP, broadcast, multicast, most games | No |
| Relaying for others | Unchanged |
| Speed | Expected to be lower, not measured |

**Cost.** `gvisor.dev/gvisor` is a new dependency, with `github.com/google/btree` and
`golang.org/x/time`, in the versions that `wireguard-go` names. `vlan` for Linux grows from
9.4 to 11.6 MB, and on the other platforms too. `vlan-ui` does not contain it.

**Alternatives:**

| Alternative | Why not |
| --- | --- |
| TUN device in a user namespace | An ordinary user can create a real interface in a network namespace of their own, and `vlan exec PROGRAM` could run programs there, with `ping` and UDP. But some distributions restrict such namespaces, only programs started this way see the network, and they lose the normal one unless that is rebuilt too. Could be added later for UDP. |
| Persistent TUN device, or `CAP_NET_ADMIN` on the program | Full function, but an administrator has to set it up once. Whoever has `sudo` for that can install the normal service. |
| Replacing the network calls of programs with `LD_PRELOAD` | Fails for static programs, which includes most written in Go. |

**What is left:** a trial on a real Linux server without `sudo`, in both directions and after a
reboot with lingering. Then SOCKS5, and `vlan ping` if it is missed. The installer
`install.sh` cannot set up such a node yet.

## 6. Rendezvous

1. Every 25 s a node sends `Register` with its local endpoints. If the server
   name has both A and AAAA records, it registers over both families. For relaying
   it uses the address that answers. If another one has answered the last registration
   for 1 s and this one has not, the node changes to the other one.
2. The server records the source address it saw (the NAT mapping) and answers
   `Registered` on the same path with the observed endpoint and the node's virtual IP.
   A node marks the registration on the route it uses for relaying. The latest
   preference by the node's sequence number wins across both families. The server
   forwards both probes and data back that way. It follows a port change in that
   family at once. After 30 s without a refresh it can fall back to a registration
   received in the last 30 s. Until a node indicates a preference, including for older nodes,
   the server keeps using the source of the latest registration.
   On Linux, everything to a node comes from the address of the server that the node
   registered at. The system alone would choose the source by the way back. For a node behind
   a proxy on the same VPS that was an internal address, and the node never got the answers.
3. The server sends one `Peer` message for each other online node. Using one
   message per peer keeps datagrams below the MTU.
4. The server remembers two observed public IPs per family for up to 80 s
   apiece. A port change replaces the old port for that IP. Alternating between
   known addresses keeps their order stable. When a node comes online or its
   endpoint list changes, the server pushes its `Peer` record to all others.
   A peer with a healthy direct path probes only new alternatives once.
   Peers with missing or suspect paths still start a full round of punching.
5. A server that stops says so to all online nodes. They register again after 0.5 s
   and then every 2 s, so that they soon learn about a changed list of members. If
   that message is lost, it takes until the next regular registration.

`Registered` has to fit in one packet of 1280 bytes. This limits a network to 70
devices. The record of a new member can overtake the list that contains it. A node
ignores such a record and registers again after 2 s.

`Register` carries a strictly increasing timestamp per address family, so a
captured one cannot be replayed to a running server. The server keeps these
timestamps in memory only: after a restart, an old packet could set a wrong
endpoint until the next genuine registration.

### Compact membership receipts

A server instance has one immutable membership revision. SHA-256 covers the
literal ASCII tag `vlan/membership/v1`, the four network address bytes, one
prefix-length byte, then each full 32-byte public key and its four virtual
IPv4 bytes in ascending bytewise key order. Names, endpoints, relay policy
and gateway grants are excluded. This non-secret value compares authorization
views for equality only. It carries no ordering or synchronization guarantee.

Nodes request a checked receipt with `checked: true` in authenticated
`Register`. The optional `c` in `Registered` carries the first 11 bytes of
SHA-256 of the sealed request and one byte giving the member count. This
echo distinguishes flights even if a timestamp repeats across restarts.
Authentication still comes from the existing channel. The echo is never
saved. Old servers ignore the request field and get no receipt. The
coordinator still accepts the earlier bare digest only for a registration
requesting `receipt: true` without `checked`.

The node reports only after accepting the list and finishing removals.
It requires a successful write, the current round and endpoint, a matching
address family, a reply under 3 s old, and the exact negotiated JSON
encoding with a complete, unique list including self. Changed mappings,
moves, new server addresses, shutdown and server goodbyes invalidate
outstanding checks. Cache restoration and gateway grants cannot trigger
a receipt. Ordinary registration and removal do not depend on the check.

One authenticated `TypeMembershipReceipt` carries the SHA-256 of the entire
sealed response, a nine-byte bitmap of known positions in wire order
(low bit first), and SHA-256 of the corresponding full public keys and
four-byte IPv4 addresses in that order. The node includes itself and every
retained peer. Conflicting local assignments suppress the report. The
server recomputes the subset from its own roster and requires the sender
among the set bits. A mismatch consumes the binding and clears confirmation.
This detects a stale retained key even if its eight-byte prefix is reused,
or a stale virtual address. No extra peer records or keys are distributed.

The checked request adds 15 bytes. The 70-member IPv6 fixture grows from
1208 to 1231 sealed response bytes. If either extension would exceed 1232
bytes the sender falls back to ordinary registration without the check.
The checked receipt costs 138 bytes before IP and UDP headers. There is no
reply or retry. In a steady single-path simulation one node sent four
registrations and four receipts over 100 s.

For each member the server keeps the latest binding per address family
to allow one return path to fail. A new registration replaces that slot
even on write failure. Only a complete roster of 1–70 members, successfully
written within 1232 bytes, can qualify. The authenticated sender, source
address and port, and digest must match within 32 s. Acceptance consumes
that binding and all older sequences across both families. The server
records its own confirmation time without renewing liveness. State is
in memory only. Restart or reconfiguration loses all evidence, even if
the revision is unchanged. Replaying a registration elicits a freshly
sealed response, so the old receipt cannot confirm it.

- **offline** — no registration in the last 80 s, including immediately
  after restart. No inference about device enforcement is possible.
- **unsupported** — online without the capability or a supported roster.
- **pending** — capable and online without a fresh confirmation.
- **applied** — within the last 80 s a trusted member reported accepting
  and applying the exact compact list and its removals. A new registration
  for the same view need not erase that report. Reconnection after expiry
  requires fresh confirmation.

A receipt is a trusted report about a compact list at application time.
The coordinator cannot tell if a dishonest sender omitted a peer. Unknown
positions reveal no full identity, and later peer records may change the
local view. A receipt grants no access and makes no claim about tunnel
enforcement.

### Local membership status

The packet loop atomically publishes immutable summaries per member.
A read samples these independently in loaded order. The JSON fields are
`revision` and `members`, with one-based `slot`, `state`, optional unsupported
`reason` and optional historical `last_confirmed` and `last_report`. No names,
keys, addresses or configuration paths cross this socket. A slot is local
to this server instance. A missing capability can also mean that the node
omitted the request to stay within its packet budget. It describes the
negotiated capability, not a detected client version. After expiry a delayed
registration on the older address family cannot establish capability.
An incomplete roster takes precedence over a missing capability.

A separate Unix stream accepts one fixed request and returns a versioned
snapshot up to 1 MiB. It has no mutation operation or node control access.
One worker handles local requests with a one-second deadline. Socket failure
leaves registration running. Linux uses abstract sockets with SO_PEERCRED.
For the DynamicUser service only root can read, and the client checks the
peer against systemd's MainPID across connection establishment. Foreground
Linux uses the effective UID and a hash of the absolute configuration path.
On macOS the socket lives beside the configuration in a private directory.
Both foreground peers check for the same effective UID. There is no status
file or polling, and no new traffic to devices.

### While the server is down

Existing connections do not need the server. New ones, for example after a restart, use
three things instead. A node starts to use them when the server has not answered
for 3 s after the start, or for 40 s later on.

1. **Memory.** A node saves its own name and address, the list of members, and where it
   last reached the others. It uses this only until the server answers, and only for 7
   days after the server last confirmed it. The file is `node.state.json`, beside the
   configuration or in `/var/lib/vlan` for the service on Linux. Devices whose addresses
   have not changed, for example on one LAN, find each other with this alone.
2. **Introductions.** A node asks every peer that it reaches directly to introduce it to
   the ones it does not reach (`Introduce`), at most every 10 s for each. A peer that is
   directly connected to both sends each the current addresses of the other
   (`Introduced`), so both punch at the same time. An introduction only adds addresses to
   try: a node ignores one for a device that it does not know, and names and virtual
   addresses come from the server alone.
3. **Mailbox.** This is optional and off unless `mailbox` is set in `server.json`. The
   server tells the nodes its URL. The mailbox is a Cloudflare Worker with one SQLite
   Durable Object (`worker/`). A node asks `stun.cloudflare.com` for its public address,
   from the socket that it uses for everything else. It leaves its addresses in the
   mailbox, encrypted separately for each member (`Whereabouts`), and reads what the
   others left for it, by plain HTTPS requests.

Two nodes do not read the mailbox at the same moment, but punching through two NATs needs
both. So while a peer has a message in the mailbox, a node pings its addresses every 5 s,
which keeps the NAT open for the answer.

A node uses the mailbox every 2 s for a minute after something new, then every 10 s, and
every minute while all peers are connected directly. With more than five devices the
interval grows, so that the whole network stays below half of the 100,000 requests per
day that are free. In a simulated hour, two devices looking for a third one sent 716
requests, 30 of them with messages. The mailbox forgets a message after 10 minutes.

What this does not solve: two devices behind symmetric NATs, which need a relay anyway,
and a node that cannot reach the server while the others can, because those do not look
into the mailbox. It still gets introductions.

A Worker can receive UDP itself since December 2026, but only in a zone with a paid plan.

## 7. Path selection

- Candidates: local interface addresses, server-observed addresses, the source
  addresses of authenticated pings (peer-reflexive), and a port that the router opened.
- By default that port comes from UPnP (`internal/upnp`). It is for UDP and leads to the socket of the
  node, if possible under the same number. The lease is one hour and is renewed every 10
  minutes. The node looks for a router again when its IPv4 addresses or the way
  out change, or after 15 minutes without success. A network change withdraws
  the old endpoint at once, cancels discovery and ignores late results even if
  the private address stayed the same. The old lease is left to expire.
  It uses no port that already leads elsewhere, and none if the
  router has no public address itself. On Linux it also asks the default gateway directly,
  because a firewall such as ufw drops answers to the multicast. Only the URL of the
  device that answered is asked.
- `no_upnp` disables all automatic mapping. An omitted `router_protocols`
  preserves the UPnP Keeper, an empty list disables it and an explicit
  list of PCP and/or NAT-PMP selects one NewLeaseKeeper instead. Never
  start another mapper on error. UPnP cannot join this fallback list
  until its writes have equivalent exclusion tracking. The Linux adapter
  reads the default route, checks a physical device via sysfs and requires
  one private IPv4 address compatible with the socket, outside the overlay.
  A competing route to the gateway or missing direct route disqualifies it.
- Use one owner for the socket's lifetime. Its snapshot must identify
  the selected physical interface, local IPv4 prefix and Linux route
  table together. Supply an empty snapshot on ambiguity. Only a single
  on-link private default gateway qualifies. Notify Keeper.Moved even
  for a new network with identical addresses. The owner rechecks the
  path before publication and between NAT-PMP address discovery and
  allocation. Moves cancel work and withdraw candidates immediately.
  Even a same-address move drops NAT-PMP renewal authority here, skipping
  the backend's optional same-path recheck. Exclusion deadlines survive.
- Renew the working protocol by half its grant or ten minutes, whichever
  comes first. A lost renewal can retain the candidate only until its
  confirmed expiry, even during a blocked exchange. PCP keeps its random
  nonce for renewal. Withdrawal drops renewal authority for both protocols.
  Neither sends deletes. A definite refusal permits trying the next
  protocol once any previous hold ends. After one failed pass, wait at
  least fifteen minutes. A lost write holds off all allocations for the
  requested hour. Even an unusable correlated oversized grant excludes
  replacement on its original interface, prefix and gateway for the full
  reported lifetime, even after leaving and returning. Other paths wait
  only the requested hour for that grant. Holds are in memory
  only and cannot protect across a process restart.
- LeaseStatus reports a protocol and expiry for a candidate, or a zero
  expiry without one, with fixed reasons and no addresses. It does not
  probe a gateway. A public mapping does not establish reachability.
  Direct punching and relay selection are independent. Tests use fake
  clocks, synthetic packets and loopback. Status and netcheck take a
  local control snapshot. Only legacy UPnP populates the old mapped field.
  See the [simnet comparison](router-connectivity.md) for direct rates
  and latency on shared fixtures. Hardware interoperability remains unverified.
- On a change of network the node registers again and rechecks working
  direct paths and active relays without restarting the tunnel. Missing
  direct paths start punching. The node drops old observations, unanswered
  probes and pending registrations. A lookup or mailbox reply that started
  on the old network cannot supply addresses for the new one. Membership
  and the timestamps used to order messages survive the move.
- The node watches link addresses and default gateways even when UPnP
  is off. Linux and macOS routing notifications prompt a fresh snapshot.
  All systems, including Windows, also check every few seconds. A gap of
  eight seconds or more on the wall clock suggests a wake or a long pause.
  A forward clock correction can cause the same recheck. The node's own
  tunnel and rotation of temporary addresses in one IPv6 subnet do not.
  Changes settle for 250 ms and cause at most one recheck every two seconds.
  A failed read does not stand for a missing interface. The monitor does
  not inspect Wi-Fi names, log routes or change the routing table.
- Interfaces of other VPNs (ZeroTier, Tailscale, WireGuard and generic tunnels) are
  skipped, by name. A path through one would look direct but depend on it.
- On macOS, a VPN or proxy that takes all traffic would also take that of the node
  (`internal/underlay`). Shadowrocket, for example, gave the socket another public port and
  let no IPv6 through. So every 5 s the node looks up the routes to the server and to a
  public address, which sends nothing. Only with explicit `allow_bypass`, if one leads to a tunnel, it binds its
  socket to the first physical interface that the system prefers (`IPV6_BOUND_IF`, which
  also counts for IPv4). The socket keeps its port. Without such a program it is never bound,
  because a bound socket reaches only the networks of that one interface.
  - It does not do this if the server has a private address inside the tunnel, or one that
    is only reached through another interface.
  - After 15 s in which neither the server nor a device counts as connected, it goes back to
    the tunnel for 10 minutes. As the server counts for 40 s after its last answer, this takes
    up to 40 s.
  - A made-up or private answer for the name of the server is checked with the DNS servers of
    the physical interface.
  - The mailbox, updates and everything that people do on the machine keep to the system's
    routes.
  - Tried on 2026-12-28 on one Mac with Shadowrocket. The node had direct paths to all seven
    devices, two of which the version before reached only through others. When Shadowrocket
    was switched on while the node ran, these two were relayed for 5 s. Switching it off
    changed no path. Not tried: other proxies, made-up DNS answers, and a network that only
    lets the VPN through.
- On new candidates a node pings all of them every 500 ms for 10 s, and repeats
  that burst every 60 s while no direct path exists.
- A `Pong` also tells the version of the program, the services to be found, and the
  country of the sender if it is known. People see these in `vlan status`; nothing else
  depends on them. The country comes from the host of the mailbox, asked again only when
  the public address changes. Without a mailbox nobody is asked. `vlan netcheck` asks
  servers of Cloudflare, but only when somebody runs it.
- A member's authenticated `Pong` includes an optional JSON boolean `relay`.
  Only answers to outstanding probes at most 3 s old count. The newest probe's
  send time orders the answers. After 12 s, or if an older sender omits the
  field, willingness is unknown and normal probing is allowed. Older receivers
  ignore the field. A false answer cancels routes and pending probes through
  that member immediately. A true answer still requires a live direct hop and
  end-to-end measurements. It gives no preference in route selection.
  `no_relay` blocks forwarding both control and tunnel traffic locally, even
  for callers that ignore this signal. The member can still use other relays.
  The coordinator's registration flag is independent.
- A path counts as usable only after a `Pong` that echoes a random transaction
  ID, so spoofed or replayed packets cannot redirect traffic.
- An authenticated direct ping from a new address can reveal a changed NAT
  mapping even while the server is down. Keep up to four such addresses and
  send at most one return probe per peer every 500 ms. If the old path is
  overdue, a fresh answer to our own probe can confirm the new mapping.
- Among several addresses that work, one that the peer has in the local network is used
  unless another takes less than half the time and saves 10 ms. Otherwise the node changes
  only for one that is a fifth faster.
- The direct path is pinged every 2 s, which also keeps the NAT mapping open. A node
  that sends data and hears nothing for 500 ms sends one more ping at once.
- When an answer is overdue (200 ms plus twice the usual round-trip time), the node
  pings the active path, the measured backup and the enabled coordinator relay
  every 200 ms. It tries other addresses of the peer every 500 ms. After 800 ms
  plus twice the round-trip time without any answer the path is down.
- A path that is down is left only for one that has answered in the meantime and
  without a break for 300 ms. If everything stalls, as Wi-Fi sometimes does, all
  paths fail together and nothing changes. Without an alternative, the path is
  declared dead after 12 s.
- After an outage the direct path has to last 5 s before it replaces a working relay.
  This time doubles, up to a minute, if it fails again within five minutes.
  During that time the node probes it every 200 ms. If replies are still missing or
  overdue, it takes up to one more such interval to measure loss before comparing paths again.
- Punching is retried every minute while a peer is reachable only through a relay.

**History.** A node remembers for 10 minutes when the path to each peer changed and why, with
the loss and latency of the path before, and the quality of the path in use every 5 s
or every second while something is wrong. It also samples the old path when loss
makes it switch. This is at most 100 changes and 600 samples for
each peer, only in memory, with names but without keys, addresses or traffic. A change between two
addresses of the direct path does not count. `vlan-ui` draws it, and exports it with numbers
instead of names.

The same ten-minute window keeps up to 100 network rechecks for the whole node
(#34). The optional `rechecks` array contains only `time` and `reason` (`route`,
`link` or `wake`), oldest first, including in the redacted export. No interface
or Wi-Fi names are recorded. Each check must also fall within the last ten
minutes of wall time, even after sleep or a clock adjustment. The timeline
marks each check once per time axis, even if all peers kept their paths.

**Local bookmark and comparison (#33).** In the window or vlan-ui browser
page, open Devices, select one peer and choose Mark now. Set whole seconds
before and after it (1–585 s total, reserving 15 s for polling and confirmation).
Wait for the entire interval to appear in history. The page shows UTC bounds
without assuming that the two clocks agree. In a browser, Download anonymous
JSON creates a file and Choose peer JSON file reads a manually shared file.
Both the browser and the native window support Show text to copy and Paste
peer text. Select and copy the read-only text manually. The paste box opens
only on request. Neither action uses the clipboard API. The native custom
scheme does not use file controls. The full history export is separate.
UTC times and quality patterns may still identify an incident.

One mark lives in page memory for at most ten minutes by both wall and
elapsed time, checked on render and download. Changing selection or membership,
losing status or leaving the page clears it. History has names but no keys,
so a download needs a unique match and matching status polls bracketing the
snapshot. The page keeps at most the latest and last confirmed history, never
a per-peer archive. It rejects snapshots over 15 s old or in the future.
No additional data requests, uploads, clipboard writes or browser storage are
used for marks. The page is served with no-store. Downloaded files remain
under the user's control and do not expire automatically.

The entire v1 JSON object consists of `version` (1), `startUTC` (ISO UTC to
milliseconds), `durationMs`, `markMs`, `initial` (path immediately before the
window or null), `changes` (up to 100 [offsetMs, path] pairs) and `samples`
(up to 600 [offsetMs, RTT rounded to ms or null if unknown, loss in basis
points] triples). Offsets include both boundaries. Paths are direct, relay
or none. Samples are sparse, with no interpolation across gaps. RTT is
bounded to 60 s and loss to 0–10000 basis points. No names, relay labels,
addresses, keys, recheck reasons or user text are included.

Import accepts only the compact v1 serialization in the order above (up to
32 KiB, ignoring surrounding ASCII whitespace). It checks depth before
parsing, validates integer ranges, exact row sizes, UTC and ordering, then
requires an exact re-encoding. It never opens a URL or interprets markup.
One imported series belongs to the live local mark and expires with it.
Clear peer data removes just the comparison. No device identity is in the
file, so the user must choose the correct peer. File times are observations,
not a trusted clock or proof of origin.

Both paths share an adjusted UTC axis. RTT and loss use paired measurement
ticks without connecting lines. Blank spans mean no samples, not zero loss.
The ordered list preserves simultaneous events and shows adjusted UTC even
for disjoint intervals. The original windows remain visible. The manual
shift adds −300 to +300 whole seconds to the imported coordinates only.
There is no automatic synchronization or matching of nearby events.

Expected result by NAT type, which the simulated-network tests check:

| A | B | Path |
| --- | --- | --- |
| Port-restricted cone | Port-restricted cone | direct |
| Full cone | Symmetric | direct, via a peer-reflexive candidate |
| Port-restricted cone | Symmetric | none; needs a relay |
| Symmetric | Symmetric | none; needs a relay |

If both sides have working IPv6 and their firewalls allow punching, the NAT type
does not matter.

## 8. Relaying through other nodes

Implemented in M1:

- A node forwards a packet between two peers if it has a direct path to both. A
  packet therefore crosses at most one other node and cannot loop. The relay sees
  who talks to whom, but only ciphertext.
- Each path has a cost: `rtt + loss * 1 s + (10 ms if relayed)`. Thus 1% loss
  weighs as much as 10 ms. RTT and loss are measured end to end with pings and
  smoothed. These weights are first guesses, to be tuned on real networks.
- A relay normally has to halve the cost and save more than 50 ms. When both
  paths cross a long distance, avoiding loss can be worthwhile even if the
  shared delay is too large to halve. A relay with at most 25% extra RTT and
  at most 2% loss can win by saving 30 ms and five percentage points of loss.
  The longer direct loss estimate must also exceed the relay's by at least
  2.5 percentage points. The relay must have been working before the last
  lost probe and answered since. Each relay is checked before ranking them.
- The direct path normally takes over again once the relay's cost is no longer
  at least 25% lower. If its longer loss estimate still exceeds the relay's by
  two percentage points, the full RTT counts against it until it recovers.
- That average falls slowly, so there is a shortcut for a direct path that is good
  again: after 10 s without loss it is pinged every 200 ms, and 100 answers in a row
  clear its loss. The 10 s double, up to 5 minutes, if it soon has to be left again.
- After a lost or overdue ping, the path in use is pinged every 200 ms for 10 s, at most once a
  minute, to measure the loss soon. Loss counts against the direct path only if it
  goes on while the relay works, since an idle relay did not take part in earlier
  trouble.
- Each tick builds one sorted list of directly reachable members that can relay.
  Each destination resumes just after its last explored key, initially its own.
  A binary search locates the start. Then at most nine entries are checked.
  A membership change does not reset the cursor. Sharing the list keeps relay discovery
  at O(N log N) per tick across N peers.
- With healthy direct UDP and a measured backup below 500 ms RTT, share
  one probe between refresh and exploration when the eligible alternatives
  fit in a minute at 8 s spacing. Rotate every 60 s divided by the number
  of alternatives, capped at 10 s. A successful probe supplies fresh
  backup evidence. If the alternative stays silent for 500 ms, refresh
  the proven path when due.
- Otherwise probe the lowest-cost usable backup every 8 s and explore one
  other member every 60 s divided by the remaining alternatives, at least
  8 s apart. Retry an overdue refresh once while suspect. Without a measured
  backup try one every 2 s. A missing, suspect, closely examined or lossy
  (over 2%) active path allows up to two exploration probes every 500 ms.
  When the active path is down but still within its 12 s lifetime and
  no measured member backup works, raise the batch to eight per 500 ms.
  Initial discovery or sending with no route also allows this batch size
  for 10 s once a minute while there is no measured member backup.
  First attempts can wait as transactions outside the path table for
  up to 3 s (at most 56, one per candidate). Admit authenticated replies
  into free slots or reclaim expired spares. Removal, refusal or recheck cancels pending work.
  Only actual probes contribute loss samples. Existing quality and outage
  proof rules also apply to new discoveries.
- Retain at most eight member paths per destination, including active, spare
  and ordinary pending paths. Replace only spares whose transactions have expired,
  preferring unavailable or unanswered paths, then the least recently probed.
  Protect the active member and warm backup. If all
  slots are busy, resume at the blocked member later. The coordinator has a
  separate slot and schedule. See [measured trade-offs](relay-scaling.md).
- The VPS relays only if `relay` is on in its configuration. It is then treated
  like any other relay. **With it off, two nodes that cannot be punched and share
  no third node that reaches both have no connection at all.** `vlan status` shows
  such a peer with the path `none`.
- Existing direct and relayed paths keep working while the VPS is down. For new ones see
  the end of section 6.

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

## 9. Splitting traffic (maximum flow)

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

## 10. Trust model

- Relays carry only ciphertext they cannot read.
- The VPS **is** trusted to report the right public key for each peer. A
  compromised VPS could introduce a rogue node or swap a key and intercept new
  connections. ZeroTier controllers have the same property.
- Planned fix (M5): an offline network key signs each membership record and
  nodes verify the signature, which removes the need to trust the VPS.
- `Registered` lists all members, each by the first 8 bytes of its key. A node drops
  every peer that is not in the list, ends its WireGuard session, and ignores it from
  then on. Old packets cannot bring a member back: a node accepts `Registered` only
  as the answer to a `Register` of its present run, and no peers before that.
- A node that cannot reach the server keeps the members it knows. Dropping them would
  make the network depend on the VPS. It also
  means that someone who can block a node's way to the server can delay a removal. After
  a restart this lasts for at most 7 days since the server last answered.
- The mailbox cannot read or forge messages. Cloudflare learns the public address of each
  device, when it is online during an outage, how many devices there are, and their public
  keys, but no names, virtual addresses or traffic. Whoever knows the URL, which all
  members do, could fill the mailbox or use up the free quota, but not replace the
  messages of a device: that takes a token derived from its private key.
- Private keys live in files with mode 0600. Windows does not enforce that mode.
  There, installing the service puts the key in a directory that only the system and
  administrators can read, but the original file keeps its permissions.

## 11. Milestones

| | Content | Done when |
| --- | --- | --- |
| M1 | Identity, rendezvous, punching, relay, relaying through any node, route choice by latency and loss, simulated-NAT tests, control socket, `vlan status`, browser-based `vlan-ui` | Tests pass; two real machines behind different NATs report a direct path |
| M2 | TUN on three platforms, `wireguard-go`, address and virtual-prefix route setup, broadcast forwarding | `ping` and `iperf3` work between all platform pairs, direct and through another node |
| M3 | Duplicate sending under loss, relay limits, perhaps several hops | Measured latency and loss between real nodes improve over direct paths alone |
| M4 | systemd, launchd and Windows service (implemented; installed and running on all three), installers, native window and tray icon for `vlan-ui` | Survives reboot, sleep and network change unattended |
| M5 | Signed membership, enrolment without a restart, ACLs, peer names (implemented through the hosts file) | A node can be added without touching the others; revoking works already |
| M6 | Linux without root rights: `userspace`, `vlan nc`, user service (implemented, tested on single machines) | An account without `sudo` on a real server can reach another device with SSH and be reached by it |
| Later | TCP/443 fallback, NAT-PMP, flow splitting, mobile | |

Dependencies: `golang.zx2c4.com/wireguard` and what it needs (`wintun`,
`golang.org/x/crypto`, `x/net`, `x/sys`), and `gvisor.dev/gvisor` (with `google/btree`
and `x/time`). Windows also needs the signed
`wintun.dll`, which is not part of this repository.

## 12. Open questions

1. How many nodes are there, and which are usually online to relay for others?
2. Do any networks block or throttle UDP? If so, the TCP fallback moves up.

## 13. Alternatives considered

Headscale with Tailscale clients, NetBird, Nebula, EasyTier and a self-hosted
ZeroTier controller already solve much of this. They are the better choice if the
only aim is a working network soon. Building our own makes sense for full
control, relaying through every node by measured quality, and a small auditable
code base.
