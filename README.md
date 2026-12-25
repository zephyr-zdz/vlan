# vlan

A self-hosted virtual LAN for your own Linux, Windows and macOS machines. A VPS
introduces the machines to each other and helps them through NAT. Traffic then
goes directly between them, or through another of your machines if the direct path
is missing, lossy or much slower.

> **Status: early.** It works between macOS and Linux, on one LAN and from a
> mobile hotspot through NAT. Relaying has only been tested in simulations, and
> Windows not at all. See [docs/design.md](docs/design.md).

It is a virtual LAN and not a VPN for all traffic: only the virtual network is
routed. The default route and DNS settings stay as they are.

## Programs

| Program | Purpose |
| --- | --- |
| `vlan` | Headless and complete: server, node and command line. Contains no UI code. |
| `vlan-ui` | Optional graphical front end, for macOS and Windows; it also builds on Linux. |

## Build

Go 1.25 or later.

```bash
go build -o bin/ ./cmd/...
```

Cross-compile with `GOOS` and `GOARCH`, for example:

```bash
GOOS=linux GOARCH=amd64 go build -o bin/linux/ ./cmd/vlan
```

```bash
GOOS=windows GOARCH=amd64 go build -o bin/windows/ ./cmd/...
```

## Set up

1. On the VPS and on every machine, create a key. The command prints the public
   key. The private key never leaves the machine.

   ```bash
   vlan keygen -out node.key
   ```

2. On the VPS, copy [examples/server.json](examples/server.json), list the public
   key, name and virtual IP of each machine, open the UDP port (47700 by default) in
   the firewall of the system and of the provider, and start the server:

   ```bash
   vlan server -config server.json
   ```

3. On Windows, download Wintun from [wintun.net](https://www.wintun.net) and put the
   `wintun.dll` for your processor next to `vlan.exe`.

4. On each machine, copy [examples/node.json](examples/node.json), enter the
   address and public key of the server, and start the node. It needs root rights to
   create the network interface; on Windows, use a terminal that runs as
   administrator.

   ```bash
   sudo vlan node -config node.json
   ```

5. Look at the result with `vlan status` or `vlan-ui`, without `sudo`. Then `ping`
   the virtual IP of another machine. Windows blocks incoming pings and connections
   on new networks until its firewall allows them.

Paths in a configuration file are relative to that file. Restart the server after
changing its list of nodes.

### Run in the background

A node in a terminal ends with the terminal or the SSH session. Once it works, stop
it there and install it as a service that starts with the machine:

```bash
sudo vlan service install node -config node.json
```

On the VPS (Linux with systemd 247 or later):

```bash
sudo vlan service install server -config server.json
```

On Windows, use a terminal that runs as administrator, without `sudo`, and keep
`wintun.dll` next to `vlan.exe`. The Windows service has not been tested yet.

The command copies the program, the configuration and the key to places that only
administrators can change. From then on edit the installed configuration, and run
`vlan service restart node` or `server` afterwards. To update the program, run
`install` again with the new one; it replaces the installed configuration with the
given one and keeps the old one as `.bak`.

| | Configuration and key | Log |
| --- | --- | --- |
| Linux | `/etc/vlan` | `journalctl -u vlan` or `-u vlan-server` |
| macOS | `/Library/Application Support/vlan` | `/Library/Logs/vlan/vlan.log` |
| Windows | `C:\Program Files\vlan\config` | `C:\Program Files\vlan\logs\vlan.log` |

`vlan service uninstall node` removes the service and the program and keeps the
configuration and the key. The user who installs a node can run `vlan status` and
`vlan-ui` without administrator rights.

### Options

| File | Field | Meaning |
| --- | --- | --- |
| `server.json` | `relay` | Let the VPS relay traffic as well. Default `false`. |
| `node.json` | `no_relay` | Do not relay for other machines. Default `false`. |
| `node.json` | `no_interface` | Create no network interface and only relay for others. Needs no root rights. Default `false`. |
| `node.json` | `capture_broadcast` | Send broadcasts without a particular destination network to the virtual LAN instead of the physical one. Many games need this. Linux and Windows only. Default `false`. |
| `node.json` | `control_socket` | Socket used by `vlan status` and `vlan-ui`. Default: `/var/run/vlan/control.sock` as root, else in the user's configuration directory. |

If two machines cannot connect directly, no third machine reaches both, and the
VPS does not relay, they have no connection. `vlan status` then shows `none`.

### Broadcast and discovery

UDP broadcasts and multicasts reach all machines in the virtual LAN. Bonjour on
macOS ignores this kind of interface, so `.local` names do not work there; use the
virtual IPs. Avahi on Linux needs `allow-point-to-point=yes`. Section 5 of the
[design](docs/design.md) has the details.

### If something does not work

- **`server  not connected`**: the server does not answer unknown nodes, so a blocked
  port and a wrong key look the same. On the VPS, `tcpdump -ni any udp port 47700`
  shows whether packets arrive. If they do and get no answer, check the system's
  firewall, then compare the keys, then restart the server.
- **`ping` works but programs cannot connect**: the firewall of the other machine
  blocks the virtual interface. With ufw, `sudo ufw allow in on vlan-net` opens it
  for all members of the virtual LAN.

## Test

```bash
go test -race ./...
```

The tests simulate different NAT types, packet loss, slow routes and outages.

## Layout

| Path | Content |
| --- | --- |
| `cmd/vlan`, `cmd/vlan-ui` | The two programs |
| `internal/wire` | Identities, encryption and messages |
| `internal/coord` | Server |
| `internal/node` | Node: punching, relaying and route selection |
| `internal/tunnel` | WireGuard and broadcast forwarding |
| `internal/netif` | Virtual network interface on each platform |
| `internal/control` | Local control socket |
| `internal/service` | Installation as a service of systemd, launchd or Windows |
| `internal/flow` | Splitting traffic over several paths; not in use yet |
| `internal/simnet` | Simulated network for the tests |
