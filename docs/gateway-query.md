# Gateway authorization query

Refs #36 and #12. The coordinator and node support internal queries.
The [gateway command](service-gateway.md) and server policy enable
[restricted ingress](gateway-identity.md). The server must pin each
gateway's full member key and 1–16 allowed target keys in
`coord.Config.GatewayTargets`. An absent target may stay pinned after removal
but receives no grant. Update gateway eligibility when removing a gateway.
Ordinary nodes send nothing new and require no query state.

## Direct control packets

Use the existing authenticated node–coordinator Channel. Operations 1–11 and
Register, Registered and Peer remain unchanged. Append query (12) and grant
(13). A legacy or disabled server ignores the query. Silence never grants
access. Do not relay these messages.

Both bodies have the same binary layout, with no trailing bytes.

| Bytes | Meaning |
| --- | --- |
| 16 | Fresh nonzero random challenge, echoed once |
| 32 | SHA-256 of the complete encrypted Registered datagram, echoed |
| 1 | Slot count from 1 to 16 |
| 37 per slot | Distinct nonzero full public key (32), IPv4 in network order (4), whole seconds remaining (1) |

In queries the last five bytes of every slot are zero. Replies echo all keys
in order. The same five zero bytes deny absent, unlisted, offline or stale
targets. No names, endpoint lists or additional keys are returned. Reject
the whole reply on any mismatch, invalid host, duplicate IP or invalid TTL.
At 16 slots the body is 641 bytes. The VLN1 header (36), encrypted operation
(1), nonce (12) and tag (16) bring either datagram to 706 bytes, or 754 with
IPv6 and UDP headers. No paging or assembly is required.

## Lifetime

Only the latest successful Registered write for the exact source address
and port in each IP family can bind a query. A newer accepted registration
invalidates that family's old binding even on a failed write. Restart clears
bindings. The server allows one reply attempt per gateway per second across
both families and remembers the last 32 accepted challenges. This covers
the entire 32-second binding window even at maximum rate.

TTL is the floor of the minimum of 15 seconds, the remaining binding window,
and the target's remaining online and registration freshness windows. Both
freshness windows use 32 seconds (the normal 25-second interval plus seven
seconds). Less than one second denies a target or silences an expiring
binding. Online means a recent authenticated Register observed by this
server, not a live connection or a client capability. Existing registration
replay state is volatile across restart. A replayed target registration
cannot change configured membership or prove possession at a listener.

## Node enforcement

Only an explicit nonempty `node.Config.GatewayKeys` list enables the client.
It pins up to 16 distinct full keys independently of coordinator policy.
No grants or challenges are saved. A fresh registration must be applied
within three seconds of sending it, from the queried coordinator endpoint,
with a matching observed address family and an unambiguous member list.
Short IDs and peer reports can veto access but never authorize it.

One random challenge is outstanding at a time. A new registration round
retires it. Query the latest applied binding every five seconds, including
when the server ignores queries, stopping at binding expiry. A fresh binding
can prompt an earlier query. Allow up to one second for the second family
to answer. Space sends by at least 1.5 seconds to leave 500 ms of margin
for the coordinator's one-second arrival limit. Larger latency changes or
packet loss can still interrupt a lease. Only a direct,
authenticated grant from the pinned coordinator at the same address and
port can answer. Require an exact match of challenge, binding and ordered
keys. Reject at three seconds and never extend a deadline on a retry.
An unchanged live assignment survives successful renewal. Each query caps
existing grants at the response deadline until renewed.

A conflicting peer report immediately retires the affected assignment.
If it interrupts a query, the authenticated reply can only renew still-live,
unchanged assignments, even if the report is corrected before delivery.
The same restriction applies while a reported mapping conflicts with a
grant. Denials still revoke access. New or replaced assignments must wait
for a fresh, conflict-free query. Without confirmation, the three-second
deadline still applies, even though the next normal query is due later.

Use the shorter of the server TTL from local query send time and 32 seconds
from local registration send time. Check both monotonic and wall elapsed
time, expiring on a backwards jump before the start. This covers ordinary
suspend where only the wall clock advances. Simultaneous suspension and
clock correction cannot be reliably detected by clocks alone. A network
recheck revokes grants. No remote clock comparison is required.

Denial, removal, conflicting assignments, coordinator goodbye, endpoint
changes within a family, shutdown and expiry end affected grants.
Each applied registration replaces the pending challenge. IPv4 and IPv6
observations are tracked separately so both can renew the same assignment
without revoking it. Changing the resolved address set resets both families.

An unchanged short-ID list cannot prove absence of a replacement
across server restarts. Without a timely notification, revocation during
a partition can take up to the remaining lease. Expiry callbacks can run
late when suspended, so a consumer must also check validity on use.

## Restricted listener integration

The [restricted gateway](gateway-identity.md) reads `GatewayChanged()` and takes a
`GatewayGrants()` snapshot independently of ordinary tunnel updates.
Each grant's `Done` closes permanently on revocation, even if snapshots
coalesce. Use it to cancel pending work and close live connections.
Recheck `Valid()` before admission, after preparation and before injection.
Drain the old stack before replacing a key or address. A subset grant must
never be treated as a complete roster or permission to forward arbitrary traffic.

The datagram digest varies per encryption. It cannot acknowledge application
of a membership list. A future #12 equality acknowledgement needs a separate
canonical view of the single server's applied list. A subset response proves
neither full application nor an ordering of revisions.
