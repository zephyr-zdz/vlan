# Gateway authorization query

Refs #36 and #12. This is coordinator support only. There is no client,
listener, forwarding, CLI or file setting. An internal caller must pin each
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

A future gateway must explicitly opt in locally and intersect this result
with its own full-key policy. Use only a live applied registration from the
pinned coordinator. Keep one outstanding query with a fresh challenge.
Authenticate the reply and check its operation before parsing. Consume once,
reject after three seconds or a registration change, and measure each TTL
from local monotonic **query send time**. Never extend on a retry, restore
from cache or compare clocks. Fail closed on missing support. Revoke pending
and active work on denial, removal, conflicting assignment, restart or
expiry, and drain the old stack before replacement. A partition can delay
remote revocation until expiry. The [identity experiment](gateway-identity.md)
covers the isolated ingress boundary. Client enforcement remains separate.

The datagram digest varies per encryption. It cannot acknowledge application
of a membership list. A future #12 equality acknowledgement needs a separate
canonical view of the single server's applied list. A subset response proves
neither full application nor an ordering of revisions.
