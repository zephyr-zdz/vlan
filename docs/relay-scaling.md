# Member relay scaling fixture

Refs #37. The baseline runs the willingness selector at `3737fb0f8b2692a440b6514be38c9b672cd934b1` with the test-only fixture in `f1707ea0f70392be5d9190fc97598b77cf4cfd17`. The selector and dependencies are unchanged. Use the fixture commit as BASE for comparisons.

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

```sh
BASE=9288c19aedb07bd19124af6fb0b5fc8ec8a3993e
CANDIDATE=6f41cd1c47e448b22bbffe3ea8e9a6df968da4bf
git diff --exit-code "$BASE" "$CANDIDATE" -- go.mod go.sum internal/node/relay_scale_test.go internal/node/relay_scale_unix_test.go internal/simnet
export GOPROXY=off GOTOOLCHAIN=local
VLAN_RELAY_SCALE=1 GOMAXPROCS=1 go test ./internal/node -run '^TestRelayScaleBaseline$' -count=3 -timeout=3m -v
```

Run at each revision. Both include #91 and #90 with identical #89 fixtures and dependencies. For the local baseline I used Go's `-overlay=base37.json` to substitute BASE's `internal/node/node.go` and omit the three scheduler-specific files (relay_probes.go, relay_probes_test.go and relay_tail_test.go). The candidate ran without an overlay. Go 1.27.5 on darwin/arm64, baseline first, three repetitions per revision in one process per revision. Same seed, topology and windows as above. Each column gives its own median. Counts are packets / UDP payload bytes per simulated minute.

| Members | TX | RX | All hops | TX packets/s / bytes/s |
| --- | ---: | ---: | ---: | ---: |
| Base 5 | 132 / 13355 | 132 / 15071 | 288 / 33130 | 2.20 / 222.58 |
| Base 20 | 912 / 117433 | 912 / 129289 | 2508 / 380686 | 15.20 / 1957.22 |
| Base 70 | 6762 / 1079936 | 6762 / 1167842 | 22908 / 4086114 | 112.70 / 17998.93 |
| Bounded 5 | 144 / 15638 | 144 / 17510 | 336 / 42560 | 2.40 / 260.63 |
| Bounded 20 | 836 / 103065 | 836 / 113933 | 2204 / 321218 | 13.93 / 1717.75 |
| Bounded 70 | 3036 / 374190 | 3036 / 413658 | 8004 / 1166250 | 50.60 / 6236.50 |

| Members | Entries | Idle process CPU ms (range) | Idle wall ms | 200 ticks CPU ms |
| --- | ---: | ---: | ---: | ---: |
| Base 5 | 12 | 0.988 (0.987–1.238) | 0.987 | 0.352 |
| Base 20 | 342 | 9.744 (9.481–10.180) | 9.760 | 4.449 |
| Base 70 | 4692 | 114.514 (111.624–116.496) | 114.522 | 51.855 |
| Bounded 5 | 12 | 1.165 (1.132–1.410) | 1.165 | 0.380 |
| Bounded 20 | 152 | 7.028 (6.988–7.113) | 7.046 | 2.411 |
| Bounded 70 | 552 | 27.369 (27.060–27.692) | 27.381 | 8.848 |

All 360 trials delivered within 5 s. At each size the three baseline p95s were 1.260285, 1.210285 and 1.260285 simulated seconds. Every candidate p95 was 1.210285 s. Differences fit within one send interval. The short CPU samples include scheduling and GC noise, with overlapping ranges at five members.

At five members the previous separate refresh and exploration schedules (`bd8ac2dc7c92`) cost 157 TX packets / 18104 B per minute (120 direct and 37 relay). Sharing the budget cuts relay probes to 24. BASE used 12. The remaining increase is 2283 B/min (+17.1%, about 38 B/s), plus forwarding and return traffic. Three probes per destination per minute cannot keep a measured backup continuously live under the strict 12 s expiry. Six at 10 s intervals leave 2 s for delays and retry. The small-mesh test checks live evidence every 500 ms and a full rotation. It makes no claim of faster typical delivery.

TX bytes fell 12.2% at 20 and 65.4% at 70. The idle window samples part of a rotation. With one stable backup and 67 alternatives, checking one every 8 s can take 536 s to revisit a newly improved alternative.

### Last working second hop

```sh
VLAN_RELAY_SCALE=1 GOMAXPROCS=1 go test ./internal/node -run '^Test(SmallRelayBudget|RelayLastHop)$' -count=3 -timeout=90s -v
```

Separate diagnostic using the same 70-member responders. Isolate member 1 from all other responders for 15.25 s, then cut its direct link to the selector and allow only the last of 68 reachable first hops in cursor order to reach it. Count authenticated outbound relay Pings for that destination until the first tagged relay DATA callback. Send DATA every 50 ms. At 40 ms end-to-end probe RTT, delivery took 5.27–5.32 s and 76 probes. At 2.8 s RTT it took 9.35–9.40 s and 130 probes. Zero failures in three trials per RTT. A fresh direct Ping after restoration produced direct proof within 50 ms in both cases.

At 20 members the same cut starts with a full table and the cursor set to an untracked winner (rank 18). Three runs each delivered in 1.77 s / 20 probes and 5.85–5.90 s / 43 probes respectively. Other runs may vary with key order. Cold search reserves a slot when possible. If every spare is protected, pause spare refreshes while probing new candidates so short rotations cannot keep all slots occupied. BASE has no rotation, so these last-hop figures describe the candidate only.

Before allowing first probes to wait outside the path table (`4212d2923845`), the corresponding results were 26.82 s / 68 probes and 30.95–31.00 s / 77 probes. Faster cold search costs more traffic during a confirmed outage. The eight-path history stays bounded. Up to 56 additional transactions per destination can overlap for 3 s. Replies can reclaim expired spares. A fully protected table can defer a later alternative to another rotation.

The last-hop test runs in CI with a limit of 6 s plus 1.5 probe RTTs (probe round trip and one-way DATA). It checks pending transactions, winner rank and measured RTT. The normal five-second fixture uses many viable alternatives and retains its original timeout. Neither scenario establishes a worst-case bound under loss or membership churn.

### Startup without a direct path

Run `VLAN_RELAY_SCALE=1 GOMAXPROCS=1 go test ./internal/node -run '^TestRelayOnlyStartup$' -count=3 -timeout=90s -v` on the candidate. Use the same BASE overlay above, keeping relay_startup_test.go, to compare. From startup only the cyclic predecessor of the destination (last of 68 in a stable rotation) can forward to it. Both legs take 10 ms each way. There is no coordinator relay. Send tagged DATA every 50 ms from startup or wait until the route appears before sending. Measure from startup through the authenticated callback in both cases.

All three repetitions gave 0.57 s on BASE in both cases. BASE tries all relays together. Bounded search took 5.77 s both ways. Before adding the initial burst (`ef1a3bf1506e`), waiting for reachability took 28.07 s. The remaining 5.20 s startup penalty reflects the limit of eight attempts per half second. Initial discovery and renewed demand each use a 10 s window, with starts spaced at least one minute apart per destination. Concurrent outages can still cause a large burst of up to 16 explorations/s per affected destination.
