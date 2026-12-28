# Should VLAN duplicate game traffic?

**Keep the single-path selector.** In three paired runs per condition a
second copy saved 32 of 1,200 messages by 40 ms under independent 20% loss,
at 40.7% more DATA bytes. With a shared loss point it saved none. A slower
relay recovered the same 32 messages too late. The direct outage benefited
most, but even a hard cap on copies did not cap the change in session cost.

## Method

From the repository root with cached dependencies:

```sh
export GOPROXY=off GOTOOLCHAIN=local
GOMAXPROCS=1 go test -count=1 -run '^TestPathDuplication$' -timeout=45s -v ./internal/node
go test -count=1 -run '^TestCiphertextDuplicate$' -v ./internal/tunnel
```

Go 1.27.5, darwin/arm64, Apple M3. The [paired test](../internal/node/duplication_test.go)
uses virtual time and three real nodes on open simnet hosts. The coordinator
does not relay. A and B each send 200 distinct 160-byte tagged tunnel messages
at 20 ms intervals for four seconds. Each primary goes through `SendTunnel`.
A simnet tap counts actual sends, including drops, by message and hop.
The receiver checks bytes, direction and relayed origin at `OnTunnel`.
The tags stand in for encrypted DATA. The member relay authenticates and
reframes them with the production channels. No WireGuard runs in these trials.

After 30 s of warm-up, both arms verify a tagged delivery via willing member C
in each direction before starting measurement. The baseline sends no secondary
copies. The experiment immediately repeats only direct primaries via C while
both the session and that direction's proof are less than one second old.
It reserves both 244-byte hops before sending against a shared 30,000-byte
session budget. All runs with copies exhausted the usable budget after 61
copies (29,768 bytes reserved, last copy at 600 ms). There is no refund for
drops. The schedule assumes a known opportunity at the start, with no detector
or proof of independent physical links in a deployment.

Each pair uses the same PCG seed (40, 41 or 42) and message IDs, even for
A to B and odd for B to A. Each ID gets its own draw per path, independent
of send order, probes and prior losses. Model separate access links by
erasing direct DATA and the first relay hop independently. Model a shared
bottleneck by reusing the direct draw for both sends. The second hop is
lossless. This models common loss, without queues or load feedback. Direct
delay is 8 ms and each relay hop takes 13 ms (28 ms for slow). Loss applies
only to DATA except for the cut, which also drops all direct A–B traffic
in both directions from 200 ms inclusive to 2,600 ms exclusive. Only this
case disrupts probes. Scheduling can shift the exact selector transition.

## Observations

Each cell compares baseline / experiment. Counts pool three sessions per arm,
1,200 attempted unique messages. Missing means absent after a 100 ms drain.
Deadline misses include missing and first arrivals later than 40 ms. Repeats
are additional arrivals before any WireGuard deduplication.

| Loss model | Unique received | Missing | Deadline misses | Repeats | First-second p95 (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Independent 1% | 1189 / 1189 | 11 / 11 | 11 / 11 | 0 / 182 | 8 / 8 |
| Independent 20% | 976 / 1008 | 224 / 192 | 224 / 192 | 0 / 105 | 8 / 26 |
| Shared 20% | 976 / 976 | 224 / 224 | 224 / 224 | 0 / 143 | 8 / 8 |
| Independent 20%, slow | 976 / 1008 | 224 / 192 | 224 / 224 | 0 / 105 | 8 / 56 |
| Independent 5% + cut | 736 / 930 | 464 / 270 | 464 / 270 | 0 / 52 | 8 / 26 |

Nearest-rank p50 and p95 of first arrivals across each full session were both
8 ms in the first four rows and both 26 ms in the cut, in both arms. The
last column restricts this to IDs sent in the first second. All quantiles
exclude missing IDs and include late deliveries. The cut caused one primary
switch per direction in both arms, measured between consecutive sends. No
other case switched.

UDP payload bytes across all DATA hops, excluding control, proof traffic and
IP/UDP headers. Session totals below are in seed order. Peak is the largest
aligned 100 ms bin across three sessions. Relay TX counts C's outgoing bytes
across three sessions. The increase compares sums of session totals.

| Model | Baseline B/session | Experiment B/session | Peak B | Relay TX B | Increase |
| --- | --- | --- | ---: | ---: | ---: |
| Control | 64000 each | 93768, 93768, 93524 | 1600 / 6480 | 0 / 44408 | 46.4% |
| Independent | 64000 each | 89132, 90840, 90108 | 1600 / 6480 | 0 / 33428 | 40.7% |
| Shared | 64000 each | 90352, 91084, 90108 | 1600 / 6480 | 0 / 34892 | 41.4% |
| Slow | 64000 each | 89132, 90840, 90108 | 1600 / 6480 | 0 / 33428 | 40.7% |
| Cut | 138976, 139952, 139304 | 176212, 177920, 174992 | 4880 / 6480 | 165920 / 225944 | 26.5% |

In the cut, copies used 87,596 bytes across three sessions. Total traffic
grew by 110,892 bytes. Receiving relayed traffic can trigger direct checks,
so the selector can also move primary traffic onto the relay earlier.

## Separate encrypted check

The [real-time simnet check](../internal/tunnel/duplication_test.go) sends
100 UDP payload bytes through WireGuard. After successful delivery, it sends
the same 160-byte ciphertext again inside a 244-byte member relay frame.
Two matching arrivals produced one original TUN delivery. A distinct later
packet arrived and the queue stayed quiet for 500 ms. This single ordered
replay does not measure simultaneous races or application loss in the table.

No real network was used. Before considering deployment, require evidence
of independent paths, current relay consent and capacity, a measured trigger,
and limits on total traffic including selector feedback. These small samples
do not justify enabling duplication.
