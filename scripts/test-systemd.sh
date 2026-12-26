#!/bin/sh
# Tests the services of the server and of a node without root rights with the real systemd.
# It installs them, and removes them at the end together with their configuration. So it only
# runs on a machine that is thrown away afterwards, such as a runner of GitHub Actions.
set -eu

[ "${GITHUB_ACTIONS:-}" = true ] || { echo "This is only for GitHub Actions; it changes the system." >&2; exit 1; }
if [ -e /etc/vlan ] || [ -e "$HOME/.config/vlan" ]; then echo "There is a server or a node already." >&2; exit 1; fi

tmp=$(mktemp -d)
blocker=
others=
finish() {
	status=$?
	# shellcheck disable=SC2086 # a list
	[ -z "$blocker$others" ] || kill $blocker $others 2>/dev/null || true
	if [ "$status" != 0 ]; then
		sudo systemctl status vlan-server --no-pager || true
		sudo journalctl -u vlan-server --no-pager -n 40 || true
		sudo journalctl _SYSTEMD_USER_UNIT=vlan.service --no-pager -n 40 || true
	fi
	"$HOME/.local/bin/vlan" service uninstall node || true
	rm -rf "$HOME/.config/vlan"
	sudo rm -rf "/etc/systemd/system/user@$(id -u).service.d/vlan-test.conf"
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

echo "== A node without root rights"
python3 -m http.server 8099 --bind 127.0.0.1 --directory /etc/systemd >"$tmp/http" 2>&1 &
others=$!
key=$(sudo ./vlan pubkey -key /etc/vlan/server.key)
for name in lab home; do
	mkdir "$tmp/$name"
	cd "$tmp/$name"
	../vlan init node "$key@127.0.0.1" -userspace
	sudo vlan member add "$name" "$(../vlan pubkey -key node.key)"
done
cd "$tmp"
sed -i '1s/{/{ "services": [{"name": "Test", "port": 8099, "protocol": "http"}],/' lab/node.json
sed -i '1s/{/{ "control_socket": "home.sock",/' home/node.json
# Without a login there is no systemd for this user, unless lingering is on.
sudo loginctl enable-linger "$(id -un)"
for _ in $(seq 100); do
	[ ! -S "/run/user/$(id -u)/bus" ] || break
	sleep 0.1
done
expect "without a login" ./vlan service install node -user -config lab/node.json
vlan=$HOME/.local/bin/vlan
expect "vlan nc" "$vlan" status
pid=$(XDG_RUNTIME_DIR=/run/user/$(id -u) systemctl --user show --property=MainPID --value vlan)
[ "$(ps -o user= -p "$pid" | tr -d ' ')" = "$(id -un)" ] || fail "it does not run as this user"
"$vlan" node -config home/node.json >"$tmp/home.log" 2>&1 &
others="$others $!"
for _ in $(seq 100); do
	! "$vlan" doctor lab -tcp 8099 -socket home/home.sock >/dev/null 2>&1 || break
	sleep 0.2
done
request() { printf 'GET /system.conf HTTP/1.0\r\n\r\n' | "$vlan" nc lab "$1" -socket home/home.sock; }
expect "[Manager]" request 8099
refuse "refused" request 22
expect "device=home" "$vlan" logs node
expect "Restarted" "$vlan" service restart node
expect "Removed" "$vlan" service uninstall node

echo "== The systemd of the user looks for units elsewhere"
sudo mkdir -p "/etc/systemd/system/user@$(id -u).service.d"
printf '[Service]\nEnvironment=XDG_CONFIG_HOME=%s/xdg\n' "$tmp" |
	sudo tee "/etc/systemd/system/user@$(id -u).service.d/vlan-test.conf" >/dev/null
sudo systemctl daemon-reload
sudo systemctl restart "user@$(id -u)"
XDG_RUNTIME_DIR=/run/user/$(id -u)
export XDG_RUNTIME_DIR
paths=$(systemctl --user show --property=UnitPath --value)
case " $paths " in
*" $HOME/.config/systemd/user "*) fail "it still looks in ~/.config" ;;
*" $tmp/xdg/systemd/user "*) ;;
*) fail "it looks in $paths" ;;
esac
expect "without a login" ./vlan service install node -user -config lab/node.json
expect "Restarted" "$vlan" service restart node
systemctl --user is-enabled vlan || fail "it does not start by itself"
expect "Removed" "$vlan" service uninstall node
[ -z "$(find "$tmp/xdg" -name 'vlan*')" ] || fail "a link remains"

echo "== All is well"
