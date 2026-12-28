# Restricted gateway ingress

Refs #36. This internal tunnel mode has no CLI, configuration file switch
or backend. Only tests currently start it. It owns one identity, 1–16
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
- Five-second preparation context and 30-second per-operation stream
  deadlines. Internal handlers must honor cancellation and return promptly.
- TCP send and receive buffer settings cap each direction at 64 KiB.
  The device inbox and each stack’s outbound queue hold 1024 packets each.
  These limits do not describe total process memory.

## Reproduce

```sh
GOPROXY=off GOTOOLCHAIN=local go test -mod=readonly -race -count=2 -timeout=4m ./internal/userspace ./internal/tunnel -run '^Test(Ingress|Gateway.*|PrivateRelay)$'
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
No fixture contacts a real service. Fixed private backends, TLS passthrough
and operator activation remain separate work.
