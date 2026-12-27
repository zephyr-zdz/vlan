# Limit local relay traffic

Refs #19, Refs #38 and Refs #37. Use a verified build that lists
`vlan help relay init`. Older builds, including the pinned example in
[Private relay](private-relay.md), do not support this configuration.

## Set up once

By default a node can relay without a cap and opens no ledger. Set
`"no_relay": true` to refuse transit regardless of the budget. A limit
also works on an approved relay-only node with `"no_interface": true`.
The node can still use other relays and communicate for itself.

In an existing private node directory, stop the node and add this field
after the opening brace of `node.json`. Substitute the exact private IPv4
prefix approved by the coordinator. This example allows 64 MiB per UTC
calendar hour. Enter an integer from 2132 through 9223372036854775807
in bytes. No strings, suffixes, duplicate fields or other periods.

```text
  "relay_budget": {"network":"10.77.0.0/24","bytes_per_utc_hour":67108864},
```

For a foreground Linux node, run as the node owner from the same
directory, with a numeric listen address or the default `:0`:

```sh
vlan relay init -config node.json
vlan node -config node.json
```

Use `vlan status` and `vlan status -json` in a second terminal. Check
`relay.ready`, `relay.reason`, `relay.control_bytes` and `relay.tunnel_bytes`.
The counters cover this run. The local `relay.allowance` object includes
`period` (`utc_hour`), `limit` and, when known, `remaining` in bytes.
Remaining subtracts charged and pending bytes, floored at zero.
It can include unusable credit below 2132. During storage failure or
hour rollover the amount may be unknown. During a pause,
`relay.paused_until` and the existing `relay.allowance.until` give the
same UTC deadline. Both are omitted after expiry.

The ledger is `node.state.json.relay` beside `node.json`, or under the
same `STATE_DIRECTORY` the service uses. The name follows the config
stem. Keep one stable profile and directory per node. On Unix the owner
must match the running account, with mode 0700 on the directory and
0600 on the file. Use a physical path with trusted ancestors and no
links. On macOS extended ACL grants are rejected, including on ancestors.
On Linux with the root system service, use the installed
configuration and its existing private state directory:

```sh
sudo env STATE_DIRECTORY=/var/lib/vlan vlan relay init -config /etc/vlan/node.json
sudo vlan service restart node
```

On Windows only the installed service configuration directory under
Program Files is supported. Its owner and access list must be restricted
to SYSTEM and Administrators. In an elevated PowerShell session use
`vlan relay init -config "$env:ProgramFiles\vlan\config\node.json"`
and then `vlan service restart node`. Do not grant the status reader
access to the ledger.

## Pause and resume

Use a verified CLI and daemon with `vlan help relay pause`. Start with an
initialized budget as above. From the same private profile directory, run as
the node owner while the daemon is running:

```sh
vlan relay pause 30m -config node.json
vlan status -json
vlan relay resume -config node.json
vlan status
```

Use a duration from `1s` through `24h`, for example `1h30m`. A new pause
replaces the deadline. No resume command is necessary at expiry. A pause
stops new forwarding for others, including probes, and survives a restart
or UTC hour change. Pending writes may finish. Local traffic can still
use other relays. Resume clears only the pause, even if the hourly cap
is exhausted. Check the printed reason. A successful resume can leave
the relay unavailable due to its budget or membership. Neither command
can override `no_relay` or grant access to removed peers.

For the installed Linux root service, use the same state location as
initialization, for example:

```sh
sudo env STATE_DIRECTORY=/var/lib/vlan vlan relay pause 30m -config /etc/vlan/node.json
sudo env STATE_DIRECTORY=/var/lib/vlan vlan relay resume -config /etc/vlan/node.json
```

On Windows use the installed profile from elevated PowerShell, for example
`vlan relay pause 30m -config "$env:ProgramFiles\vlan\config\node.json"`.
Only SYSTEM and Administrators may access that directory. The filesystem
must support hard links and same-directory replacement (for example NTFS).
Use a private local filesystem on every platform. Never share a live
profile across machines or point multiple profiles at the same state name.

### Local control and confirmation

- The command targets the running owner of the ledger selected by config
  stem and state directory. Use the installed profile, not an edited copy.
  Config changes require a restart. Without an active budget, older nodes
  and nodes with `no_relay` have no command handler.
- The status socket can be delegated to another user. That access alone
  cannot change the relay. Status, the Web UI and network protocols have
  no pause or resume endpoint. No additional listener is opened.
