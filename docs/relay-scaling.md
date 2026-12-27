# Member relay scaling fixture

Refs #37. The baseline runs the willingness selector at `3737fb0f8b2692a440b6514be38c9b672cd934b1` with the test-only fixture in `f1707ea0f70392be5d9190fc97598b77cf4cfd17`. The selector and dependencies are unchanged. Use the fixture commit as BASE for comparisons. There is no optimized result yet.

## Reproduce

Run from the repository root on macOS or Linux with cached modules. The smoke test is part of the normal suite. The full measurement is opt-in and excludes other tests, the race detector and cached results.

```sh
export GOPROXY=off GOTOOLCHAIN=local
go test -race ./internal/node -run '^TestRelayScaleSmoke$' -count=1 -v
VLAN_RELAY_SCALE=1 GOMAXPROCS=1 go test ./internal/node -run '^TestRelayScaleBaseline$' -count=1 -timeout=3m -v
```

For a comparison run both revisions on the same idle host with the same Go toolchain and environment. Record both commit IDs and check `git diff BASE CANDIDATE -- go.mod go.sum internal/node/relay_scale_test.go internal/node/relay_scale_unix_test.go internal/simnet` before comparing. Keep these files identical. Repeat paired runs to assess variability before drawing performance conclusions.

## Workload and accounting

- One member runs `Node.Run`. The other N−1 simulated members run the real receive loop, authentication, replies and forwarding. Their direct links are pinned up for the run with a synthetic future last-pong time. Only member 0 measures and selects paths. No coordinator, mailbox, physical sockets, real WireGuard session or background scans from responders. Membership and channels are provisioned in memory. These numbers describe one selector's workload. They cannot be multiplied by N to estimate a fleet.
- All members are willing during measurement. Open simnet hosts use port 1000. From one-based host a to b, delay is 5 ms + (70a + b) µs. This spreads return bursts across virtual instants. No loss is configured outside explicit cuts. Identities, probe transactions, map order and scheduling are not seeded. JSON transaction widths can change byte counts slightly.
- After 65.25 simulated seconds, count 60 seconds of idle control traffic. TX counts writes at the selector, RX counts reads there. The all-hops counter counts each datagram sent anywhere once, including requests, forwarding and replies. It already includes selector traffic. A direct round trip costs two datagrams and a relayed round trip costs four. Bytes are UDP payload including VLAN framing, excluding IP and UDP headers. Warm-up, failures and recovery are outside this window.
- CPU is the test process's user plus system time from `getrusage`, including simnet, responders, counters and GC. Wall time uses the kernel monotonic clock. Both measure the same idle window. A separate diagnostic after recovery primes one tick, then measures CPU for 200 maintenance ticks at one frozen virtual instant and checks that they send nothing. This includes selection and bookkeeping. It does not estimate natural tick frequency or count candidate visits.
- For each size, cut both directions between members 0 and 1 on 20 occasions in the same mesh. Start at the end of idle plus 85 s × trial (0–19) plus a 0–1999 ms offset from Go rand/v2 PCG(37, 1), reset per size. Verify live direct routes before each cut. Send tagged 64-byte synthetic tunnel data immediately and every 50 ms. Stop at the destination callback for the current tag with authenticated relay framing, matching origin and no direct address. Restore immediately. A 5 s timeout fails the run. The p95 is the 19th sorted delay, a small descriptive sample with recovery history retained.
- The separate five-member smoke test mutes one relay, lets another sleep past its advertisement lifetime, verifies delivery through the remaining slower relay and checks delivery and selection after the faster relay returns. Those impairments are excluded from the timing table.

## Baseline observation

One run on darwin/arm64 with Go 1.27.5 and GOMAXPROCS=1. Each cell under TX, RX and all hops gives packets / bytes per simulated minute. Rates are calculated from TX alone.

| Members | TX | RX | All hops | TX packets/s | TX bytes/s |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 5 | 132 / 13359 | 132 / 15075 | 288 / 33132 | 2.2 | 222.65 |
| 20 | 912 / 117420 | 912 / 129276 | 2508 / 380710 | 15.2 | 1957.00 |
| 70 | 6762 / 1079973 | 6762 / 1167879 | 22908 / 4086222 | 112.7 | 17999.55 |

| Members | Relay entries at idle end | Idle process CPU (ms) | Idle wall (ms) | 200 fixed ticks CPU (ms) | Delivered / trials | p95 (simulated s) |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 5 | 12 | 2.470 | 2.466 | 0.359 | 20 / 20 | 1.260285 |
| 20 | 342 | 9.635 | 9.653 | 4.490 | 20 / 20 | 1.260285 |
| 70 | 4692 | 111.941 | 111.872 | 51.378 | 20 / 20 | 1.260285 |

In this baseline the selector retains (N−1)(N−2) ordered destination/relay entries. The idle counts match 30 direct probes per peer plus one probe per ordered pair. For 70 members that is 2070 direct and 4692 relayed probes, consistent with 2 × 2070 + 4 × 4692 = 22908 hop transmissions. `maintain` still walks the peer map for each destination even when no probe is due. Compare fixed-time CPU and actual traffic separately.

The matching p95 values describe this run only. A 50 ms send cadence limits resolution, and 20 trials do not characterize rare stalls. Process CPU includes all threads and can slightly exceed wall time. The short idle CPU samples, especially at five members, are noisy.

## Bounded member probes (Refs #37)

