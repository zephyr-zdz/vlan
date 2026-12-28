# UDP discovery fan-out

Keep forwarding both discovery and unknown UDP game broadcasts to all reachable
peers. In this fixture the byte cost grows directly with the number of peers.
At 70 peers one 94-byte query produces 9,940 bytes before encryption. There is
no evidence here about which peers could safely be skipped. Any subscription
experiment should preserve unknown lobby discovery. Relay path duplication
needs a separate experiment.

## Reproduce

From the repository root with dependencies already cached:

```sh
export GOPROXY=off GOTOOLCHAIN=local
go test -count=1 -run '^Test(UDPFanout|ReadFansOutBroadcasts|BroadcastRateLimit|RewritesSubnetBroadcast)' ./internal/tunnel
go test -run '^$' -bench '^BenchmarkUDPFanout$' -benchmem -benchtime=150ms -count=5 -cpu=1 ./internal/tunnel
```

Go 1.27.5, darwin/arm64, Apple M3, one Go scheduler processor. The
[fixture](../internal/tunnel/fanout_test.go) is deterministic and uses no seed,
socket or real interface. The [production path](../internal/tunnel/broadcast.go)
is unchanged from `93ef82c6b4e5`. One sender at `10.77.0.2/24` uses source
port 50001. Reachable peers start at `.3` and exclude the sender. Each case
uses 94 payload bytes, 122 with UDP and IPv4 headers, 142 with the outer IPv4
header. The game announcement is synthetic and padded to match the SSDP query.

| Case | Destination | 5 peers | 20 peers | 70 peers |
| --- | --- | ---: | ---: | ---: |
| SSDP M-SEARCH | 239.255.255.250:1900 | 413.5 (407.5–719.0) | 1043 (1041–1054) | 3399 (3366–3426) |
| Game, limited | 255.255.255.255:49193 | 388.1 (385.8–392.0) | 1038 (1035–1101) | 3399 (3363–3417) |
| Game, directed | 10.77.0.255:49193 | 387.7 (387.3–388.7) | 1040 (1036–1048) | 3391 (3384–3494) |

Times are ns per admitted input, median (min–max) of five Go benchmark
estimates per cell. All 45 samples are included. These short runs on one
machine do not establish a speed ranking. The following counts per input
were the same for all three destinations at each size.

| Peers + sender | Delivered copies | Payload B | Inner IP B | Wrapped B | Heap B/op | Allocs/op |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 6 | 5 | 470 | 610 | 710 | 960 | 7 |
| 21 | 20 | 1880 | 2440 | 2840 | 3776 | 21 |
| 71 | 70 | 6580 | 8540 | 9940 | 13344 | 74 |

Payload and inner totals are calculated from copy counts. Wrapped bytes are
summed from actual output lengths. Heap columns use Go's reported per-op
averages. Timing includes a fake TUN channel, token reset, the admission check,
`lan.Read` including wrapping, draining pending copies through one reused
buffer and counting output. The callback returns a fixed slice, excluding
`Node.Reachable` locking, traversal and allocation. Tokens are replenished
by the fixture each iteration to avoid timing drops. Production admits up to
100 inputs/s sustained with a burst of 200. This benchmark gives no sustained
throughput or end-to-end latency estimate.

Delivery is checked separately via `lan.Write` and fake receiving TUNs.
Two identical inputs per case produced 570 intended deliveries in total,
one per peer per input, including the unfamiliar lobby port. The test checks
payloads, checksums and the macOS directed-to-limited rewrite. It checks for
echoes, duplicates and acceptance by an omitted peer or another subnet's
interface. An empty target list or exhausted bucket produces no copies.
A foreign subnet's directed address passes through as ordinary traffic on
read and is rejected inside a broadcast wrapper on write. The fixture assumes
correct reachability information. It cannot establish host routing isolation,
WireGuard or relay costs, network delivery, or whether a game displays a lobby.
