# Router mapping in simnet

Run from the repository root with the Go dependencies already cached.

```sh
GOPROXY=off GOTOOLCHAIN=local go test -race -count=1 -v \
  -run '^Test(RouterConnectivity|TrialLeaseLifecycle|ForwardLifetime)$' \
  ./internal/upnp ./internal/simnet
```

## Observations

One run contains 288 pair trials. Three runs with the race detector
produced the following counts and nearest-rank times per run. Each row
uses the same 48 cases. Times are simulated milliseconds to authenticated
direct delivery in **both** directions, conditional on direct success.

| Mapping on A | Direct | Relay only | Timeout | p50 | p95 | Peak leases |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Off | 6/48 (12.5%) | 6 | 36 | 60 | 61 | 0 |
| Default UPnP | 18/48 (37.5%) | 6 | 24 | 61 | 86 | 1 |
| PCP | 24/48 (50%) | 6 | 18 | 61 | 86 | 1 |
| NAT-PMP | 24/48 (50%) | 6 | 18 | 61 | 86 | 1 |
| PCP then NAT-PMP | 30/48 (62.5%) | 6 | 12 | 85 | 86 | 1 |
| NAT-PMP then PCP | 30/48 (62.5%) | 6 | 12 | 85 | 86 | 1 |

All modes punched through two port-restricted NATs. Mapping also helped
when A was symmetric and B port-restricted, and when both were symmetric.
Two more symmetric cases offered only PCP or only NAT-PMP. Ordered
fallback covered both. Three symmetric cases never connected directly:

- A second NAT returned a shared address and provided no outer forward.
  PCP could consume a lease without publishing an endpoint.
- An upstream filter blocked even a public grant. Only this fixture
  enabled coordinator relay and every pair delivered via relay.
- No mapping protocol was supported.

Additional successes change the latency sample. The larger median with
fallback does not isolate a protocol cost. These deliberately balanced
cases provide regression evidence only. They cannot estimate deployment
rates, hardware interoperability or wall-clock handshake latency.

## Method and boundaries

Each of eight cases uses PCG(seed, 35) seeds 1, 2 and 3 (11, 5 and 10 ms
one-way delay respectively), once with A starting first and once with B
first. Starts are 2 ms apart. Simultaneous arrivals at a receiver are
spaced by 1 microsecond in send order. Identities and nonces remain fresh.
Time starts at first node launch. At 3 ms A starts its Keeper if enabled,
after registration has begun. B never maps. Discovery is stubbed and
gateway exchanges add no simulated delay. The real SOAP client uses an
in-memory HTTP transport and loopback source selection. PCP and NAT-PMP
use the real clients with a synthetic packet exchange. Simnet forwards
UDP 4660 until expiry and replies to incoming flows on that port.
Registration retains ordinary outbound NAT behavior.

The coordinator and both nodes must establish membership. Every 25 ms
each node tries to send a peer-sealed test payload via SendTunnel.
Each receiving callback opens the message with the expected peer channel
and checks its contents and source. Direct time is the later first direct
receipt. Relay deliveries cannot satisfy it. At 5 seconds a pair without
direct success counts as relay only if both directions authenticated over
relay, otherwise as a timeout. This exercises opaque tunnel transport
with wire.Channel authentication, without a WireGuard device or OS routes.

Separate virtual-clock checks count gateway writes before reply delivery
and track simultaneous grants for one interface, gateway and socket per
trial. Renewals replace the same binding. Different protocols or PCP
nonces count separately even on the same port. A four-second grant renews
after two seconds. An epoch rollback withdraws the candidate until the
new grant expires. Lost replies and late replies across a network move
hold off new writes for the full requested hour in either order. The
same port can then be used again. The measured peak was one even when
a reply was lost. Forwarding and reply-port selection also stop at
expiry or rebind. These checks cover one running owner, without restart
persistence or competing processes.
