# Private HTTPS cold-start lab

The [UDP outage experiment](udp-unavailable.md) left fresh clients unable
to register. Can two enrolled clients with no UDP transport register and
exchange protected packets through one private coordinator?

Run only the [opt-in tests](../internal/tunnel/private_registration_test.go)
with cached dependencies:

```sh
GOPROXY=off GOTOOLCHAIN=local VLAN_TEST_PRIVATE_HTTPS=1 go test -race -count=1 -timeout=60s -run '^TestPrivateHTTPS(Admission|Bounds|Pressure|Lifetime|Restart|Cold)$' -v ./internal/tunnel
```

## What ran

Each client has one TLS 1.3 connection over an in-memory Go pipe to the same
fixed HTTPS origin. The [adapter](../internal/tunnel/private_https_test.go)
uses HTTP/1.1 POST with a response carrying at most one return datagram.
An idle client polls every 25 ms. There is no listener, socket dial, proxy,
DNS, redirect, HTTP retry or target parameter. The lab generates its CA
and leaf certificates in memory. Clients verify the server name and chain.
The server verifies the client chain and pins each leaf to one slot bound
to the full VLAN public key from the fixture's enrollment.

Only the real coordinator handles registration and relaying. For each
nonempty upload, the adapter requires a control or relay envelope with
a readable sender matching that slot. A missing or mismatched sender
rejects the upload and retires both pipes. The sender field alone proves
nothing. The coordinator still authenticates the envelope. The production
compact roster stays unchanged. Both nodes must
learn the expected full peer key and select the server relay. Peer
forwarding is disabled. The test starts without saved state or supplied
peer endpoints. Unspecified IPv4 addresses with distinct ports identify
return queues inside the lab. They can appear in coordinator observations
but fail the node's usable-endpoint filter. Consequently this does not
exercise the optional membership receipt requiring usable observations.

Each pipe allows one outstanding exchange. Each HTTP message is limited
to 3,072 bytes including a body of at most 2,048 bytes. Queues hold 16
datagrams each (one shared coordinator inbox and three queues per member).
A full queue rejects new entries. At a node or coordinator write this
returns an error to the caller. Inside an HTTP worker, overflow of the
shared coordinator inbox or a client receive queue retires **both**
connections. This conservative failure mode would disrupt healthy peers.
Each pipe direction has a 64 KiB/s token bucket with an 8 KiB burst.
All four writers share a 4 MiB cap. Insufficient tokens or session quota
immediately reject the write and terminate both pipes without waiting
for credit. A single underlying write above 8,192 bytes can never fit.
Reservations precede writes and include TLS negotiation, control, tunnel
traffic and polling. Failed writes do not refund their reservation.
Actual counts sum bytes written below TLS once per direction. No TCP/IP
overhead exists in these pipes.

A session lasts at most 120 s with 2 s I/O deadlines. Cancellation,
withdrawal or transport failure retires the entire pair. Tests check
rejected certificates, a control envelope from a different VLAN sender,
queue saturation, quota boundaries, expiry via a 500 ms parent deadline
and blocked reads. The mismatch test covers control only. We do not wait
out the full session cap or separately test the exchange timeout.
A fresh trust root rejects the retired client certificate. Restart here
means rebuilding the lab, without resuming an old queue or keeping a
live node session.

## Observations and limits

One local race run on Go 1.27.5, darwin/arm64, using the test sources
at `13168a9354b900ab56b91cdd0c4d3f4f149e4033`. Wall time starts before
certificate creation. Ready requires both registered nodes with server
paths. Delivery requires sequential, byte-matched application packets
at both fake TUNs through the production WireGuard tunnel.

| Independent run | Ready | Both delivered | Final TLS bytes up / down |
| --- | ---: | ---: | ---: |
| Fresh | 116.7 ms | 174.0 ms | 8,527 / 8,878 |
| Full rebuild | 118.7 ms | 175.7 ms | 8,531 / 8,881 |

Both rows use the same setup with fresh state. The final counter readings
after shutdown were 17,405 and 17,412 bytes respectively, equal to the
reservations in each case. Each session delivered 2/2. These local timings
and byte counts vary with scheduling, polling and fresh credentials.
The transport and reason in the
test log describe the fixture only. This does not measure field demand,
Internet latency, simultaneous startup traffic or service-level readiness.

The [recovery fixture](../internal/tunnel/https_recovery_test.go) below
extends this lab. Neither experiment activates a production transport.

