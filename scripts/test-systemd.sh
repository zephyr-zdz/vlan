#!/bin/sh
# Tests the service of the server with the real systemd. It installs the service, and
# removes it at the end together with its configuration. So it only runs on a machine that
# is thrown away afterwards, such as a runner of GitHub Actions.
set -eu

[ "${GITHUB_ACTIONS:-}" = true ] || { echo "This is only for GitHub Actions; it changes the system." >&2; exit 1; }
if [ -e /etc/vlan ]; then echo "There is a server already." >&2; exit 1; fi

tmp=$(mktemp -d)
blocker=
finish() {
	status=$?
	[ -z "$blocker" ] || kill "$blocker" 2>/dev/null || true
	if [ "$status" != 0 ]; then
		sudo systemctl status vlan-server --no-pager || true
		sudo journalctl -u vlan-server --no-pager -n 40 || true
	fi
	sudo /usr/local/bin/vlan service uninstall server || true
	sudo rm -rf /etc/vlan "$tmp"
}
trap finish EXIT

fail() {
	echo "FAILED: $1" >&2
	exit 1
}

# expect runs a command that has to succeed and print a text.
expect() {
	text=$1
	shift
	"$@" >"$tmp/out" 2>&1 || { cat "$tmp/out"; fail "$*"; }
	cat "$tmp/out"
	grep -qF "$text" "$tmp/out" || fail "$* did not print: $text"
}

# refuse runs a command that has to fail and print a text.
refuse() {
	text=$1
	shift
	if "$@" >"$tmp/out" 2>&1; then
		cat "$tmp/out"
		fail "$* succeeded"
	fi
	cat "$tmp/out"
	grep -qF "$text" "$tmp/out" || fail "$* did not print: $text"
}

property() { systemctl show --property="$1" --value vlan-server; }

go build -o "$tmp/vlan" ./cmd/vlan
cd "$tmp"

echo "== Install"
./vlan init server
expect "It is running." sudo ./vlan service install server
[ "$(property Type)" = notify ] || fail "the type is $(property Type)"
[ "$(property ActiveState)" = active ] || fail "it is not active"

echo "== Change the members"
./vlan keygen -out laptop.key
expect laptop sudo vlan member add laptop "$(./vlan pubkey -key laptop.key)"
[ "$(property ActiveState)" = active ] || fail "it is not active after a change"

echo "== Another program has the port"
sudo systemctl stop vlan-server
python3 -c '
import signal, socket
s = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
s.bind(("::", 47700))
print("ready", flush=True)
signal.pause()' >"$tmp/blocker" &
blocker=$!
until grep -q ready "$tmp/blocker"; do sleep 0.1; done
refuse "vlan logs server" sudo vlan service restart server
kill "$blocker"
wait "$blocker" || true
blocker=
expect "It is running." sudo vlan service restart server

echo "== A unit from an older version"
sudo sed -i '/^Type=notify$/d; /^TimeoutStartSec=/d' /etc/systemd/system/vlan-server.service
sudo systemctl daemon-reload
# Without a type in the unit it is simple, or exec with a newer systemd.
[ "$(property Type)" != notify ] || fail "the type is still notify"
expect "It is running." sudo vlan service restart server

echo "== All is well"