- The daemon publishes a private `.control` file next to its locked ledger.
  It contains a random one-use slot and the last receipt with aggregate
  relay status, without peer identities, endpoints or keys. A client
  publishes a complete private request by hard link. Only one request
  can occupy a slot. The daemon checks every 250 ms and rejects requests
  from the future or older than five seconds. It replaces the reply
  after processing and rotates the slot, including on restart. Files
  left over by a crash cannot authorize commands in a later run.
  An unreadable request occupies its slot for about five seconds before
  the daemon rotates it. Orphaned files can remain on disk. A damaged
  or incompatible marker disables control. Stop the node and inspect
  the private directory before moving aside only the affected
  `.relay.control` marker. Preserve the ledger and restart the node.
- The client waits up to five seconds for a matching receipt. Success
  means the daemon synced the change and sampled the reported state.
  A timeout, lost reply, concurrent change or restart can leave the
  result unconfirmed even if the write succeeded. Check live status
  before retrying. A slow save may consume the entire pause. If storage
  fails, the relay refuses transit. A control-file error alone does not
  change an existing forwarding policy.
- As with the ledger, processes with the owner's filesystem privileges
  are trusted. Do not grant those rights to a status reader. Wall-clock
  and crash-recovery limits below apply to the absolute pause deadline.

## Recovery

Initialization is exclusive. A missing, busy, damaged or mismatched file
causes `storage` on an otherwise eligible node. No process automatically
replaces it. Stop competing instances, verify permissions, keys, profile
and directory, then restart using the original file. A different live
network gives `network_mismatch`. Correct the configuration to match the
approved network and ledger. To change only the limit, edit the number
and restart without initializing again.

If the ledger is lost or unusable, stop all instances and keep any
damaged file for diagnosis outside the live path. Creating a fresh file
discards all previous charges and pause state. Wait until the next UTC
hour and any outstanding pause have passed (allow 24 hours if unknown)
before explicitly provisioning again. Never initialize another copy to
work around a lock. The cap is local to this profile. It cannot limit
other deployments of the same identity, local traffic, incoming packets
or IP and UDP overhead. Allow headroom on a metered connection.

## Node integration and caller contract

- Leave unconfigured nodes unlimited with no file or worker. To opt in,
  explicitly `Create` one ledger per profile and then `Open` it. A nil hourly
  limit selects pause-only mode. The ledger accepts 1,024 through 2^63−1
  bytes. Node configuration requires at least 2,132 bytes. Reject
  multiple periods, zero and ambiguous units at config
  parsing. Only UTC calendar hours are supported.
- Use one shared policy for both forwarding paths. Pass current authenticated
  membership and local willingness as a single eligibility decision.
  `no_relay` or invalid membership always veto transit. Never call admission
  for the node's own packets, including those sent through a different relay.
- Call `AdmitFor` immediately before writing each outgoing relayed UDP payload.
  Count the complete sealed datagram including relay framing, excluding UDP
  and IP headers. A nil completion means do not send. Call the returned
  function exactly once, true only for a full error-free write. This settles
  against the hour of admission even if the write finishes later.
- The node tick checks eligibility and primes cold grants. A separate
  worker calls `Refresh` on coalesced `Requests`. Cancellation stops
  admission and Run joins the worker before the caller closes the policy.
  New refill and pause calls return
  `ErrClosed` once closing starts. Never wait for disk under the node lock.
  A slow refill leaves only already synced credit available. When that runs
  out, drop transit until a grant is durable. Rollover waits for pending
  writes. Their last completion wakes the worker again.
- Both `Pause` and `Resume` require local owner access.
  A duration from one second through 24 hours replaces the absolute deadline.
  New admissions stop during persistence. Existing reservations can settle.
  A successful response means the deadline was synced. A slow save can use
  up part or all of the requested interval.
- Both `StatusFor` and `AdmitFor` require room for at least 2,132 bytes
  before each metered admission (2,048-byte tunnel message plus 84 bytes
  of framing). Larger frames must fit in full. Only actual size is held.
  A smaller remainder stops even tiny probes until credit returns. This
  avoids advertising a relay that can only forward small packets.

Local `relay.allowance` reports the stored UTC hour since the Unix epoch,
byte limit (zero for pause-only), charged, pending and reserved bytes,
policy reason and any active pause deadline.
Disabled, stopped and missing or expired membership take precedence over
policy reasons such as `paused`, `limit`, `reserving`, `clock` and `storage`.
Readiness still requires recent registration. An unconfirmed running
member or valid restored cache can still serve under existing membership
rules. Status is a snapshot and byte counters can briefly lag settlement.

Only the willingness bit travels to peers in authenticated Pong replies.
Each reply checks current policy, including expiry. Active direct paths
normally probe every two seconds. Fresh refusals invalidate relay routes
through the existing probe ordering logic. Packet loss can delay discovery
and there is no guarantee of another path. The two-relay simnet test
blocks client-to-client UDP, disables coordinator relay and checks data
delivery through a backup after pause or cap exhaustion. It also checks
direct traffic to and from the refusing node.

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
