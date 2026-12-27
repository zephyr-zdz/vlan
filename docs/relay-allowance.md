# Local relay allowance design

Refs #19 and Refs #38. This is an internal policy and test fixture only.
No daemon, configuration, CLI, selector or protocol behavior changes here.

## Caller contract for later integration

- Leave unconfigured nodes unlimited with no file or worker. To opt in,
  explicitly `Create` one ledger per profile and then `Open` it. A nil hourly
  limit selects pause-only mode. A byte limit must be 1,024 through 2^63−1
  inclusive. Reject multiple periods, zero and ambiguous units at config
  parsing. Only UTC calendar hours are supported.
- Use one shared policy for both forwarding paths. Pass current authenticated
  membership and local willingness as a single eligibility decision.
  `no_relay` or invalid membership always veto transit. Never call admission
  for the node's own packets, including those sent through a different relay.
- Call `Admit` immediately before writing each outgoing relayed UDP payload.
  Count the complete sealed datagram including relay framing, excluding UDP
  and IP headers. A nil completion means do not send. Call the returned
  function exactly once, true only for a full error-free write. This settles
  against the hour of admission even if the write finishes later.
- A separate worker calls `Refresh` on startup and on coalesced `Requests`.
  Stop it through the daemon context. New refill and pause calls return
  `ErrClosed` once closing starts. Never wait for disk under the node lock.
  A slow refill leaves only already synced credit available. When that runs
  out, drop transit until a grant is durable. Rollover waits for pending
  writes. Their last completion wakes the worker again.
- Invoke `Pause` only via the existing permission-checked local control path.
  A duration from one second through 24 hours replaces the absolute deadline.
  New admissions stop during persistence. Existing reservations can settle.
  A successful response means the deadline was synced. A slow save can use
  up part or all of the requested interval.
- Poll `Status` on the normal tick and after changes. Only `ready` permits
  advertising willingness. It means at least a minimal 116-byte framed
  keepalive fits. Always recheck the actual packet size. A later PR must
  update authenticated willingness replies, trigger path reconsideration,
  explain refusal in local status and test fallback to a second relay.
  Expiry rechecks all other conditions. No remote switches or new listeners.

## Accounting and failure bounds

`Reserved` is a durable upper bound for the stored UTC hour. It includes
`Charged`, unfinished `Pending` writes and unallocated credit. Failed
writes return their credit. The successful forwarding counters in node
status remain the source for observed bytes. Never report a reservation as
traffic. Pause-only operation adds no charges and preserves any prior
metered usage. Changing the limit on reopen keeps that usage, even if the
new cap is lower.

Refill to at most 128 KiB ahead of charged usage when 64 KiB or less
remains. A crash charges the full durable bound, including pending writes.
The excess per crash is at most 128 KiB, possibly the entire remaining
allowance. Repeated crashes can exhaust it. Stop admissions, drain the
completions and call `Close` (retry `ErrBusy`) to return unused credit
on clean shutdown. A clean restart cannot refund earlier crash uncertainty.

Use a stable path in a trusted private local directory with working file
locks and sync. The file is created exclusively with mode 0600. Keep its
inode locked throughout use. Never replace, unlink, copy or roll back a
live ledger. The versioned binding hashes node and coordinator public keys,
network prefix and stable profile ID. No private material, peer sessions
or raw identifiers are stored. A fixed-size record and checksum detect
truncation, torn writes and accidental corruption. They cannot prevent
deliberate edits or replay by the file owner. A missing file, including a
lost directory entry after a crash, requires explicit recovery. Never
auto-initialize on open failure.

Storage errors deny transit only. Treat open failures and failed saves as
unavailable until recovery and reopen. Surface generic errors without paths.
The wall clock is trusted. A backward observation blocks admission until it
catches up in-process. Across restarts the stored grant hour is the floor.
A forward jump can expire a pause or start a new hour. No remote time source
is used. Test crash recovery by releasing the file lock without clean close,
and simulate stalled writes and sync failures with injected save functions.
