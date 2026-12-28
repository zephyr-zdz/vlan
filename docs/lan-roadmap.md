# Self-hosted LAN decisions

This record covers one managed LAN through #137. The comparisons in #40
informed design choices only. No upstream code was imported. The fixtures
do not establish interoperability or field performance.

## What to run

- **Default.** Keep routed IPv4 (L3), UDP discovery and the existing default
  route and DNS. One coordinator admits members and exchanges addresses.
  Its data relay is off unless enabled. Members can forward by default.
  The selector compares direct UDP with paths through one relay, favors
  a working relay over switching between relays and requires proof during
  a stall. Check delivery before relying on a route. Consider more hops only
  with measured reachability gains and evidence on loops and convergence.
- **Failure and diagnosis.** UPnP cleanup follows the granting router
  (#22, #50). Moves trigger path rechecks (#34, #82, #84, #88). Failed
  cache writes are retried (#23, #52). Before an outage run
  [`vlan doctor --offline-readiness`](../README.md#if-the-vps-is-down)
  (#108). Saved membership can be up to seven days old and miss removals.
  Use `vlan status` and compare manually shared timeline clips (#33, #103,
  #107). A registration or a mapping alone cannot confirm peer delivery.
- **Opt in.** On Linux, try [PCP or NAT-PMP](router-connectivity.md)
  instead of default UPnP (#35, #98, #101). For a [private relay](private-relay.md)
  (#38, #87), verify both UDP legs. Set `no_relay` to refuse transit while
  retaining access to other relays. [Hourly limits and pause](relay-allowance.md)
  require provisioning (#19, #97, #100). Check `vlan help relay init` first.
  The older pinned relay example lacks these controls.
  For one printer or NAS use a
  [fixed TCP gateway](service-gateway.md) with coordinator and gateway consent
  and fresh grants (#36, #122, #129). A listing grants no access.
  [Linux wake](wake-helper.md) (#17, #136) requires explicit consent and
  supported hardware. Physical wake remains unverified.
- **Deferred.** No replicated coordinator state. Independent coordinators
  (#76) remain a separate plan. A cache or membership receipt cannot resolve
  conflicting rosters.

## What the measurements change

[Discovery fan-out](udp-fanout.md) (#116) stays intact. One admitted 94-byte
SSDP or unknown game payload yielded one copy per reachable recipient.
For 5, 20 and 70 recipients excluding the sender, those copies totaled
710, 2,840 and 9,940 wrapped bytes respectively before encryption.
Separate fake-interface checks saw all 570 intended deliveries across three
destinations, two inputs and all sizes. Require evidence that filtering saves
traffic without hiding unfamiliar lobbies before adding subscriptions.

[Bounded probes](relay-scaling.md) (#37, #86, #89, #92) trade cold search
time for lower idle traffic in larger networks. Here the count includes
the selector. Each column shows packets / UDP payload bytes per simulated
minute, medians of three runs with a single selector and simulated peers.

| Members | Baseline selector TX | Bounded selector TX | All hops including TX, baseline → bounded |
| ---: | ---: | ---: | ---: |
| 5 | 132 / 13,355 | 144 / 15,638 | 288 / 33,130 → 336 / 42,560 |
| 20 | 912 / 117,433 | 836 / 103,065 | 2,508 / 380,686 → 2,204 / 321,218 |
| 70 | 6,762 / 1,079,936 | 3,036 / 374,190 | 22,908 / 4,086,114 → 8,004 / 1,166,250 |

All 360 warm cuts delivered authenticated relay DATA
within 5 simulated seconds. Bounded p95 was 1.210285 s, within one 50 ms
send interval of baseline. At 70 members, median process CPU including all
responders fell from 114.514 to 27.369 ms per 60 simulated seconds of
idle time. With no direct path and only the last of 68 relays viable, startup
took 5.77 versus 0.57 simulated seconds. With one stable backup and 67
alternatives, revisiting an improved path can take 536 s. Concurrent outages
can trigger up to 16 explorations/s per affected destination.

At five members, keeping backup evidence within its 12 s lifetime costs
17.1% more bytes at the selector TX alone (~38 B/s). Including forwarding
and replies, total idle bytes rose 28.5%.

**Keep one path.** In [paired simulations](path-duplication.md) (#120), a
one-second window capped at 30,000 copy bytes under independent 20%
loss cut missing messages from 224 to 192 of 1,200, with 105 repeats
and 40.7% more DATA bytes across all hops.
For first-second sends, p95 of first arrivals rose from 8 to 26 ms. This
excludes missing messages and includes deliveries rescued by the relay.
A slower relay saved none by 40 ms. With shared loss, copies saved none
at all (+41.4% bytes). At 1% independent loss, 182 repeats saved none.
The largest gain came with 5% loss and a direct cut. Missing messages fell
from 464 to 270 at 26.5% more bytes. Relaying copies also reveals timing
and peer relationships to another member. Require measured independence,
a reliable trigger, relay consent and limits covering total cost including
selector feedback before reconsidering.

**Keep HTTPS in the lab.** A [mailbox](udp-unavailable.md) exchanges
endpoints but cannot register a cold UDP-blocked client or carry DATA.
The [private HTTPS prototype](private-https.md#paired-session-measurements)
(#39, #124, #130, #133, #135, #137) verified registration and two-way
WireGuard delivery with UDP blocked for one or both clients. Eight sessions
with sequential sends delivered 312/320 messages. Each clean session
delivered 40/40. In each impaired session the fixture erased six attempts
and retried four at the application layer, deliberately leaving two lost.
Under the race detector on in-memory pipes, wall-clock p95 for delivered
messages was 14.19–19.43 ms clean and 186.95–191.32 ms impaired, dominated
in the latter case by imposed 150 ms waits. These delays exclude startup.
One clean mixed session needed 4.56 s for relay readiness despite registering
in 42 ms. Two earlier runs also took about 4.54 s. The cause is unknown.

Below TLS the pipes carried 31,260–83,824 bytes per session
in both directions combined, excluding simulated UDP. These pipes model
neither TCP nor WAN loss. One queue overflow retired both pipes. In one race-instrumented
[backoff trial](private-https.md#automatic-registration-retries-in-the-lab),
restoring UDP after the first relay pair yielded a verified direct pair
2.213 s from controller start. Persistent outage exhausted four probes.

Before deployment require demonstrated demand on permitted networks,
managed enrollment and revocation, overload isolation and continuous
UDP recovery without access to both peers' status. Resolve simultaneous
startup misses in the UDP control and measure concurrent delivery, delay,
loss, recovery and total bytes over real links.
