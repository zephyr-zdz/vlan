# Private HTTPS cold-start lab

The [UDP outage experiment](udp-unavailable.md) left fresh clients unable
to register. Can two enrolled clients with no UDP transport register and
exchange protected packets through one private coordinator?

Run only the [opt-in tests](../internal/tunnel/private_registration_test.go)
with cached dependencies:

```sh
GOPROXY=off GOTOOLCHAIN=local VLAN_TEST_PRIVATE_HTTPS=1 go test -race -count=1 -timeout=60s -run '^TestPrivateHTTPS' -v ./internal/tunnel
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

Only the real coordinator handles registration and relaying. The outer
sender check filters mismatches before the coordinator authenticates the
envelope. The production compact roster stays unchanged. Both nodes must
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
All four writers share a 4 MiB cap.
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

One local race run on Go 1.27.5, darwin/arm64. Wall time starts before
certificate creation. Ready requires both registered nodes with server
paths. Delivery requires sequential, byte-matched application packets
at both fake TUNs through the production WireGuard tunnel.

| Independent run | Ready | Both delivered | Final TLS bytes up / down |
| --- | ---: | ---: | ---: |
| Fresh | 110.6 ms | 165.3 ms | 8,529 / 8,881 |
| Full rebuild | 111.3 ms | 166.5 ms | 8,529 / 8,881 |

Each session delivered 2/2. These local timings and byte counts vary with
scheduling, polling and fresh credentials. The transport and reason in the
test log describe the fixture only. This does not measure field demand,
Internet latency, simultaneous startup traffic or service-level readiness.

Keep this test-only. A mixed UDP/HTTPS pair, selective revocation while
other sessions survive, live coordinator restart, prolonged overload,
loss and p95 measurements, separate control and payload costs, and a
bounded return to direct UDP remain open. No shipping fallback, automatic
transport selection or deployment is proposed.
