# Run a private relay on Linux

Choose a machine both clients can reach over UDP. A relay behind restrictive
NAT may not work. The coordinator controls membership and distributes peer
information. Leave `"relay": false` in its `server.json` to keep it out of the
data path. An optional [mailbox](../README.md#if-the-vps-is-down) exchanges
encrypted discovery messages during outages. It cannot approve members or
carry tunnel traffic.

The relay is an ordinary approved member. It checks the sending peer and
forwards to a known, directly reachable peer. It sees membership information,
endpoints, who communicates, packet sizes and timing. WireGuard encrypts the
clients' unicast payloads end to end. Approve only trusted machines. The
relay-only setting is local and the same key could run a full node.

## Prepare the relay

Use a dedicated unprivileged account with a systemd user manager and no other
VLAN node. Keep the key and saved state private. With a verified binary that
lists `-relay-only` in `vlan help init node`, run in a fresh directory:

```sh
umask 077
mkdir -p "$HOME/.local/share/vlan-relay"
cd "$HOME/.local/share/vlan-relay"
vlan init node -relay-only SERVER-KEY@vps.example.com
```

Substitute the coordinator's verified public key and address. This sets
`no_interface` and `no_upnp` to true and leaves `no_relay` at its default
false. Omit `userspace`, `services` and `mtu`. The node uses an ephemeral
UDP socket on all interfaces (`:0`) for VLAN traffic. It requests no router
port mapping and offers no public proxy or application port forwarding.

## Pinned user service

For a reproducible example, use an existing trusted Linux build of
[VLAN at fef8833](https://github.com/zephyr-zdz/vlan/tree/fef8833ebd8e9b551066760efdb826ec2f5c8d0f).
In the same private directory, provision that binary as `vlan` and a trusted
checksum file `vlan.sha256` containing the independently verified SHA-256
for that exact build followed by two spaces and `vlan`. Stop if verification
fails. Keep both files fixed across restarts.

That revision predates the flag. If starting from scratch with it, use the
following **instead of** the init command above:

```sh
sha256sum --check --strict vlan.sha256 && ./vlan init node SERVER-KEY@vps.example.com
```

Before starting, add these two fields immediately after the opening brace of
the generated `node.json`, preserving the generated server and key settings:

```text
  "no_interface": true,
  "no_upnp": true,
```

Have the coordinator operator verify the printed node **public** key over a
trusted channel and explicitly approve it on the installed coordinator:

```sh
sudo vlan member add nas PUBLIC-KEY
```

Keep `node.key` on the relay. Skip the normal system service installation.
Save the following as `~/.config/systemd/user/vlan-relay.service` on the relay.
It needs no TUN, capabilities, privileged container or host network mode.

```ini
[Unit]
Description=VLAN private relay

[Service]
WorkingDirectory=%h/.local/share/vlan-relay
ExecStartPre=/usr/bin/sha256sum --check --strict vlan.sha256
ExecStart=%h/.local/share/vlan-relay/vlan node
NoNewPrivileges=yes
UMask=0077
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
```

```sh
systemctl --user daemon-reload
systemctl --user enable --now vlan-relay.service
systemctl --user status vlan-relay.service
./vlan status
```

The service runs while the user manager is active. Check that both clients
are direct peers of the relay. On each client run `vlan status -w` and look
for `via nas` on the **other client's row** while exchanging data, for
example with `ping` to its VLAN IP if ICMP is allowed. An active service
alone proves nothing about forwarding. Healthy clients may prefer direct UDP.

To revoke access, run `sudo vlan member remove nas` on the coordinator.
Check that connected clients drop the relay from their peer lists. Devices
using cached membership during an outage can still trust it until they
reconnect. Stop the service with `systemctl --user stop vlan-relay.service`.

## Read the local relay status

On a build with relay reporting, run `vlan status -w` on the relay while
exchanging packets between two clients. Compare the tunnel bytes before and
after, alongside the clients' `via nas` rows. For scripts, `vlan status -json`
reports the daemon's top-level `version` and an optional `relay` object.
Older daemons, including the pinned example above, omit `relay`. Treat that
as unknown. Use a CLI and daemon with reporting support to see the counters.

`relay.ready` is a conservative local check. It requires a running, willing
node and a recent coordinator acknowledgment. `relay.reason` explains it:

| Reason | Meaning |
| --- | --- |
| `registered` | Ready locally. There might be no reachable pair or selected relay route. |
| `disabled` | Local policy refuses forwarding (`no_relay`). |
| `not_running` | The node loop is not running. |
| `no_membership` | No usable registration, including expired saved membership. |
| `cached_membership` | Using membership restored from disk, valid for up to seven days from confirmation. |
| `unconfirmed` | The last live acknowledgment is at least 40 seconds old. |

Only `registered` sets `ready`. During an outage existing forwarding can
continue even when readiness is false. A removed node gets no explicit
rejection, so its own status may stay ready until the acknowledgment timeout.
Other nodes enforce removal when they receive the updated membership.

- `control_bytes` and `tunnel_bytes` count complete successful outgoing UDP
  payload writes for other members, including relay framing and excluding
  IP and UDP headers. The first counts relayed control packets such as probes.
  The second counts relayed WireGuard frames including handshakes and
  keepalives. Neither counts this node's own traffic, direct exchanges,
  failed writes or short writes. Successful writes do not prove receipt.
- `active_sessions` counts distinct unordered member pairs with a forwarded
  hop-authenticated WireGuard transport frame carrying more than an empty
  keepalive in the past 60 seconds. The relay cannot verify the inner payload
  or tell whether it was replayed. This measures recent activity, not open
  connections. A pair can remain after switching to direct UDP. Removal of
  either member from the local list drops the pair immediately. At most
  1,024 pairs are tracked, evicting the least recently active first.

The counters and pair index start empty on daemon restart. Only aggregates
appear in `relay`. The usual peer list still identifies members. These per-run metrics
use the existing local status channel. An optional [hourly budget and
pause](relay-allowance.md) uses a separate private ledger. Only the
willingness bit goes to peers. On a build supporting those commands,
check `relay.allowance.remaining` and `relay.paused_until`. A refusal
makes other nodes reconsider the relay on fresh authenticated replies.
The pinned older build above cannot enforce a budget or pause.

## Prove forwarding without changing a firewall

From a checkout containing this test with Go and dependencies already cached:

```sh
GOPROXY=off GOTOOLCHAIN=local go test ./internal/tunnel -run '^Test(PrivateRelay|MeteredRelayFailover)$' -count=1 -v
```

The test blocks both directions between Alice and Bob in simnet and disables
coordinator relaying. Only the clients have simulated TUN devices. It checks
that both select `nas` and compares UDP payloads after real WireGuard delivery.
Removing the running relay from membership must leave both clients unreachable
and prevent delivery. Reapproving and restarting it with the same identity
must restore delivery. Lifting the block must eventually restore direct UDP
and another successful round trip without increasing the tunnel counter.
The test also checks that control traffic alone creates no active session,
that a round trip creates one pair, and that removing an endpoint clears it.

`TestMeteredRelayFailover` uses two possible relays with client-to-client
UDP blocked and coordinator relay disabled. It checks that both clients
switch to the spare after the primary pauses or runs out of usable bytes.
It checks direct traffic to and from the primary, delivery again through
the primary after resume and timer expiry, and refusal after resume when
the allowance remains exhausted. See [selector measurements](relay-scaling.md)
for the separate scale workload.