## Mixed registration and recovery

Run both stages with cached dependencies:

```sh
GOPROXY=off GOTOOLCHAIN=local VLAN_TEST_PRIVATE_HTTPS=1 go test -race -count=1 -run '^TestPrivateHTTPS' -timeout=150s -v ./internal/tunnel
```

Two port-restricted simnet clients use the same real coordinator and
selector. Each client has at most one active route to the coordinator,
either simulated UDP or the private pipe. A filter drops all simulated
UDP involving an affected client. There is no random loss or seed.
The test sets the outage schedule explicitly. It never installs peer
addresses or selects a peer path. A network change calls `Node.Moved`
to request fresh registration. Readiness requires the expected observed
return address type, full peer key, assigned IP and selected path.
The test log reports the phase reason and active transport only after
matching both tagged TUN packets and checking their incoming WireGuard
DATA sources. Direct and server-relayed deliveries are distinguished.

A dual-HTTPS run also retires and recreates the private endpoint with
fresh mutual TLS credentials and new return slots. The existing managed
keys enroll again. Both running nodes must see their new slots in
registration replies and exchange fresh packets. The coordinator stays
alive. A separate withdrawal test leaves work in the HTTPS inbox, cancels
the lab, checks refusal of old reads and writes, and rejects an old slot
after re-enrollment. The new session must deliver only its own upload.
This checks transport retirement, not revocation from the managed roster.

The test tries UDP twice, waiting 250 ms and then 500 ms before the
respective trials. During each one-second registration window HTTPS is
deselected. The first trial must encounter blocked coordinator traffic and
fail to register both clients over UDP. The lab discards the suspended
queues, re-enrolls and verifies another relay exchange. The harness restores
UDP just before the second trial. After both registrations and direct
delivery, it stops the obsolete HTTPS workers and repeats the exchange
without further HTTPS spending. No application sends are attempted during
the registration gap. This bounded test schedule does not demonstrate
automatic outage detection or uninterrupted failover.

One Go 1.27.5 darwin/arm64 race run, wall-clock milliseconds to complete
a sequential pair. Cold time starts before coordinator and node startup,
after initial test CA setup. Loss and restoration times start at the
respective filter changes. The last column is cumulative from restoration,
including the first direct pair, shutdown and a second direct pair.

| Scenario | Cold pair | Pair after UDP loss | Direct after restore | After HTTPS stop |
| --- | ---: | ---: | ---: | ---: |
| UDP control | 2652.0 | — | — | — |
| A HTTPS, B UDP | 228.9 | — | 83.2 | 105.8 |
| Both HTTPS | 188.8 | — | 74.4 | 99.3 |
| Both UDP, then both HTTPS | 2648.6 | 919.5 | 5048.0 | 5071.5 |

All 15 sampled pairs delivered 2/2, including the endpoint rebuild and
three returns to relay after the first trial. Scheduling varies widely.
The UDP control took 118.5 ms in a separate targeted run. The pipe lacks
simnet's 10 ms per hop, so these numbers cannot rank the transports.
The [simultaneous first-send limitation](udp-unavailable.md) still applies.

Keep this test-only. Pair-wide shutdown on worker saturation fails closed
but disrupts healthy peers. Budgets apply per lab session and reset on
re-enrollment. Sustained backpressure, cumulative costs across restarts,
loss and p95 measurements, selective withdrawal and live coordinator
restart remain open. This supplies no evidence of deployment demand.

## Automatic registration retries in the lab

Run the [follow-up](../internal/tunnel/udp_backoff_test.go) separately:

```sh
GOPROXY=off GOTOOLCHAIN=local VLAN_TEST_PRIVATE_HTTPS=1 go test -race -count=1 -timeout=120s -run '^TestPrivateHTTPS(Backoff|SlowConsumer)$' -v ./internal/tunnel
```

Only A opts in. B stays on simulated UDP. The driver controls the packet
filter and explicit permissions. A separate test controller sees neither
the filter nor a recovery schedule. On each attempt it retires the old pipe,
selects UDP and calls Moved to clear outstanding registrations and observed
addresses. It waits one second for an authenticated registration with
a usable observation. A direct result additionally requires both nodes to
report the expected peer key, assigned IP and direct path within ten seconds.
If UDP registers but direct readiness times out, the controller stops on
UDP without a successful result or a return to relay.

