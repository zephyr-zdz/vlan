# Local wake helper policy

[Wake-on-LAN](https://github.com/zephyr-zdz/vlan/issues/17) is experimental.
Only use this in an already authorized custom Linux environment. Validation
uses simulated networks and injected device calls. Physical compatibility
and wake success are unverified. The [coordinator protocol](wake-authorization.md)
requires one managed network. Multi-coordinator failover
([#76](https://github.com/zephyr-zdz/vlan/issues/76)) is outside this feature.

## Configuration

The optional fields below require an explicit foreground `-wake` on each
participating server, requester and helper. Upgrades and ordinary service
starts leave wake disabled even with an existing preview configuration.
Omit them to keep the default. Use one managed network and full member
public keys. Each list requires 1–32 entries.

- Server `wake_rules` lists distinct objects with `requester`, `helper`
  and `target`. All three must be different current members. Removing
  any of them prunes the rule in the same configuration replacement.
  Restart must succeed before a saved membership change takes effect.
- A node can have one role. `wake_requester` lists objects with `alias`,
  `helper` and `target`. The helper alone uses `wake_helper` with
  `interface`, `local_mac` and a `targets` list of objects with `alias`,
  `requester`, `target` and `target_mac`. Use unique aliases and targets,
  identical pins on both sides and lowercase colon-separated MACs.
  Protect the helper configuration and its backups as private files.

## Operator procedure

Use the same alias (such as `desktop`) on both nodes. The target runs a
compatible ordinary node with checked registration receipts. Use separate
trusted hosts and owners, one instance each. Activation requires private
`/etc/vlan` (0700), single-link owner files (0600), adjacent `server.key`
or `node.key` named exactly so, and private node state at `/var/lib/vlan`
(0700). No path overrides.

The standard installer requests 0755 for a new `/etc/vlan`. It does not
ensure the owner-only 0700 required by both helper initialization and
runtime. The helper must already have AF_PACKET raw socket permission
(CAP_NET_RAW in the governing user namespace). The default systemd node
service deliberately lacks it. Keep existing permissions and sandbox intact.
Leave wake off if unsupported. Requester and server need no extra packet
privileges.

1. Server: `vlan server -config /etc/vlan/server.json -wake`.
2. Consenting helper only: reserve state once with `vlan init wake-helper`.
3. Helper and requester: `vlan node -config /etc/vlan/node.json -wake`.
   Then run `vlan wake desktop` as the requester owner. Check
   `vlan wake -audit` locally. Require stable checked registrations and
   direct pongs younger than 12 seconds. A relay alone cannot qualify.
4. To roll back, restart without `-wake`. Preserve the helper ledger.
   Already queued frames cannot be recalled.

Use trusted bare metal and matching host sysfs, a dedicated physical LAN,
no emulation, stacking or redirection. Only PCI Ethernet class 020000,
vendor 8086, IDs 15b7 or 15b8 with driver `e1000e` qualify. Require permanent
address assignment, matching link index, carrier and up state. Reject
master, wireless and VF markers. Trust kernel reports without hardware
attestation. Device changes require review and restart. Missing state,
device or permissions disable the operation. Ordinary networking continues
with valid static configuration.

One nonblocking protocol-zero packet socket pins the selected interface
without subscribing to traffic. A single 116-byte frame uses EtherType
0x0842. No retry or capture. A switch may flood unknown unicast locally.
Link changes after the last check can cause loss.

## Trust boundary

- The operator pins one helper identity and coordinator for a managed
  roster. Each of 1–32 static rules has a distinct lowercase ASCII alias,
  target key and individual destination MAC. Each permits one requester.
  An actor may have several targets. No discovery or alias normalization.
- The peer receiver must authenticate the full sender on its own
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
  a write. The adapter must bind the selected physical Ethernet device
  by index and hardware address, verify it again at emission and send only
  to the pinned unicast MAC. No IP, multicast, broadcast or fallback.
  Some sleeping NICs cannot receive unicast.
- The payload is six FF bytes and sixteen copies of the destination MAC.
  A successful writer reports local submission only. Sent and registration observation
  are separate steps in the transport below.

## Local state and limits

Only the installed Linux node owner can run `vlan init wake-helper` to
reserve the single local slot. This is optional preparation only. It
does not start a node, inspect a NIC, send traffic or change permissions.
Success reserves state only. It does not verify packet privileges, device
eligibility or physical wake support. Even a matching NIC cannot guarantee
delivery or boot. Initialization requires a private `/etc/vlan` (0700) with
owner-only, single-link `node.json` and `node.key` (0600), a validated
`wake_helper` configuration naming exactly `node.key`, and a private
`/var/lib/vlan` (0700). No path flags or environment overrides. Use a local
filesystem with locking and directory sync. Do not copy the same helper
identity to another instance.

Creation reserves `/var/lib/vlan/wake-helper` exclusively. Even an empty
directory blocks reinitialization. A helper must use that same slot and
hold its directory lock throughout service. No automatic creation or
repair on startup. Configuration edits cannot select another ledger.
Rotation of the helper or coordinator key requires separate handling.
macOS can exercise the storage fixtures but cannot provision a helper.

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

Keep the snapshot checksum separately in a 32-byte head file. For each
charge replace the snapshot and then the head using synced private files
(0600) and a directory sync after each rename, before any delivery.
Restoring either file alone or crashing between replacements can leave
a mismatch. Keep the helper disabled pending operator review. A crash
may also leave an inert temporary file or a charge without delivery.
Never refund uncertain writes. Refuse further
delivery on persistence failure. Reject time before the latest charge,
and backwards samples within a run. Trust the OS clock and owner. There
is no external defense against owner rollback of the entire directory,
forward clock jumps or changes between unrecorded samples across reboot.

## Internal node transport

The [coordinator exchange](wake-authorization.md) and the delivery boundary
are exercised together in simnet. An opted-in Linux node uses the original registered
UDP socket for sealed control datagrams. Only the node selects a checked
coordinator or measured direct peer. No additional UDP socket or listener is opened.

The adapter makes one nonblocking send under descriptor lifetime protection.
It accepts normalized unicast IPv4 and unzoned IPv6, mapping IPv4 back on
dual-stack sockets. Loopback, link-local, unsupported families, contention,
short writes and expired or cancelled calls fail closed. No shared deadlines,
background writes or retries. A racing cancellation cannot recall a datagram
already submitted to the kernel. This adapter never emits Ethernet frames.

Each opted-in node has one role and at most 32 static aliases. Bind each
alias on both sides to the same three full keys. A checked local registration
and a successful receipt write are prerequisites. Only the coordinator can
confirm that the receipt was accepted. The sleeping target need not have a
live path. Compact membership and endpoint checks can veto an operation.
They never replace peer Channel authentication or coordinator approval.

Direct encrypted peer operations 24–27 use the measured peer endpoint.
Relay envelopes are rejected. Ask carries the 16-byte Request, 16-byte
Ticket and exact ASCII alias. After redeeming and persisting the charge,
the helper sends Accepted with Request and a fresh 16-byte challenge. The
requester echoes both in Ack. Missing or reordered acknowledgement prevents
delivery, without a refund. Only a successful local write permits Sent
to the coordinator and Written to the requester. Written carries Request
and the opaque Permit ID required for Check. Neither peer response echoes
the ticket, parties, alias, LAN mapping or denial details.

RequestWake returns the furthest confirmed stage. Unconfirmed includes
denials, unsupported peers, lost messages and unavailable paths. Accepted
alone leaves delivery unknown. Written alone leaves registration unknown.
Observed requires the coordinator's correlated evidence. No result proves
that the machine booted. Cancellation or revocation cannot recall a write
already admitted. An earlier charge can survive a failed exchange.

One call runs per node, with a four-reply buffer and a 250 ms start gate.
Writes must honor cancellation and a 250 ms deadline. Coordinator exchanges
have one second, Ack has 500 ms, helper processing has two seconds and
request setup has five seconds. Only Check polls again, at most 45 times
with increasing nonces and at least 1.2 seconds between attempts, within
90 seconds overall. Each step discards queued leftovers before sending
and checks up to eight replies within its deadline. A late one-shot
Observed cannot confirm a later poll. Observation skips ticks during
periodic registration until a new checked binding is available. A binding
reset or lock contention may end the call early. No helper callback runs
under the node lock. The helper worker is
joined during shutdown. Local filesystem sync and adapter callbacks
must finish before shutdown can complete.

## Local requester command

`vlan wake desktop` requires an opted-in Linux requester. The helper's
separate `vlan init wake-helper` cannot activate it. There is no status,
web, network or path option for submitting requests.

The owner client uses only `/var/lib/vlan/wake-requester`, a dedicated
0700 directory with trusted ancestors and single-link 0600 regular files.
Processes sharing the owner UID are trusted. The daemon holds an exclusive
directory lock. It publishes a fresh slot on startup and after consumption.
One request can claim that slot. Its private file holds a local alias,
timestamp, slot and random request ID. A crash can leave private files
behind, but old slots cannot run after restart. The alias may also appear
in shell history or process listings. Use a non-sensitive name.

Admission expires in five seconds. The node has up to 90 seconds including
observation. The client waits at most 97 seconds overall assuming responsive
local storage and output. Interrupt withdraws the request on normal exit.
The worker checks withdrawal every 100 ms. Cancellation, abrupt client death
or timeout cannot guarantee that a packet was prevented. Check before retrying.

Use `vlan wake -json desktop` for newline-delimited status and stage objects.
Progress is best effort. Only a final `written` (helper queued the local
packet) or `observed` (later authenticated registration) exits 0.
`accepted` leaves the write uncertain. `unconfirmed` groups denial, loss
and unavailability. Interrupted, cancelled or timed-out clients exit 1
even if progress was seen. No stage proves a boot.

`vlan wake -audit` reads only the last requester completion time (UTC) and
stage, with optional `-json`. A successful read exits 0 regardless of stage.
The record resets at daemon startup and may be stale after a crash.
It provides no liveness guarantee or per-target history.
