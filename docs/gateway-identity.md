# Restricted gateway ingress

Refs #36. This internal tunnel mode has no CLI, configuration file switch
or backend. Only tests currently start it. It owns one identity, one
allowed full key and one exact virtual IPv4 TCP socket. A second WireGuard
device for that identity is rejected in this process, including an ordinary
tunnel. Do not run the same identity in another process.

## Authority and isolation

The gateway consumes [node grants](gateway-query.md) independently of
ordinary membership notifications. Both the node identity and its entire
configured allowlist must match. This step rejects multi-key mode. A future
1–16 key implementation must first isolate queues and active sessions across
independent replacements. A subset grant cannot stand in for a full roster.

A generation owns a fresh encrypted inbox, WireGuard device and passive
gVisor stack. It installs exactly the granted public key and its /32,
disables endpoint roaming before configuring the peer and initiates a
handshake so an existing client can retire its old session. Packet source
metadata, display names and service cards confer no rights.

Only WireGuard writes to the packet filter after authentication and
AllowedIPs validation. It checks the source and exact destination socket,
IPv4 and TCP lengths and checksums, rejecting IP options and fragments.
gVisor handles TCP state. There is no OS listener, self-delivery, broadcast
adapter, local dial API or general loopback forwarder in this path.

## Lifetime and limits

An unchanged live renewal keeps the same cancellation channel, stack and
sessions. Check validity at packet delivery, injection, admission, after
preparation, during stream I/O and before encrypted sends. On revocation
detach the inbox, cancel work and close the listener and connections. Join
the accept loop and handlers, then close WireGuard and wait for the private
stack before taking a fresh snapshot. Work already delivered cannot be
recalled. A partition can delay revocation until authorization expires.

- Eight pending and serving handlers combined, listener backlog eight.
- Five-second preparation context and 30-second per-operation stream
  deadlines. Internal handlers must honor cancellation and return promptly.
- TCP send and receive buffer settings cap each direction at 64 KiB.
  Inbound encrypted and outbound virtual queues each hold 1024 packets.
  These limits do not describe total process memory.

## Reproduce

```sh
GOPROXY=off GOTOOLCHAIN=local go test -mod=readonly -race -count=2 -timeout=4m ./internal/userspace ./internal/tunnel -run '^Test(Ingress|Gateway.*|PrivateRelay)$'
```

TestGatewayLeases exercises real coordinator grants, WireGuard and TCP in
simnet, including renewal, loss of authority, stale ciphertext, renewed
admission on the original client and saturation. TestGatewayIdentity keeps
the earlier full-roster fixture on the same implementation so a denied key
can complete a WireGuard handshake and attempt to spoof another source.
TestGatewayRoster uses a synthetic clock and packet sink for address reuse.
No fixture contacts a real service. Fixed private backends, TLS passthrough
and operator activation remain separate work.
