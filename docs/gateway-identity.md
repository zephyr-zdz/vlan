# Gateway identity experiment

Refs #36. This is a test-only proof of the ingress and revocation boundary.
It opens no host listener or backend connection. No node setting enables it.

## What the test trusts

The coordinator fixture gives the gateway a complete copy of the membership
assignment and a cancellable, expiring grant for that assignment. The local
policy separately names one full public key and the gateway's exact virtual
IPv4 address and TCP port. Names, service cards and relay metadata grant no
access.

**A production node cannot obtain this grant today.** Registered carries
eight-byte member prefixes and can omit the list. Peer records carry full
keys and addresses, but are sent independently for online members and are
not bound to the registration response. A node can also restore saved peers.
Combining those inputs or looking up a remote IP at accept time does not
prove a fresh, complete assignment. A future integration needs an authoritative
full-key assignment with freshness, expiry and a revocation barrier. It must
fail closed during an outage when confirmation expires. The fixture delivers
cancellation directly, even when coordinator packets are dropped. It does
not demonstrate instant remote revocation during a partition.

## One immutable generation

- One WireGuard device owns a private gVisor stack and encrypted inbox.
  Its peer configuration and the guard use the same immutable, unique
  key-to-/32 mapping. The ordinary clients use VLAN's userspace stack.
  The gateway uses the existing WireGuard module's netstack for an isolated
  virtual listener. Its sole inbound writer is WireGuard after decryption
  and AllowedIPs validation. No OS TUN, local dial API, broadcast adapter
  or self-delivery path feeds that stack.
- Filter unfragmented IPv4 TCP for the approved source and exact local
  socket before injection. Recheck the lease and endpoint at accept and
  after cancellable preparation. The test echoes bytes only. Eight slots
  cover pending and active handlers together.
- Revoke the entire generation, including pending work and live sockets.
  Wait for listener shutdown, handler exit and device close before replacement.
  Never repoint a running stack or deliver its queued plaintext to a new
  one. Even a same-address replacement needs new authorization and fresh
  transport state. This conservative choice can interrupt unrelated sessions.

## Reproduce

```sh
GOPROXY=off GOTOOLCHAIN=local go test -mod=readonly -race ./internal/tunnel -run '^TestGateway(Identity|Roster)$' -count=3 -timeout=120s -v
```

The simnet test uses real WireGuard and TCP, including one client sending
from another member's virtual IP. The roster test isolates expiry and
address reuse with a synthetic clock and packet sink. The latter checks
generation separation at the injection boundary, not a live rekey.
Production authorization delivery, shared-stack integration, backend
policy, TLS, forwarding limits and application protocols remain out of scope.
