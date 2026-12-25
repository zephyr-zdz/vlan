# vlan

A self-hosted virtual LAN for your own Linux, Windows and macOS machines. A VPS
introduces the machines to each other and helps them through NAT. Traffic then
goes directly between them, or through another of your machines if the direct path
is missing, lossy or much slower.

> **Status: early.** Nodes find each other, punch through NAT, relay for each other
> and choose routes by latency and loss. They do **not** carry IP traffic yet: there
> is no virtual network interface, so you cannot `ping` a virtual IP. That is the
> next milestone. See [docs/design.md](docs/design.md).

## Programs

| Program | Purpose |
| --- | --- |
| `vlan` | Headless and complete: server, node and command line. Contains no UI code. |
| `vlan-ui` | Optional graphical front end, for macOS and Windows; it also builds on Linux. |

## Build

Go 1.25 or later; there are no other dependencies.

```bash
go build -o bin/ ./cmd/...
```

Cross-compile with `GOOS` and `GOARCH`, for example:

```bash
GOOS=linux GOARCH=amd64 go build -o bin/linux/ ./cmd/vlan
```

```bash
GOOS=windows GOARCH=amd64 go build -o bin/windows/ ./cmd/...
```

## Set up

1. On the VPS and on every machine, create a key. The command prints the public
   key. The private key never leaves the machine.

   ```bash
   vlan keygen -out node.key
   ```

2. On the VPS, copy [examples/server.json](examples/server.json), list the public
   key, name and virtual IP of each machine, open the UDP port in the firewall
   (47700 by default) and start the server:

   ```bash
   vlan server -config server.json
   ```

3. On each machine, copy [examples/node.json](examples/node.json), enter the
   address and public key of the server, and start the node:

   ```bash
   vlan node -config node.json
   ```

4. Look at the result with `vlan status` or `vlan-ui`.

Paths in a configuration file are relative to that file. Restart the server after
changing its list of nodes.

### Options

| File | Field | Meaning |
| --- | --- | --- |
| `server.json` | `relay` | Let the VPS relay traffic as well. Default `false`. |
| `node.json` | `no_relay` | Do not relay for other machines. Default `false`. |
| `node.json` | `control_socket` | Socket used by `vlan status` and `vlan-ui`. Default: in the user's configuration directory. |

If two machines cannot connect directly, no third machine reaches both, and the
VPS does not relay, they have no connection. `vlan status` then shows `none`.

## Test

```bash
go test -race ./...
```

The tests simulate different NAT types, packet loss, slow routes and outages.

## Layout

| Path | Content |
| --- | --- |
| `cmd/vlan`, `cmd/vlan-ui` | The two programs |
| `internal/wire` | Identities, encryption and messages |
| `internal/coord` | Server |
| `internal/node` | Node: punching, relaying and route selection |
| `internal/control` | Local control socket |
| `internal/flow` | Splitting traffic over several paths; not in use yet |
| `internal/simnet` | Simulated network for the tests |
