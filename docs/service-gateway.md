# Connect to one private TCP service

Use a trusted, always-on machine that can reach the printer or NAS. The
gateway is a separate foreground member with its own key. Both sides must
opt in. The normal node and server defaults leave this off. A service card
neither enables nor authorizes this path. Members may see the gateway in
the roster. It advertises no service, target, listener name or allowlist.

## Set up a printer

1. Upgrade the coordinator and gateway together. Reserve a stable private
   IP for the printer. On the gateway run `vlan keygen -out gateway.key` in
   a protected directory. Keep that file private, next to `gateway.json`.
   Transfer only the displayed public key to the server administrator.
   Never run a node or another gateway with this identity.
2. On the server use `vlan member add printbox GATEWAY_PUBLIC_KEY 10.77.0.2`
   with an unused virtual IP. Use `-config server.json` for a standalone
   file. Obtain the full public key of an already approved client from
   its owner and check it against the roster. On the server, obtain the
   coordinator public key with `vlan pubkey -key server.key` using the
   actual server key path. Replace every uppercase
   placeholder below with the corresponding full base64 public key.
   Add the following top-level field to the active server JSON, preserving
   its network, nodes and other settings.

```json
{
  "gateway": {
    "member": "GATEWAY_PUBLIC_KEY",
    "allow": ["CLIENT_PUBLIC_KEY"]
  }
}
```

3. Restart the server with the edited file. On the gateway create this
   separate `gateway.json`. Replace the example coordinator IPv4 address
   and UDP port, its public key, network, listener and target for your site.

```json
{
  "name": "printer",
  "private_key_file": "gateway.key",
  "network": "10.77.0.0/24",
  "listen": "10.77.0.2:631",
  "target": "192.168.1.50:631",
  "server": "203.0.113.1:47700",
  "server_public_key": "SERVER_PUBLIC_KEY",
  "allow": ["CLIENT_PUBLIC_KEY"]
}
```

4. Run `vlan gateway -config gateway.json` as an ordinary user. Keep it
   running. From an approved member with a virtual interface, add the IPP
   printer manually at `ipp://10.77.0.2:631/ipp/print` using the printer's
   actual path. Check that another member cannot connect. Ctrl-C shuts
   down the gateway and closes sessions. No background installation or
   live file reload is provided.

All gateway fields are required exactly once. The name is a local label only. It uses 1–63
ASCII letters, digits or interior hyphens. Each list holds 1–16 distinct
full client keys. Only online members in **both** lists can connect.
Names and IPs alone confer no rights. The listener IP and network must
match the current assignment. A running process can be waiting silently
for authorization. A wrong pin, legacy server or missing grant gives no
access. Use literal IPv4 endpoints and nonzero ports. The fixed TCP target
must be RFC1918 and outside the virtual network. Avoid local addresses,
other forwarders, proxies and routing loops. The gateway cannot verify
who owns an address or prevent the target itself from forwarding traffic.
Keep application authentication enabled. The service sees the gateway as
the source. Plain IPP is unencrypted on the final LAN hop.

## Withdraw access

Stop the gateway for immediate local shutdown. To change its list, edit and
restart it. Remove a client's server permission and restart the coordinator,
or remove the entire server `gateway` field to disable it. The member removal
command also prunes that file's policy. Ensure the revised file actually
takes effect. A manually retained key can regain access if re-enrolled.

Applied withdrawal cancels pending dials and active sessions. An unchanged
renewal preserves them. The gateway normally queries every five seconds.
If a withdrawal cannot reach it, an existing grant expires within 15 seconds
of its local query, potentially sooner on timeout. A stopped or suspended
process needs to resume to perform cleanup. Already delivered data cannot
be recalled. See [grant timing](gateway-query.md) and [connection limits](gateway-identity.md).

## TLS and scope

For a NAS you can instead set both ports to 443. TLS passes through.
Verify the service certificate against a trusted name or IP. For example,
if the certificate covers `nas.example.org`, a client supporting a connection
override can use `curl --resolve nas.example.org:443:10.77.0.2 https://nas.example.org/`
with its usual trusted CA and no proxy. This retains the hostname and SNI.
An IP URL requires a matching IP SAN. Never disable verification. Host,
SNI and request paths cannot redirect the gateway to another TCP target.

Only the encrypted transport uses a host UDP socket. TCP listens inside the
isolated virtual stack. No host interface, DNS, hosts file or route changes
are needed. UDP discovery and broadcast forwarding would expose additional
LAN traffic. Subnet routing would allow clients to choose destinations.
Neither is supported.
