# Wake authorization protocol

Refs #17. This is internal coordinator support only. No CLI, operator
configuration, helper, listener or LAN write is enabled. The coordinator
cannot verify physical proximity, a packet write or the cause of a boot.

## Scope

An empty `coord.Config.WakeRules` leaves the protocol off. Each of at most
32 directed rules pins three distinct full member keys in one coordinator
roster. Remove affected rules with a membership change. Unknown keys,
duplicates and incomplete compact rosters fail configuration. Replace the
server on any change. Bindings and operations exist only in its loop.

Only direct member-coordinator Channels carry these operations. The server
checks the authenticated sender and exact registered endpoint for each step.
No service, relay header, short ID, cached roster or gateway grant qualifies.
Both requester and helper need a successful checked Registered write and
matching accepted receipt for their latest registration, younger than 32
seconds on both clocks. The registration sequence must beat the other
address family. Reordering can require a fresh registration. Receipts check
the member's retained assignments, which may be a subset. Authority comes
from the coordinator's own full roster and rules.

## Exchange

Operations 15–23 use one 192-byte body. In order it carries requester,
helper and target keys, SHA-256 of the member's sealed Registered reply
(32 bytes each), then Request, Ticket, Nonce and Permit (16 bytes each).
Replies echo the body except for explicitly filled fields. No LAN addresses,
aliases, interfaces, ports or packet content are carried. Ignore unknown
operations and treat silence as no evidence. Denials disclose no reason.

1. **Begin / Challenge.** The requester supplies a fresh random nonzero
   Request and zeroes the other three IDs. The coordinator fills Ticket
   with a fresh random challenge. Allow one start per requester binding
   per rule with a ten-second cooldown. One operation fits each rule.
2. **Confirm / Ready.** The requester echoes the exact challenge for its
   outstanding request. Ready allows asking the pinned helper. It cannot
   authorize a LAN write. The future requester must convey Request and
   Ticket to that helper over their authenticated peer Channel.
3. **Redeem / Permit.** The helper uses its own binding, the same parties,
   Request and Ticket, a fresh random nonzero Nonce and zero Permit.
   The coordinator fills Permit with a fresh random ID once. Any change to
   either binding invalidates this exchange. All steps through Sent must
   reach the server within five seconds of Begin. No retry extends it.
4. **Sent.** Only the helper can echo its exact permit after a successful
   local write. The server records the current target sequence high-water
   mark across both families and starts a 90-second observation. The
   helper must separately return the Permit ID to the requester.
5. **Check / Observed.** The requester supplies its current binding, the
   same Request, Ticket and Permit, and a strictly increasing nonzero
   big-endian Nonce per poll. Space checks at least one second apart.
   Both observers still need current registrations but may renew them.
   At most one positive response is attempted, even on write failure.
   It requires a higher target sequence registered after Sent and a fresh
   matching checked receipt. An earlier registration with a late receipt
   does not count. Loss or expiry can leave the outcome unknown.

## Limits for future clients

Accept only a matching, outstanding, single-use reply from the pinned
coordinator on the queried endpoint. Enforce local elapsed deadlines
including suspend, invalidate on restart, clock rollback, membership or
network change, and require a fresh helper challenge response immediately
before a write. A permit already in flight cannot be recalled. No remote
wall-clock comparisons are assumed. An observed registration may be an
ordinary renewal of an already awake device. Do not claim a successful wake.

Owner-only control, target aliases, local helper allowlists, durable replay
and quota enforcement, redacted audit and packet delivery are separate work.
The coordinator bounds exchanges per rule, without persistent quotas.
