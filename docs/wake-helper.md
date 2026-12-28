# Local wake helper policy

Refs #17. This is an internal delivery boundary for the
[coordinator protocol](wake-authorization.md). Nothing calls it from a
running node. There is no CLI, configuration entry, socket or NIC adapter.

## Trust boundary

- The operator pins one helper identity and coordinator for a managed
  roster. Each of 1–32 static rules has a distinct lowercase ASCII alias,
  target key and individual destination MAC. Each permits one requester.
  An actor may have several targets. No discovery or alias normalization.
- The future peer receiver must authenticate the full sender on its own
  Channel, enforce the direct path and check the local request deadline
  before calling the policy. Never use an outer relay identity. Pass only
  that sender, exact alias, parties, request ID and ticket. The policy
  rejects extra fields. Keep all Ethernet information local.
- The trusted registration adapter must return zero unless authority is
  fresh for this coordinator, roster and rule. No restored state. Redeem
  once over the direct coordinator Channel with a fresh helper nonce.
  Require the sealed Permit to match every field. The exchange adapter
  must bound I/O, enforce the coordinator endpoint and cancel on changes.
- Recheck the same registration and local Ethernet port before and after
  committing consumption. Both wall and elapsed time since entry must
  stay below two seconds. A revocation after the final check cannot recall
  a write. A later adapter must bind the selected physical Ethernet device
  by index and hardware address, verify it again at emission and send only
  to the pinned unicast MAC. No IP, multicast, broadcast or fallback.
  Some sleeping NICs cannot receive unicast.
- The payload is six FF bytes and sixteen copies of the destination MAC.
  A successful writer reports local submission only. A future integration
  must separately implement Sent and registration observation.

## Local state and limits

Linux and macOS only. Require a dedicated physical local directory (0700)
and single-link snapshot (0600) owned by the helper account. The directory
lock spans the helper lifetime. Use one stable directory per helper. Only
explicit initial provisioning can create a snapshot. Never recreate it on
a startup error. No general ledger, config or database is changed.

A nonblocking gate admits one attempt at a time and at most four per second
per process, including invalid requests. Excess attempts are dropped before
audit or I/O. The last 32 admitted outcomes and second timestamps stay in
memory. No request details, adapter errors or identifiers are logged.

The 2,144-byte snapshot holds a helper/coordinator scope digest, the last
20 admission timestamps and hashes of actor keys, target keys and tickets,
plus a corruption checksum. Hashes can be correlated by an owner who knows
the roster. No MAC, interface, alias or raw key is stored. Enforce at most
six charges per actor and twenty total in a rolling hour, with a one-minute
target cooldown measured from admission. Check the retained tickets even
after an hour. By eviction a ticket is far past the five-second server
window. A new redemption is mandatory even after restart.

Sync a complete private temporary file, replace the snapshot and sync the
directory before writing. A crash may leave an inert temporary file or a
charge without delivery. Never refund uncertain writes. Refuse further
delivery on persistence failure. Reject time before the latest charge,
and backwards samples within a run. Trust the OS clock and owner. There
is no external defense against owner rollback of the entire directory,
forward clock jumps or changes between unrecorded samples across reboot.