On UDP registration timeout with B still registered, A opens a verified pipe. Both nodes
must confirm server relay and A must observe its new session slot. The next
probe follows after 1, 2, then 2 seconds from relay readiness. After four
failed probes the controller reports retry-limit and stays on relay until
cancellation or session loss. Each case has a 35-second controller limit.
Logs separate checking, registration, timeout, re-enrollment and retry limit
from actual receipt of distinct TUN payloads and their observed DATA source.

One local race run, wall-clock seconds from controller start through the
last sequential pair, rounded to milliseconds. Each pair checks both ways.

| A's condition | UDP attempts | Relay pairs | Direct pairs | Seconds |
| --- | ---: | ---: | ---: | ---: |
| Healthy | 1 | 0 | 1 | 2.648 |
| UDP restored after first relay pair | 2 | 1 | 1 | 2.213 |
| Restart, UDP restored after second timeout's pair | 3 | 3 | 1 | 7.450 |
| Persistent outage | 4 | 4 | 0 | 9.236 |
| Withdraw after first relay pair | 1 | 1 | 0 | 1.195 |

All 24 payloads arrived. During restart the driver revokes the pipe, stops
the coordinator and its simulated socket, then rebuilds with the same
managed roster and server identity. Both nodes and tunnels stay alive.
One explicit replacement trust set is allowed within two seconds. Both
nodes register again and exchange a pair on relay before retries resume.
The withdrawal case explicitly denies renewal and the controller exits.
Separate queue tests cover stale reads. This run does not exhaustively
model in-flight traffic at restart or send application data during probes.

A separate slow consumer drained 24 sealed frames in order at a nominal
40 ms cadence through real pipe workers, refilling the 16-frame server
inbox each round. One extra frame at capacity revoked both workers and
prevented stale reads and further writes. The pipes wrote 21,889 bytes up
and 15,979 down including setup and polling in that run. This tests bounded
queues without a coordinator consumer. Pair-wide termination still disrupts
the healthy member. Budgets reset per session, with at most five sessions
per controller run including replacement.

Keep this opt-in and test-only. The controller uses both peers' local
status and explicit restart notification. It covers cold registration
timeouts, not continuous path monitoring. Scheduling and the earlier
simultaneous-send limitation preclude field latency or reliability claims.
There is no new evidence of demand for deployment.

## Paired session measurements

The [session tests](../internal/tunnel/https_session_test.go) use the same
isolated coordinator, mutual TLS, managed keys and WireGuard tunnels.
Reproduce the measurements with cached dependencies and the explicit lab gate:

```sh
GOPROXY=off GOTOOLCHAIN=local VLAN_TEST_PRIVATE_HTTPS=1 go test -race -count=1 -timeout=100s -run '^TestPrivateHTTPS(Sessions|Drain|SlowConsumer)$' -v ./internal/tunnel
```

Each row is one fresh session on Go 1.27.5 darwin/arm64 under the race
detector. Rows identify seed / condition / number of UDP-disabled clients.
With one, A uses HTTPS and B simulated UDP. With two, both use HTTPS.
Only the erasure plan is seeded. Clean rows repeat the same control.
Each run sends a warm-up pair, then 40 unique 100-byte messages alternating
directions one at a time. Receipt requires exact bytes at the other TUN.
The test independently checks DATA source and relay origin.

In drop runs, PCG(seed, 39) permutes the 20 positions per direction,
A first. At the receiving node, after VLAN relay authentication and before
WireGuard delivery, the harness discards the first attempt at the first
three selected positions per direction. It observes each discard, waits
150 ms checking for non-delivery, then resends the same application message
once for the first two positions. The third stays lost. This synthetic
timeout starts at the discard. No transport retransmission is inferred.
A missing planned discard within one second or an unexpected ten-second
delivery timeout fails the test. There were no unexpected timeouts.

Each clean session delivered 40/40. Each drop session delivered 38/40,
with six erased attempts, six synthetic timeouts, four successful application
retries and two censored messages. Across eight sessions that is 312/320.
The loss count follows the imposed policy. Delivered-only p50 and p95 use
sorted rank ceil(p × delivered count), pooling directions within each row.
Delay spans first packet preparation through TUN verification, including
the wait and retry when applicable. The imposed wait dominates impaired p95.

Wall-clock milliseconds. Registration, relay readiness and first delivery
start before node and coordinator setup, after test certificate creation.
Registration requires both assigned IPs and observations. Readiness adds
the expected slots, peer identities and relay paths. Status sampling uses
a 10 ms ticker. Recovery starts at filter removal and includes a scheduled
250 ms wait, pipe shutdown, fresh UDP registration, direct selection and
another verified pair. The automatic 1/2/2-second backoff above is separate.

