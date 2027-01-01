# vlan

A self-hosted virtual LAN for your own Linux, Windows and macOS machines. A VPS
introduces the machines to each other and helps them through NAT. Traffic then
goes directly between them, or through another of your machines if the direct path
is missing, lossy or much slower.

> **Status: early.** It works between macOS and Linux, on one LAN, from a
> mobile hotspot through NAT, and through a relay. Windows has run on one machine, whose shares appear in Finder. See
> [docs/design.md](docs/design.md), and
> [docs/zerotier-comparison.md](docs/zerotier-comparison.md) for what is missing
> compared with ZeroTier.

It is a virtual LAN and not a VPN for all traffic: only the virtual network is
routed. The default route and DNS settings stay as they are.

## Programs

| Program | Purpose |
| --- | --- |
| `vlan` | Headless and complete: server, node and command line. Contains no UI code. |
| `vlan-ui` | Optional graphical front end, for macOS and Windows, where the installers and updates include it; it also builds on Linux. |
| `VLAN.app` | The same front end in a window of its own, for macOS. [Homebrew](#with-homebrew) installs it from the version after v0.9.0 on. You can also [build it](#the-app-for-macos). |

An already authorized Linux setup can opt in to [named unicast Wake-on-LAN](docs/wake-helper.md). It is off by default and has only been tested in simulation.

## Build

Go 1.27 or later.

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

### The app for macOS

`VLAN.app` needs Go 1.27.3 or later and is built with [MyGo](https://github.com/egoist/mygo).
On a Mac:

```bash
cd desktop
go tool mygo build -platform darwin/universal -version "$(git describe --tags)"
```

The app and a disk image are then in `desktop/build/darwin-universal/`. They are signed ad hoc.
That is enough for the Mac that built them, and for Homebrew, whose downloads macOS does not
check. A copy that comes through a browser does not open on other Macs until it is signed with
a Developer ID and notarized.

## Set up

Each command prints the next steps, with the keys already filled in.

1. **On the VPS** (Linux with systemd 247 or later), create the configuration and
   start the server:

   ```bash
   vlan init server
   ```

   ```bash
   sudo vlan service install server
   ```

   Open UDP port 47700 in the firewall of the system and of the provider.

2. **On each device**, create its configuration with the key and the address of the
   server:

   ```bash
   vlan init node SERVER-KEY@vps.example.com
   ```

   The private key never leaves the device.

3. **On the VPS**, let the device in. It gets the next free IP address:

   ```bash
   sudo vlan member add laptop PUBLIC-KEY
   ```

4. **On the device**, start the node:

   ```bash
   sudo vlan service install node
   ```

   On Windows, use a terminal that runs as administrator, without `sudo`. First
   download Wintun from [wintun.net](https://www.wintun.net) and put the `wintun.dll`
   for your processor next to `vlan.exe`. The installer below does that by itself.

To try a node without installing it, run `sudo vlan node` in the directory of
`node.json`. It ends with the terminal or the SSH session.

Before accepting incoming connections, check [Firewalls](#firewalls) on the receiving
device. The server's UDP port above is separate from any service on a member.

### Private relay on Linux

A spare NAS or VPS can [relay for approved members](docs/private-relay.md)
without root or a TUN device. In a fresh private directory, run
`vlan init node -relay-only SERVER-KEY@vps.example.com`. Have the coordinator
operator verify and add the printed public key before running `vlan node`.
The guide includes a pinned user service and a local forwarding test.

On a running node with a [configured relay budget](docs/relay-allowance.md),
the node owner can run `vlan relay pause 30m` and `vlan relay resume`.
The node can still use other relays. Check `vlan status` for the result.

### On Linux without root rights

With an account but no `sudo`, for example on a shared server, a node can do without a network
interface. This needs a version after v0.10.0. So far it was only tested automatically, with
both nodes on one machine. If the machine belongs to someone else, check first that you may do
this: it makes the machine reachable from your other devices.

Get the program, here for a PC, and create the configuration. Let the device in on the
VPS as usual:

```bash
curl -fLo vlan https://github.com/zephyr-zdz/vlan-releases/releases/latest/download/vlan-linux-amd64 && chmod +x vlan
```

```bash
./vlan init node SERVER-KEY@vps.example.com -userspace
```

```bash
./vlan service install node -user
```

This puts the program in `~/.local/bin` and the rest in `~/.config/vlan`. With user systemd,
the installer tries to keep the node running without a login and reports if this fails.

If the installer cannot reach user systemd, it starts a built-in supervisor. This needs
a machine ID in `/etc/machine-id` to keep a second computer sharing your home directory
from starting the same node. The supervisor detaches from the terminal and restarts
the node five seconds after it exits. Some hosts still
stop all user processes at logout. To start at boot on a host that allows `crontab`
and supports `@reboot`, add `-reboot` to the install command. This is optional.

If an earlier install failed with a D-Bus error, stop any manually started node first.
Use the new binary with the existing configuration to keep the registered identity:

```bash
./vlan service install node -user -config "$HOME/.config/vlan/node.json"
```

Use `vlan status`, `vlan logs -f`, `vlan service restart node` and `vlan update` without
`sudo`. The supervisor keeps the current log and one older file in `~/.config/vlan`.
`vlan service uninstall node` stops it and removes its managed cron entry, if any.
The configuration and key remain.

**To other devices**, connections go through `vlan nc DEVICE PORT`. For SSH, add this to
`~/.ssh/config`, and then use names such as `lab-pc.vlan`:

```text
Host *.vlan
    ProxyCommand vlan nc %h %p
```

**From other devices**, only the ports in [`services`](#list-your-own-services) can be reached,
over TCP. To allow SSH, add this to `~/.config/vlan/node.json` and run
`vlan service restart node`:

```json
"services": [{"name": "SSH", "port": 22, "protocol": "tcp"}],
```

- Every member of the virtual LAN can then connect to these ports. The firewall of the machine
  does not see where such connections come from.
- To the service they seem to come from 127.0.0.1. Do not list one that trusts this machine
  without a password. `vlan logs` shows which device connected.
- If the service does not run, another user of the machine could take its port. SSH warns
  about that, plain HTTP does not.
- UDP, broadcasts, most games, `ping` to other devices and names in other programs do not
  work.

## Install with one command

On macOS and Linux, as an alternative to building it. This updates `vlan` on a device
that is set up already, and keeps its key and configuration:

```bash
curl -fsSL https://github.com/zephyr-zdz/vlan-releases/releases/latest/download/install.sh | sh
```

A new device needs the key and the address of the server as well. The installer then
creates the key of the device, installs the node, and prints the command that lets the
device in on the VPS:

```bash
curl -fsSL https://github.com/zephyr-zdz/vlan-releases/releases/latest/download/install.sh | sh -s -- SERVER-KEY@vps.example.com
```

On a fresh Linux node, root and users with permission to run the installer
through `sudo` get a system service. The installer checks permission for
the downloaded command and may ask for a password. If `sudo` is missing
or denies permission, the same command installs a
[userspace node](#on-linux-without-root-rights) under your account.
Use `vlan nc DEVICE PORT` to connect. Without user systemd, the built-in
supervisor needs `/etc/machine-id` and logout policies may stop the node.

If the command check fails silently, the installer checks the sudo policy
without another prompt. If listing the policy succeeds, it checks the
command again. A second silent refusal selects the userspace node.
A canceled password prompt, an inconclusive permission check or a failed
install stops the script. It keeps existing services in their original
scope. If both user and system services exist, use `vlan update` and
`sudo vlan update` separately. On the VPS it can update an existing server.
Creating a new server still requires `vlan init server`.

Updates skip uninstalled services even when their files remain. To restore a saved
configuration and key, use the new device command with `restore-node` in place of
`SERVER-KEY@vps.example.com`. On Linux, `restore-server` restores just the server.
The Windows installer below also accepts `restore-node`.

On Windows, use a PowerShell that runs as administrator. The first command updates, the
second one sets up a new device. This has been tried on one machine so far.

```powershell
irm https://github.com/zephyr-zdz/vlan-releases/releases/latest/download/install.ps1 | iex
```

```powershell
& ([scriptblock]::Create((irm https://github.com/zephyr-zdz/vlan-releases/releases/latest/download/install.ps1))) SERVER-KEY@vps.example.com
```

It also downloads the driver of the virtual interface from
[wintun.net](https://www.wintun.net) and adds `vlan` to the search path. Windows may block
incoming pings and connections on new networks; see [Firewalls](#firewalls).

WSL reaches the virtual LAN through Windows, names included, so it needs no node of its
own. This was tried with one ping. Hosting a service in WSL needs a separate check
of the Windows listener and forwarding path below.

Both installers allow up to 2 minutes for the checksum list and 15 minutes for
each program or driver archive. Each limit includes up to four attempts, with
2 seconds between retries. Windows retries the download if a read stalls for
30 seconds. On macOS and Linux, the installer retries if the transfer stays
below 1,000 bytes per second for 30 seconds. If a download fails or its checksum is wrong, the
installer stops before installing the service.

### With Homebrew

On macOS, or on Linux with Homebrew:

```bash
brew install zephyr-zdz/tap/vlan
```

Homebrew installs the published programs. Follow [Set up](#set-up) to join a network.
The service runs a separate, administrator-owned copy. After upgrading Homebrew's
copy, update the service too. This briefly interrupts connections.

On Linux, `sudo` may skip Homebrew's directory or find the service copy first.
Use the Homebrew path for the initial installation after `vlan init node`:

```bash
sudo "$(brew --prefix vlan)/bin/vlan" service install node
```

For subsequent updates on Linux, run:

```bash
brew upgrade vlan && sudo "$(brew --prefix vlan)/bin/vlan" update
```

On macOS, update both copies with:

```bash
brew upgrade vlan && sudo vlan update
```

`vlan status`, `vlan-ui` and `VLAN.app` say so if the service is older than they are. Up to
v0.9.0, `sudo vlan update` always downloads the version that was published last.

On macOS, a link brings `VLAN.app` among the applications. It stays valid after updates, but
Spotlight may not find it:

```bash
ln -s "$(brew --prefix vlan)/VLAN.app" /Applications/
```

### Publish a version

The programs are in a repository of their own, `zephyr-zdz/vlan-releases`, from which the
installers and updates load them. To publish a version, commit it and give the commit a
tag, which becomes the version of the programs. Then build the files and create a release
from them. This needs a Mac and, for `VLAN.app`, Go 1.27.3 or later:

```bash
git tag VERSION
```

```bash
scripts/publish.sh https://github.com/zephyr-zdz/vlan-releases/releases/latest/download
```

```bash
gh release create VERSION --repo zephyr-zdz/vlan-releases dist/*
```

Then write the new formula into a checkout of the repository `zephyr-zdz/homebrew-tap`,
and commit and push it there:

```bash
scripts/formula.sh VERSION > ../homebrew-tap/Formula/vlan.rb
```

`scripts/publish.sh` signs the list of the files with the key in `release.key`, which git
ignores, and `vlan update` accepts nothing else, from version 0.9.0 on. The updater also
checks the selected programs' Go build metadata, including platform,
command and release version. It skips a CLI downgrade by commit time or
known release number. A valid signature cannot establish which release
is newest.

**Before first install**, obtain the source and check its trust set through
an independent trusted channel. Stage a complete release in a private
directory, obtain the expected version independently and follow the
[offline bundle check](docs/release-bundle.md) before running downloaded
code. Keep the verified bytes unchanged. Running the mutable installer URL
again can download different bytes. Neither the bootstrap installers nor
Homebrew establish this initial trust for you.

For a subset, the following command verifies the signed list and checks
the files present. It does not require a complete release or check build
identity.

```bash
go run ./scripts/sign verify DIRECTORY
```

For programs of your own, empty `internal/release/keys.txt` and create a key. Keep a copy of
it. A second one on a disk elsewhere can replace the first if that is lost or stolen:

```bash
go run ./scripts/sign keygen main release.key
```

```bash
go run ./scripts/sign keygen backup /Volumes/DISK/backup.key
```

## Everyday commands

| Command | Purpose |
| --- | --- |
| `vlan status` | Show the connections, the public addresses and the versions of all devices. `-w` keeps updating, `-v` adds systems, regions, addresses, services and keys, `-json` is for scripts. |
| `vlan doctor --offline-readiness` | Check local evidence for restarting without the VPS. Add `-json` for scripts. |
| `vlan doctor DEVICE` | Find out why a device cannot be reached, and what to do next. `-tcp PORT` also tries one of its services, `-json` is for scripts. |
| `vlan netcheck` | Show how this device is connected to the internet: public addresses, kind of NAT, UPnP and country. It asks servers of Cloudflare. |
| `vlan nc DEVICE PORT` | Connect to a TCP port of a device, for programs such as SSH on a node [without root rights](#on-linux-without-root-rights). |
| `vlan logs` | Show the log of the service. `-f` keeps following it. |
| `sudo vlan member status` | See which members reported applying the running list. Add `-json` for scripts. |
| `vlan member list`, `add`, `remove` | Manage the devices, on the VPS. Changes reach everyone within seconds. |
| `sudo vlan member rename OLD NEW` | Rename a device on the VPS. Its key, IP and connections stay the same. |
| `sudo vlan update` | Install the version that was published last. `-check` only looks for one. With [Homebrew](#with-homebrew), it installs the version from there instead. Not for programs that you have built yourself. |
| `vlan service restart` | Read a configuration that you have edited. |
| `vlan help COMMAND` | Explain a command. |
| `vlan-ui` | Show the connections in the browser, in English or Chinese, with their changes in the last 10 minutes and the [services](#list-your-own-services) of the devices. There are three views: a list with the details of one device, a line for each device, and a table. |

`vlan status` and `vlan-ui` work without `sudo` for the user who installed the node.

On Linux and macOS, updating or reinstalling an existing system node keeps
the original control socket reader, even if another administrator runs the
command. A root-only installation stays root-only. This also applies when
resuming an update. The installer checks the managed unit or plist and
leaves it in place. If it cannot recognize the file, check its ownership,
permissions and local edits before retrying. A local `vlan.service.d`
directory beside the unit also prevents installation. This check covers the
managed definition, not the effective settings of external service overrides.
On a machine with both roles, an older updater or the shell installer may
already have updated the server before the node check runs.

To deliberately change the reader, uninstall the node service first, then
restore the saved node as the intended installer. This interrupts service.
Older installers, including an old program used for rollback, may instead
assign access to the person running them.

`vlan service restart [node|server]` checks the installed copy of `node.json` or
`server.json` and its key before stopping the service. If the file is missing,
restore the installed copy and retry. If validation fails, check the contents
and read permissions. A Linux user node still needs `userspace` or `no_interface`.
A successful check cannot guarantee that the service will start.

`vlan doctor` checks one thing after the other, from the node on this machine to the
service on the other one: whether the list of devices is current, where the name leads,
which interface the system uses, and the path. It only reads, and connects to the other
device only with `-tcp`. It ends with status 1 if something failed.

`sudo vlan update` can be repeated if it was interrupted. It then finishes the services that
still run the old version, even if the program is new already. Until all of them run, it
keeps the program from before as `vlan-previous`, beside the installed one.

A device tells its version and region from v0.7.0 on; older ones appear as `< v0.7.0`. It
learns its region only if there is a mailbox (see "If the VPS is down"): the host of that,
which is behind Cloudflare, says from which country the device seems to come.

A removed device cannot join again, and the others drop it as soon as they hear from
the server. That takes seconds, or until a device is online again. This needs the
current version on the VPS and on the devices; an older one keeps accepting a removed
device until its node restarts.

### Check a removal on the VPS

Run `sudo vlan member status` on the server. Match slots starting at 1 to
the device order **loaded at server start**. Use the order in `vlan member list`
only if the saved list has not changed since then. Reordering can change
slots without changing the revision. The revision compares membership for
equality and cannot tell which list is newer.

- **applied** means the device recently reported applying the compact list
  and removals. **pending** means it registered but lacks a fresh confirmation.
- **offline** means no registration in the last 80 seconds, including after
  server restart. An offline device may still trust a removed device.
- **unsupported** means the registration offered no receipt capability
  (`no_capability`, including older clients) or the list or check exceeded
  the packet budget (`packet_limit`).

Last confirmation is the server's UTC time for this revision since startup.
It can be historical. A `checked` report also checks the bindings the node
reported retaining. A `compact` report only covers the list. Neither proves
every full key or continuing enforcement. Restart clears all reports.

For a foreground server, run `vlan member status -config server.json` as
the same user with the same configuration path. Linux supports both modes.
On macOS use a short, private directory (mode 0700) for the foreground
configuration. Use a path without symlinks, such as `/private/tmp` instead
of `/tmp` for a parent directory. Windows has no local server status transport. A stopped,
older or inaccessible server gives a nonzero exit and, with `-json`,
`{"error":"unavailable"}`. The command never falls back to saved data.

### Names of the devices

A device named `lab-pc` can be reached as `lab-pc` and `lab-pc.vlan` instead of its IP:

```bash
ssh USER@lab-pc
```

The node adds these names to the hosts file of the system while it runs, in lines that
end with `# added by vlan`. It leaves all other lines alone. The short name is left out
if the file already has it or if it is the name of the machine itself. The long one is only
left out if the file has another entry for it. `vlan status` and `vlan-ui` then say which
name or address to use instead. Two devices cannot have names that differ only in case.
Names may only have the letters a to z, digits and hyphens. The commands
that `vlan` prints for adding a device suggest the name that the system has.

With `no_hosts` in `node.json` the node does not touch the file. If an editor replaces
the file on Linux, the service can only change it again after `sudo vlan service restart`.

### Files of the service

Installing copies the program, the configuration and the key to places that only
administrators can change. From then on edit the installed configuration. To update
the program, run `vlan service install` again with the new one; it replaces the
installed configuration with the given one and keeps the old one as `.bak`.

| | Configuration and key | Log |
| --- | --- | --- |
| Linux | `/etc/vlan` | systemd journal |
| Linux, with `-user` | `~/.config/vlan` | systemd journal |
| macOS | `/Library/Application Support/vlan` | `/Library/Logs/vlan/vlan.log` |
| Windows | `C:\Program Files\vlan\config` | `C:\Program Files\vlan\logs\vlan.log` |

`vlan service uninstall` removes the service and the program and keeps the
configuration, the key and what the device remembers (on Linux in `/var/lib/vlan`).
Uninstalling has not been tested on Windows yet.

### Options

Use each field once per JSON object, including inside individual members
and services. For example, remove either `relay` or `Relay` and keep the
intended value under `relay`. VLAN rejects duplicate fields to prevent a
service installation or configuration rewrite from changing the policy.

| File | Field | Meaning |
| --- | --- | --- |
| `server.json` | `relay` | Let the VPS relay traffic as well. Default `false`. |
| `server.json` | `mailbox` | URL of a mailbox that the devices use while the VPS is down; see [below](#if-the-vps-is-down). Default: none. |
| `node.json` | `no_relay` | Do not relay for other machines. Default `false`. |
| `node.json` | `relay_budget` | Optional [hourly relay budget](docs/relay-allowance.md). Set `network` and `bytes_per_utc_hour`, then run `vlan relay init` once. Omit for unlimited transit. |
| `node.json` | `no_interface` | Create no network interface and only [relay for others](docs/private-relay.md). Needs no root rights. Default `false`. |
| `node.json` | `mtu` | Virtual IPv4 packet size in bytes, 576–1420. Default 1280. Applies to the interface and to userspace. Omit on a relay-only node. |
| `node.json` | `userspace` | Do without a network interface and root rights; see [above](#on-linux-without-root-rights). `services` then decides what others can reach. Default `false`. |
| `node.json` | `capture_broadcast` | Send broadcasts without a particular destination network to the virtual LAN instead of the physical one. Many games need this. Linux and Windows only. Default `false`. |
| `node.json` | `network_category` | `private` or `public`: what Windows takes the virtual LAN for; see [Firewalls](#firewalls). Windows only. Default: Windows decides, normally `public`. |
| `node.json` | `no_hosts` | Do not add the names of the devices to the hosts file. Default `false`. |
| `node.json` | `no_discovery` | Disable automatic announcements and local Bonjour display. **Explicit `services` are still advertised**, and peer listings still arrive. Default `false`. |
| `node.json` | `services` | Services that the other devices list; see [below](#list-your-own-services). Default: none. |
| `node.json` | `no_upnp` | Disable all automatic router mappings. Default `false`. |
| `node.json` | `router_protocols` | Ordered mapping choices. Default `["upnp"]`. An empty array disables mapping. |
| `node.json` | `allow_bypass` | Allow sending outside the system VPN or proxy, exposing your physical public IP; see [below](#with-a-vpn-or-proxy). macOS only. Default `false`. |
| `node.json` | `control_socket` | Socket used by `vlan status` and `vlan-ui`. Default: `/var/run/vlan/control.sock` as root, else `vlan/control.sock` in `$XDG_RUNTIME_DIR` on Linux or in the user's configuration directory. |

By default the node asks UPnP for one UDP port leading to its socket.
It requests an hour and tries to remove the mapping on shutdown.
Set `"no_upnp": true` to disable **all** automatic mappings, including PCP
and NAT-PMP. A nonempty protocol list conflicts with this opt-out.

For example, use `"router_protocols": ["pcp", "nat-pmp"]` on Linux to try
PCP first. Reverse the order or list either one alone. Use exact lowercase
names once each. UPnP must stand alone because its writes have different
ownership rules. The same choice is available to `vlan init node` (saved)
and `vlan node` (this run only) with `-router-protocols pcp,nat-pmp`,
`-router-protocols upnp` or `-router-protocols off`. A run may disable
mapping but cannot replace an explicit configuration with other protocols.

PCP and NAT-PMP require a unique private IPv4 gateway and a matching
physical Linux interface. If those checks fail the node continues without
a mapping. It renews the working protocol and waits out a possible lease
before switching. A lost write can delay fallback for an hour. The node
leaves these mappings to expire. A restart loses the in-memory record,
so avoid overlapping instances and wait for old leases before switching.

`vlan status` and `vlan netcheck` include a `mapping` snapshot in their
`-json` output. Add `-mapping-only` to either command for a local read
without addresses, keys, router queries or internet checks. Use `-socket FILE`
for a custom control socket. The state is `unknown` for an older or absent
node, `disabled`, `no_lease` or `candidate`. A candidate includes the protocol
and UTC expiry. The UPnP expiry is an estimate from the requested lifetime.
A mapping does not prove that peers can connect. Direct and relay paths
remain independent. Full netcheck still runs its usual network diagnostics.

If two machines cannot connect directly, no third machine reaches both, and the
VPS does not relay, they have no connection. `vlan status` then shows
`unreachable`.

### With a VPN or proxy

Programs like Shadowrocket, Clash, Surge and many VPNs can take all traffic of a machine. Direct
connections then often fail. The default follows system routing, including after an upgrade.
On macOS only, setting `"allow_bypass": true` and restarting the node lets peers and the VPS
see the physical public IP. The legacy option `no_bypass: true` always blocks this, and
`no_bypass: false` alone never enables it. After opt-in the node detects a VPN within 5 seconds and sends its own
packets past them, through the Wi-Fi or cable. Everything else goes on through the VPN or proxy.
`vlan status` shows it:

```text
Proxy:      utun7 takes all traffic; vlan goes past it through en0
```

- VLAN.app and vlan-ui show the effective route. `vlan netcheck` uses the system route
  unless the running node confirms the same active physical route and explicit consent.
  Cloudflare sees the public address of the route used. A notice goes to stderr before probes.
- If nobody answers that way, the node uses the VPN or proxy again and tries once more after 10
  minutes. That can take up to 40 seconds, and helps in networks that only let the VPN through.
- Only programs that show up as a network interface are noticed.
- If `vlan doctor` says that the system sends packets from an address like `198.18.0.1`, the
  proxy also takes the traffic to your devices, whatever `allow_bypass` says. Tell it to leave
  out the virtual network. In Shadowrocket on macOS, open Settings > Tunnel (设置 > 隧道), turn off
  both Enforce Routes (强制路由) and Include All Networks (包括所有网络), and connect it again.
- This needs a version after v0.11.0. On Linux and Windows, or with an older version, tell the
  VPN or proxy to connect directly to the VPS and to the public addresses of your devices.

### If the VPS is down

Existing connections go on. A device that restarts uses what it remembers: its address,
the other devices and where they were. Devices that are connected already help it to find
the others. This needs no setting. What a device remembers is at most 7 days old. Until it
reaches the VPS again, it also goes on trusting a device that you removed in this time.

Before travelling, run `vlan doctor --offline-readiness`. The check only
reads the local control socket and the node's saved file. It does not
register, save, resolve names, probe peers, use STUN or contact a mailbox.
Use `-socket FILE` for another local node. Omit DEVICE and `-tcp`.

On a laptop, use `vlan doctor --offline-readiness -peer NAS` to check the
exact, case-sensitive peer name in each list independently. This also
works with `-config FILE` and `-json`. Read the **Snapshot** result for a
restart. The `selected_peer` field reports `remembered` for a recorded
endpoint, `no_endpoint` for a listed peer without one, `not_listed` for
no match and `unknown` when selection is unavailable. Check the snapshot
state too. Even an expired file can contain an endpoint. The selector
replaces the alias lists and the report never echoes the name. The name
is a local command argument and may appear in shell history or process
listings. Do not enter a secret.

- **Memory** distinguishes membership confirmed since startup from a
  restored copy or an unconfirmed node. Confirmation can outlast a live
  connection. **Snapshot** describes the file actually readable now.
  A successful registration can be newer than the last save. An unchanged
  roster normally refreshes its saved timestamp only once an hour.
- Both sections use the server confirmation time recorded by the node,
  never the file modification time. JSON includes `confirmed_at` in UTC
  when known, `age_seconds` and `remaining_seconds` in whole seconds.
  Remaining time describes the seven-day restart window only. At exactly
  seven days (`boundary`) no time remains. A future timestamp indicates
  clock skew. Check the clock and refresh before travelling.
- `compatible` means the file passed local time, identity, network and
  membership checks. A mailbox marked `configured` has not been tested.
  Each list numbers peers independently as `device-1`, `device-2`, etc.,
  in name order like the local status roster. Do not match positions across lists.
  Use `-peer` instead. A remembered endpoint is only a candidate.
- For a missing, stale or inconsistent file, reconnect to the VPS, check
  state directory permissions and recheck after the next save. A report
  cannot predict access on a different network or detect unseen revocations.

With an older or stopped daemon, use
`vlan doctor --offline-readiness -config FILE` with a local node JSON file
and permission to read its cache. This skips the socket. The cache is
beside the configuration (for example, `node.state.json`) unless
`STATE_DIRECTORY` points to the service state directory. Match the
service environment, typically `/var/lib/vlan` for systemd system nodes.
This checks the configured server key without opening the private key.
`unverified_node` means the node identity cannot be independently checked.
An absent live roster or legacy membership list also limits verification.
Use regular local files up to 2 MiB. A successful command means a report
was produced. Check both states and the suggested action.

Remembered endpoints may not help if a device comes back with another public address and reaches none of
the others. For this case you can set up a mailbox, a small program that runs for free at
Cloudflare. It only sees encrypted messages, but Cloudflare learns the public addresses of
your devices and when they are online. With
[Wrangler](https://developers.cloudflare.com/workers/wrangler/) and a Cloudflare account,
first choose a secret that will be a part of the address:

```bash
openssl rand -hex 24
```

Then deploy the Worker from the directory `worker/`. It only gets the hash of the secret.
Leave out `--domain` to use a free `workers.dev` address instead of a domain that you have
at Cloudflare:

```bash
npx wrangler deploy --domain mailbox.example.com --var SECRET_SHA256:$(printf %s SECRET | openssl sha256 -r | cut -c1-64)
```

At last add the address with the secret to `/etc/vlan/server.json` on the VPS. Update the
server before, because versions up to 0.5.0 reject the setting, and restart it afterwards
with `sudo vlan service restart server`. The devices learn the address from the server:

```json
"mailbox": "https://mailbox.example.com/SECRET",
```

The free quota of 100,000 requests per day is for all Workers of an account together. During
an outage the devices use less than half of it.

### Broadcast and discovery

On a Mac, the file shares of the other devices appear in Finder under "Network", and
their screen sharing and SSH in programs that look for these with Bonjour. This needs
no setting. The devices tell each other which of these three services run on them, and
the Mac keeps the result to itself: nothing goes to the physical network. A service
appears even if a firewall on its device blocks it. `vlan status -v` lists the services
on every system.

`"no_discovery": true` stops automatic announcements from this device and stops
publishing peer services to Bonjour on this Mac. The node still receives other
devices’ announcements. Peer services can still appear in `vlan status -v` and
`vlan-ui`. In [userspace](#on-linux-without-root-rights), automatic announcements
cover only known ports listed in `services`.

**To stop all VLAN service announcements from this device**, set `no_discovery`
to `true`, remove `services` or set it to `[]`, and restart the node. Otherwise
every member still sees your explicit list. In userspace, clearing the list also
stops forwarding incoming connections. With a virtual interface, hiding a service
does not block access to it. Use the firewall to restrict connections.

UDP broadcasts and multicasts reach all machines in the virtual LAN. Bonjour on
macOS ignores this kind of interface, so what the devices themselves announce, such as
printers and AirPlay, does not appear, and their own `.local` names do not work; use
the names above. Avahi on Linux needs `allow-point-to-point=yes`. Section 5 of the
[design](docs/design.md) has the details.

For a printer or NAS that cannot run VLAN, a trusted device can provide a
[restricted TCP gateway](docs/service-gateway.md) to one private service.
It needs explicit approval on both the server and the gateway. Listing a
service grants no gateway access.

### List your own services

A device can tell the others about services that run on it, such as a photo gallery or a
game server. Add them to `node.json` on that device, and restart the node with
`sudo vlan service restart node`:

```json
"services": [
  {"name": "Photos", "port": 8080, "protocol": "https"},
  {"name": "Minecraft", "port": 25565, "protocol": "tcp"}
],
```

`vlan-ui` lists them with their addresses, with a link for `http` and `https`, and so does
`vlan status -v`. In `vlan-ui`, each device also has buttons for its file shares, its screen
and SSH if it offers them. The protocol can also be `udp`. A device can have 8 of them, and a name can
have 40 bytes. Every member sees the list, but the server does not. It is only
what you wrote down: nobody checks whether a service runs, and it opens no firewall. Only with
`userspace` it also decides which ports the others can reach. The
services of a device disappear while it cannot be reached.

This needs a version after 0.7.1 on both devices. Versions up to 0.7.1 do not start with
`services` in `node.json`, so remove it before you go back to one.

### Firewalls

On the **receiving device**, use `vlan status` and check the interface and addresses
before copying anything. Here the virtual interface is `vlan-net`, this device is
`10.77.0.12` and just one other member, `10.77.0.34`, needs access. Replace all
three throughout. Save the exact values for removal. Never substitute Wi-Fi, Ethernet
or the physical LAN subnet. Recheck rules when membership or addresses change.

Choose only what you need. Ping (IPv4 echo request) is optional even for SSH
(TCP 22). For a game, use its actual protocol and port, e.g. UDP instead of TCP.
Update the UFW deletion too and use a fresh Windows name for creation and removal.
Check that the service listens on the virtual IP. Keep
authentication and TLS certificate checks where applicable. A firewall rule
does not start a service or authenticate a member. In [userspace](#on-linux-without-root-rights)
there is no such interface and these rules cannot restrict forwarded services by peer.

These are examples, not tested on live firewalls. Check existing policy first.
A narrow allow does not cancel a broader one. Keep the firewall on.

**Windows host.** In administrator PowerShell, verify the adapter and look for
existing rules. The two names below are new identifiers for these examples.
A missing name can report no match. If either is taken, choose fresh names
throughout. Leave built-in groups such as File and Printer Sharing alone.

```powershell
Get-NetIPAddress -InterfaceAlias vlan-net -AddressFamily IPv4
Get-NetFirewallRule -Name VLAN-Peer-Echo,VLAN-Peer-SSH -PolicyStore ActiveStore
Get-NetFirewallRule -PolicyStore ActiveStore -Direction Inbound -Enabled True -Action Allow
```

These rules apply whether Windows takes the virtual LAN for a private or a public
network. It normally takes it for public and blocks more. To change that, add
`"network_category": "private"` to `node.json` and run `vlan service restart node` as
administrator. It takes effect some seconds after the node connects. Every rule for
private networks then applies to **all members** that reach this device, such as those
for file sharing and for programs that you once allowed on private networks. Prefer
single rules if not all members are your own devices. Windows may remember the category,
so set `public` to go back instead of removing the field. This needs a version after
0.13.1. Older versions do not start with the field. If it does not work, for example
because of a group policy, the log of the node says so.

Add only the rule you need.

```powershell
New-NetFirewallRule -Name VLAN-Peer-Echo -DisplayName VLAN-Peer-Echo -Direction Inbound -InterfaceAlias vlan-net -LocalAddress 10.77.0.12 -RemoteAddress 10.77.0.34 -Protocol ICMPv4 -IcmpType 8 -Action Allow
```

```powershell
New-NetFirewallRule -Name VLAN-Peer-SSH -DisplayName VLAN-Peer-SSH -Direction Inbound -InterfaceAlias vlan-net -LocalAddress 10.77.0.12 -RemoteAddress 10.77.0.34 -Protocol TCP -LocalPort 22 -Action Allow
```

Inspect the rule and its filters. For ping, substitute `VLAN-Peer-Echo`.

```powershell
Get-NetFirewallRule -Name VLAN-Peer-SSH -PolicyStore ActiveStore
Get-NetFirewallRule -Name VLAN-Peer-SSH -PolicyStore ActiveStore | Get-NetFirewallInterfaceFilter
Get-NetFirewallRule -Name VLAN-Peer-SSH -PolicyStore ActiveStore | Get-NetFirewallAddressFilter
Get-NetFirewallRule -Name VLAN-Peer-SSH -PolicyStore ActiveStore | Get-NetFirewallPortFilter
```

Remove only the rule you created, by exact name.

```powershell
Remove-NetFirewallRule -Name VLAN-Peer-Echo
```

```powershell
Remove-NetFirewallRule -Name VLAN-Peer-SSH
```

**WSL.** With WSL behind NAT, check the Windows TCP listener and forwarding
separately (`netsh interface portproxy show all` for portproxy). Bind the Windows
listener only to the virtual IP. If Windows TCP 2222 forwards to WSL TCP 22,
use **2222** in the Windows rule. Check the guest listener and guest firewall
separately. The guest may see the proxy as the source. Removing a firewall rule
does not remove forwarding. Portproxy does not forward UDP.

**Linux with UFW.** Have the administrator check that UFW is active and inspect
both user rules and the underlying policy. Check IPv6 separately, including
`(v6)` entries. These literal IPv4 addresses do not restrict IPv6.

```bash
ip -4 addr show dev vlan-net
sudo ufw status numbered
sudo ufw show raw
```

For **ping**, check for an existing echo-request accept in `ufw-before-input`.
It may already allow all peers before user rules run. There is no need to open
a TCP or UDP port for ping. If local policy needs a new exception, this is the
IPv4 rule for an administrator to review in the `*filter` section of
`/etc/ufw/before.rules`, before any matching drop and before `COMMIT`.
It is file content, not a shell command.

```text
-A ufw-before-input -i vlan-net -s 10.77.0.34 -d 10.77.0.12 -p icmp --icmp-type echo-request -j ACCEPT
```

Keep a backup and console access before editing. Do not append this to a broad
accept expecting it to narrow access, or change unrelated ICMP or IPv6 rules.
After review, apply with `sudo ufw reload` and check `sudo ufw show raw`.
To undo, remove just the line added above, reload and inspect again.

For **SSH**, check for duplicates first, then add this rule and inspect it.

```bash
sudo ufw allow in on vlan-net from 10.77.0.34 to 10.77.0.12 port 22 proto tcp
sudo ufw status numbered
```

Undo the same rule without relying on a changing rule number.

```bash
sudo ufw delete allow in on vlan-net from 10.77.0.34 to 10.77.0.12 port 22 proto tcp
```

**Check the result.** From the intended member try `vlan doctor DEVICE -tcp 22`
and SSH. Test ping separately if allowed. With permission, check that an unrelated
listening service stays blocked and another member cannot connect to the chosen
port. Repeat after removal. A closed port alone does not prove filtering.

**Optional wider access.** Use the virtual CIDR as source only if every member
needs that service. The older interface-wide examples (Windows display name
`vlan all` or UFW allow in on the whole interface) also expose unrelated and
future services. Review any such rules individually. For game discovery check
the specific UDP broadcast requirements first. A rule addressed only to the
host's virtual IP does not cover broadcasts.

### If something does not work

Start with `vlan doctor DEVICE`, and add `-tcp PORT` if only one service is missing.
Check the [receiving interface and peer rule](#firewalls) before widening access.

- **The server is `not connected`**: on the VPS, run `sudo vlan logs server`. If it
  says that it ignored a device that is not a member, compare the key with the one that
  `vlan status` shows on your device and add it. If the device does not show up at all,
  its packets do not arrive: check both firewalls and the address in `node.json`.
- **The server does not start**: `vlan service install` and `restart` wait until the server
  really runs, and say so if it does not. The reason is in `sudo vlan logs server`, for
  example another program at the same port.
- **`ping` works but programs cannot connect**: the service does not run, listens only on
  127.0.0.1, or the firewall of the other machine blocks it; see [Firewalls](#firewalls).
  If that machine uses `userspace`, the port has to be in its `services`.
- **Small pings work but a large SSH transfer stalls.** A cellular link or a
  second tunnel may drop full-size packets. Try `"mtu": 1080` in `node.json` on
  both ends and restart the nodes. This leaves room for relay headers on a
  1280-byte path. Values above the default require more room on the path.
- **The connection was bad a moment ago**: `vlan-ui` shows when the path to each device changed
  in the last 10 minutes and why. "Export the history without names" saves this as a file without names,
  addresses and keys, to show to others.

## Test

```bash
go test -race ./...
```

The tests simulate different NAT types, packet loss, slow routes and outages. The one for
the Worker needs a recent Node.js (tried with version 26) and is skipped without it.

GitHub Actions runs them on Linux and Windows for each pull request and each push to `main`.
There they also run the installer for Windows, and the server as a service of systemd.

## Layout

| Path | Content |
| --- | --- |
| `cmd/vlan`, `cmd/vlan-ui` | The two programs |
| `desktop` | `VLAN.app`, a Go module of its own, so that its dependencies stay out of the programs |
| `internal/webui` | The page that `vlan-ui` and `VLAN.app` show |
| `internal/wire` | Identities, encryption and messages |
| `internal/coord` | Server |
| `internal/node` | Node: punching, relaying and route selection |
| `internal/mailbox`, `worker` | Mailbox for outages of the VPS: client, and Worker for Cloudflare |
| `internal/stun` | Finding the public address without the VPS |
| `internal/upnp` | Asking the router to open a port |
| `internal/netcheck` | The checks of `vlan netcheck` |
| `internal/underlay` | Going past a VPN or proxy that takes all traffic |
| `internal/tunnel` | WireGuard and broadcast forwarding |
| `internal/netif` | Virtual network interface on each platform |
| `internal/control` | Local control socket |
| `internal/hosts` | Names of the devices in the hosts file |
| `internal/discovery` | Services of the other devices, as in Finder |
| `internal/filelock` | Locks for files that several commands change |
| `internal/service` | Installation as a service of systemd, launchd or Windows |
| `internal/release`, `scripts/sign` | Signatures of the published versions |
| `internal/flow` | Splitting traffic over several paths; not in use yet |
| `internal/simnet` | Simulated network for the tests |

## License

[MIT](LICENSE). The published programs contain software of others, whose licences are in
`LICENSES.txt` of each release.
