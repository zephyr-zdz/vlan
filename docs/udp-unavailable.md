# What remains when a client loses UDP?

Keep the current transports. A working mailbox helped two registered members
find each other after both NAT mappings changed. It could not register a fresh
node or carry a datagram for a UDP-blocked client. This establishes a gap
under a specific fault, without evidence of how often users encounter it.

## Reproduce

From the repository root with cached dependencies:

```sh
export GOPROXY=off GOTOOLCHAIN=local
VLAN_UDP_OUTAGE=1 go test -race -count=1 -run '^TestUDPUnavailable$' -parallel=6 -timeout=5m -v ./internal/tunnel
```

The [fixture](../internal/tunnel/udp_unavailable_test.go) runs two real nodes
and a private coordinator with UDP relay enabled. Ephemeral members start
without saved state or peer endpoints. The only configured address for
joining is the simulated coordinator. WireGuard connects fake TUNs on
port-restricted simnet hosts. All available hops take 10 ms one way. The
filter drops every UDP datagram to or from each affected client, including
registration, STUN, probes, direct traffic and the coordinator relay.
There is no random loss or seed. Identities and protocol randomness are fresh.

The [mail loop](../internal/node/mail.go) uses an in-memory exchange callback
and a simulated STUN responder. No DNS, HTTP, external sockets, physical
adapters or real credentials are involved. The callback checks the synthetic
sender ID and token and stores the latest sealed peer message. A separate
recipient-side check authenticates and decodes that message. Only the nodes
produce the endpoint reports. There are no LAN candidates or router mappings.
This exercises node behavior, leaving Worker hosting and TLS untested.

## Observations

Sample cold starts at 8 s. For warm cases first verify direct DATA both ways,
then apply the fault for 52 s, past the 40 s registration timeout. The longer
cases require the environment switch above. Registration counts nodes with
a recent coordinator acknowledgement. Assigned counts retained virtual IPs.
Mail shows distinct posters / readers / total endpoints in latest messages.
A read counts a reply containing peer mail, even if its endpoint list is empty.

| Condition | Registered | Assigned | Reachable directions | Mail | Delivered / submitted |
| --- | ---: | ---: | ---: | --- | ---: |
| Enabled | 2 | 2 | 2 | 0 / 0 / 0 | 2 / 2 |
| Cold, A blocked | 1 | 1 | 0 | 0 / 0 / 0 | 0 / 1 |
| Cold, both blocked | 0 | 0 | 0 | 0 / 0 / 0 | No interface |
| Warm, A blocked | 1 | 2 | 0 | 1 / 0 / 0 | 0 / 2 |
| Warm, both blocked | 0 | 2 | 0 | 2 / 2 / 0 | 0 / 2 |
| Warm, coordinator isolated, both NATs rebound | 0 | 2 | 2 | 2 / 2 / 2 | 2 / 2 |

A fresh node needs a registration reply to learn the mailbox and membership.
Restoration from a valid saved registration is a separate case outside this
test. With only A blocked after registration, B stays connected and does
not poll. With both blocked, both can read mail, but neither obtains a STUN
mapping. In the last row only the coordinator is isolated. Both old mappings
are discarded and STUN remains available. The nodes find new endpoints and
deliver directly while registration is still unavailable.

Submit one tagged virtual UDP datagram from each assigned client. For the
blocked samples observe both receiving TUNs for one second. No interface
means no attempt. For positive checks send sequentially, matching the exact
plaintext packet in each direction and recording incoming WireGuard DATA
sources. This tests delivery to the virtual interface, not an OS service.

## Recovery after removing the filter

One run on Go 1.27.5, darwin/arm64, with the race detector. Seconds from
restoration, polling status every 50 ms. Start a fresh exchange when both
registrations and paths are present. If necessary, send another pair once
both selectors choose direct. Times include scheduling and any handshake.
The last row already had working direct UDP and waits for registration.

| Condition | Both registered | First matched pair (transport) | Direct pair |
| --- | ---: | --- | ---: |
| Cold, A blocked | 1.077 | 1.128 direct | 1.128 |
| Cold, both blocked | 1.076 | 3.639 direct | 3.639 |
| Warm, A blocked | 0.515 | 1.591 relay | 7.253 |
| Warm, both blocked | 0.515 | 1.588 relay | 48.448 |
| Coordinator isolated | 0.772 | 0.796 direct | 0.796 |

An initial 20 s wait missed direct recovery after blocking both clients.
The fixture now allows 90 s for selection to include a full minute between
punch bursts. An exploratory simultaneous first send also missed one 10 s
receive deadline with UDP enabled under race instrumentation. Its cause is
unresolved. The table uses sequential transfers as in TestTunnel. These are
wall-clock observations from simnet, not latency targets or field statistics.

### Why the HTTPS lab also sends sequentially

A separate exploratory check of the enabled UDP control delivered both
ways in 4/4 sequential trials and 3/4 simultaneous trials. One simultaneous
trial missed 10 s **without** race instrumentation. All three successful
simultaneous trials took over 5 s, compared with 48–64 ms for sequential
delivery. All four simultaneous trials were slower. The root cause and
field rate remain unknown. Treating a simultaneous miss as evidence of
an HTTPS transport failure would confound the comparison.

Historical observations on the #124 sources
(`5a6d4abe3e223182c2b04b9364346e3a3aa5837f`), in milliseconds from first
submission to the second matching TUN read, rounded to 0.1 ms:

| Instrumentation | Submitted first | Sequential | Simultaneous |
| --- | --- | ---: | ---: |
| Race | A | 59.1 | 5174.8 |
| Race | B | 63.7 | 5268.1 |
| Ordinary | A | 49.1 | 5073.8 |
| Ordinary | B | 47.9 | Neither by 10 s |

The temporary overlay was removed. The command above runs the sequential
fixture only. To reconstruct the comparison, use fresh enabled pairs at
the 8 s sample with the same 10 ms one-way simnet delay and no loss.
Reverse the submission order for B. In the simultaneous variant submit
both tagged packets back to back before reading either TUN. Watch both
receivers, require exact matches and direct DATA, and enforce 10 s from
each submission. The overlay also timed transport events. Runs used four
parallel subtests, with additional delay experiments in the ordinary
batch excluded from this table. Scheduling and fresh identities vary.
These are observations, not a reproducible failure rate or a CI gate.

## Decision

Do not add a production fallback. First validate demand on networks where
the operator explicitly permits a private HTTPS service. A future loopback
prototype would need authenticated cold registration as well as data relay,
verified TLS, membership revocation, end-to-end payload protection, bounded
queues, rate and byte limits, and observable return to direct UDP. None of
those HTTPS behaviors has been implemented or measured here.

See the [subsequent private HTTPS lab](private-https.md) for an isolated
cold-start experiment. It leaves the production decision unchanged.