| Session | Registered | Relay ready | First | p50 | p95 | Recovery |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 7/clean/1 | 43.00 | 95.04 | 151.48 | 12.27 | 14.34 | 337.03 |
| 7/clean/2 | 48.19 | 99.75 | 142.89 | 8.49 | 19.43 | 323.75 |
| 7/drop/1 | 40.67 | 92.37 | 149.21 | 12.26 | 187.38 | 333.73 |
| 7/drop/2 | 48.73 | 100.34 | 143.53 | 16.74 | 191.32 | 313.04 |
| 19/clean/1 | 42.46 | 4562.87 | 4626.62 | 12.53 | 14.19 | 337.13 |
| 19/clean/2 | 64.97 | 115.33 | 158.97 | 12.78 | 15.32 | 322.93 |
| 19/drop/1 | 44.94 | 95.15 | 152.11 | 12.64 | 186.95 | 334.82 |
| 19/drop/2 | 69.79 | 120.05 | 164.27 | 12.96 | 187.20 | 325.59 |

The slow mixed control registered quickly but waited over four seconds
for relay readiness. Two earlier mixed controls also took about 4.54 s
to reach readiness. The cause is unconfirmed. Longer polling increases
session cost. These small samples cannot rank transports.

### Bytes per relay session

Up and down are actual pipe writes below TLS from setup through shutdown,
summed across enabled pipes. The next five columns partition their sum.
DATA counts complete relay envelopes for this workload (84 bytes plus
160 bytes of encrypted DATA). Other counts remaining tunnel envelopes,
including handshakes. Control counts remaining HTTP bodies. HTTP counts
non-body plaintext including empty polls. TLS is the residual including
setup, record overhead and any shutdown fragments. The meter separately
counts accepted plaintext from failed HTTP writes, zero in this run.
Simnet counts attempted UDP payload bytes separately through the scheduled
probe wait, before switching to direct. It excludes IP/UDP headers.
Neither column group includes the subsequent direct pair.

| Session | Up | Down | DATA | Other | Control | HTTP | TLS residual | Simnet |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 7/clean/1 | 15708 | 15552 | 10248 | 408 | 1366 | 8825 | 10413 | 12160 |
| 7/clean/2 | 31230 | 31042 | 20496 | 816 | 2716 | 17507 | 20737 | 0 |
| 7/drop/1 | 21534 | 20500 | 11224 | 408 | 1366 | 14839 | 14197 | 13136 |
| 7/drop/2 | 42884 | 40940 | 22448 | 816 | 2716 | 29535 | 28309 | 0 |
| 19/clean/1 | 39537 | 34820 | 10248 | 408 | 2139 | 35002 | 26560 | 13668 |
| 19/clean/2 | 31103 | 30940 | 20496 | 816 | 2716 | 17364 | 20651 | 0 |
| 19/drop/1 | 21913 | 20813 | 11224 | 408 | 1364 | 15268 | 14462 | 13134 |
| 19/drop/2 | 42877 | 40932 | 22448 | 816 | 2704 | 29535 | 28306 | 0 |

Each direction of a transfer crosses two relay legs. The measured DATA
totals include both warm-ups and erased attempts. In mixed sessions one
leg is in Simnet (the same DATA count as the pipe), in dual sessions both
legs are in the pipes. Four retries therefore account for 4 × 2 × 244 =
1,952 bytes already included per drop session. This is a derived subtotal.
The first row reserved 31,387 bytes and wrote 31,260. Reservations can
outlive a cancelled write. All sessions retained the 4 MiB cap and each
writer's 64 KiB/s limit with 8 KiB burst. No TCP stack, WAN loss or TCP
retransmission exists in this experiment.

The slow-consumer pair used separate runs with the same 24 paced reads.
Both reached 16 queued frames (16 × 65 = 1,040 body bytes, excluding
metadata and other queues). One overflow retired both pipes. In the
other run, draining in order and receiving a fresh frame on the same
session took 99 µs. This measures inbox recovery without a coordinator
consumer, not application recovery from session termination.

**Keep the prototype test-only.** The gated suite also covers certificate
and sender rejection, withdrawal, coordinator restart and transport status.
Production would need evidence of user demand, operator-managed enrollment,
continuous path monitoring, peer isolation under overload and realistic
network measurements. The earlier simultaneous-start failure remains open.
