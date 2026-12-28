# Restricted gateway ingress

Refs #36. Only tests currently start this internal tunnel mode. No CLI or
configuration file activates it. It owns one identity, 1–16
explicitly allowed full keys and one exact virtual IPv4 TCP socket. A second WireGuard
device for that identity is rejected in this process, including an ordinary
tunnel. Do not run the same identity in another process.

## Authority and isolation

The gateway consumes [node grants](gateway-query.md) independently of
ordinary membership notifications. Both the node identity and its entire
configured allowlist must match, including order. Only the currently
granted subset can connect. The node rejects duplicate addresses and
ambiguous assignments. A subset grant cannot stand in for a full roster.

One WireGuard device installs the granted full keys and their unique /32s.
It disables endpoint roaming before adding peers. Each grant owns a separate
passive gVisor stack with the same local socket and a distinct TCP backlog.
Packet source metadata, display names and service cards confer no rights.

Only WireGuard writes to the packet filter after authentication and
AllowedIPs validation. It checks the source and exact destination socket,
IPv4 and TCP lengths and checksums, rejecting IP options and fragments.
gVisor handles TCP state. There is no OS listener, self-delivery, broadcast
adapter, local dial API or general loopback forwarder in this path.

## Fixed TCP destination

One rule binds the listener to one canonical RFC1918 IPv4 literal and a
nonzero decimal TCP port outside the entire virtual network. The configured
network must match the live grant. Hostnames, URLs, mapped IPv6 addresses,
lists and ranges are invalid. The gateway dials the fixed address directly
with TCP4. It does no name lookup or proxy discovery and never interprets
HTTP Host, CONNECT, TLS SNI or other client data to select a destination.
There is no UDP discovery, subnet routing or activation by service cards
or cached membership.

Operators must trust the chosen service and its routing. A private address
alone cannot identify the intended machine. If the dial's local IP matches
the target, the gateway closes it before copying bytes. This check occurs
after TCP connection establishment. Other interface aliases, NAT, port
redirects, address reassignment and backend proxies can still create loops
or expose other services. Do not point a rule at a forwarding proxy or
another gateway. The service sees the gateway as the TCP source. Keep
application authentication enabled.

TLS passes through unchanged. Clients need a trusted certificate matching
the name or IP they verify. A certificate for the printer's DNS name does
not normally cover the gateway's virtual IP. Use a client that can verify
the correct service name or provision a matching certificate. The gateway
does not change DNS, install certificates or relax verification.

## Lifetime and limits

An unchanged live renewal keeps the same cancellation channel, stack and
sessions. The encrypted inbox is shared. After WireGuard verifies the source
/32, an immutable table selects the corresponding stack. Check validity at
injection, admission, after preparation, during stream I/O and before sending.
Replies must belong to that exact stack and target its member. On revocation
cancel pending and active work, close the member's listener and stack and
join its workers. Keep the other stacks and the device on a partial removal.

A device remembers retired keys and addresses. A new assignment that reuses
either requires a new encrypted inbox and a full WireGuard shutdown before
starting the replacement. No old packet can be dispatched by a new mapping
on the old device. Surviving TCP stacks and handlers stay live and the
gateway initiates fresh handshakes. The transport interruption can lose
packets or cause a timeout on a slow path. Repeated reapproval can repeat
this cost. Work already delivered cannot be recalled. A partition can delay
revocation until authorization expires.

- At most eight pending and serving handlers per member and twelve across
  the gateway. Each member has its own listener backlog of eight.
- Each dial occupies a handler slot and has a five-second timeout. Even a
  late successful connection is closed. Cancellation closes both sockets
  and waits for both copy directions. Dialers must honor cancellation.
- After setup, either direction making progress refreshes a shared 30-second
  idle deadline. TCP half-close lets a service answer after request EOF.
  The guarded streams use the standard buffered copy path in each direction
  (32 KiB per direction in this Go version).
- TCP send and receive buffer settings cap each direction at 64 KiB.
  The device inbox and each stack’s outbound queue hold 1024 packets each.
  These limits do not describe total process memory.

## Reproduce

```sh
GOPROXY=off GOTOOLCHAIN=local go test -mod=readonly -race -count=2 -timeout=6m ./internal/userspace ./internal/tunnel -run '^Test(Ingress|Gateway.*|FixedTarget.*|PrivateRelay)$'
```

TestGatewayAllowlist checks two authenticated clients and a denied third,
per-member and global limits, and a simulated authenticated reassignment.
One client loses its pending and active work while the other uses the same
TCP connection through revocation and the first client's return.

TestGatewayLeases exercises real coordinator grants, WireGuard and TCP in
simnet, including renewal, loss of authority, stale ciphertext, renewed
admission on the original client and saturation. TestGatewayIdentity keeps
the earlier full-roster fixture on the same implementation so a denied key
can complete a WireGuard handshake and attempt to spoof another source.
TestGatewayRoster uses a synthetic clock and packet sink for address reuse.
TestGatewayFixed maps only the expected synthetic address to a loopback
test socket. It exercises an IPP-style exchange, TLS name verification with
a temporary in-memory CA, selective revocation during a delayed dial and an
active session, reapproval and expiry. TestFixedTargetLifetime uses in-memory
pipes and a virtual clock. No fixture dials a private LAN service.