The comparison uses the merged fixture on both revisions. Use the following BASE in place of the original fixture commit above if working from a squash checkout. The fixture, simnet and dependencies have identical contents. Run the test command separately at each revision.

```sh
BASE=307b1aa701bc145783f8428e36e25e2a7359cca6
CANDIDATE=903c7bae148cfb2d30477f08618f7d3494d858b1
git diff --exit-code "$BASE" "$CANDIDATE" -- go.mod go.sum internal/node/relay_scale_test.go internal/node/relay_scale_unix_test.go internal/simnet
export GOPROXY=off GOTOOLCHAIN=local
VLAN_RELAY_SCALE=1 GOMAXPROCS=1 go test ./internal/node -run '^TestRelayScaleBaseline$' -count=3 -timeout=3m -v
```

Go 1.27.5, darwin/arm64. Three repetitions in one process per revision, baseline first, with the topology, PCG seed, warm-up and windows above. Each column reports its own median. Packet and UDP payload byte counts are per simulated minute. The last column is the selector's outgoing rate. Each run had balanced TX and RX packet counts.

| Revision and members | TX packets / bytes | RX packets / bytes | All hops packets / bytes | TX packets/s / bytes/s |
| --- | ---: | ---: | ---: | ---: |
| Base 5 | 132 / 13357 | 132 / 15073 | 288 / 33122 | 2.20 / 222.62 |
| Base 20 | 912 / 117453 | 912 / 129309 | 2508 / 380752 | 15.20 / 1957.55 |
| Base 70 | 6762 / 1079947 | 6762 / 1167853 | 22908 / 4086138 | 112.70 / 17999.12 |
| Bounded 5 | 157 / 18094 | 157 / 20135 | 388 / 52724 | 2.62 / 301.57 |
| Bounded 20 | 874 / 110245 | 874 / 121607 | 2356 / 350956 | 14.57 / 1837.42 |
| Bounded 70 | 3174 / 400388 | 3174 / 441650 | 8556 / 1274578 | 52.90 / 6673.13 |

CPU includes the entire simulation process. Parentheses show the min–max of the three idle CPU observations. Each delivery cell gives the three separate run p95s in seconds, in run order. All 20 cuts per size per repetition delivered tagged relayed data before timeout (360/360 across both revisions).

| Revision and members | Relay entries | Idle CPU ms (range) | Idle wall ms | 200 fixed ticks CPU ms | Delivery p95s (simulated s) |
| --- | ---: | ---: | ---: | ---: | --- |
| Base 5 | 12 | 0.995 (0.982–2.843) | 0.994 | 0.359 | 1.210285, 1.260285, 1.260285 |
| Base 20 | 342 | 9.616 (9.595–9.914) | 9.638 | 4.447 | 1.210285, 1.210285, 1.210285 |
| Base 70 | 4692 | 114.891 (111.491–115.327) | 114.872 | 51.394 | 1.210285, 1.210285, 1.260285 |
| Bounded 5 | 12 | 1.287 (1.236–2.219) | 1.278 | 0.386 | 1.210285, 1.210285, 1.210285 |
| Bounded 20 | 152 | 7.147 (7.116–7.510) | 7.165 | 2.253 | 1.210285, 1.210285, 1.210285 |
| Bounded 70 | 552 | 28.410 (28.248–29.913) | 28.423 | 8.476 | 1.210285, 1.210285, 1.210285 |

At 70 members, median TX bytes fell 62.9%, all-hop bytes 68.8%, idle process CPU 75.3% and fixed-tick CPU 83.5%. At 20 members the TX byte saving was 6.1%. At five members TX bytes **increased 35.5%** because refreshing one backup every eight seconds costs more than checking three alternatives once a minute. CPU ranges overlap at five members. These short runs include scheduler and GC noise. The p95 differences fit within one send interval.

The 60 s idle window samples part of a rotation. A healthy 70-member mesh with one stable backup and 67 alternatives can take about 536 s to visit them all. A newly faster route can therefore wait longer for discovery. The failover sample measures delivery with many viable relays and does not establish a bound for a single working relay hidden among silent alternatives. See [relay selection](design.md#8-relaying-through-other-nodes) for the accelerated search and storage limits.

### Retry and eviction follow-up

The initial bounded results above predate the overdue backup retry and the preference for evicting unavailable spares. The following repeat uses the same baseline and command with the revised candidate (set `CANDIDATE=perf/bounded-relay-probes`, GitHub `refs/pull/92/head`). Verify the scheduler with `git rev-parse "${CANDIDATE}:internal/node/relay_probes.go"` against blob `10c24985ef33c18928474a4e5c818e18ef6e819c`. All nine runs delivered 20/20 with p95 1.210285 s. These are three repetitions per size, with the same noise limitations.

| Members | TX packets / bytes | RX packets / bytes | All hops packets / bytes | TX packets/s / bytes/s | Idle CPU ms (range) | Wall ms | 200 ticks CPU ms |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 5 | 157 / 18104 | 157 / 20145 | 388 / 52758 | 2.62 / 301.73 | 1.269 (1.241–1.611) | 1.270 | 0.386 |
| 20 | 874 / 110230 | 874 / 121592 | 2356 / 350920 | 14.57 / 1837.17 | 7.304 (7.243–7.541) | 7.323 | 2.261 |
| 70 | 3174 / 400330 | 3174 / 441592 | 8556 / 1274456 | 52.90 / 6672.17 | 28.284 (27.865–28.578) | 28.290 | 8.403 |
