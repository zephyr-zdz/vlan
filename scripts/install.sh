#!/bin/sh
# Installs or updates vlan on macOS and on Linux with systemd:
#
#   curl -fsSL BASE-URL/install.sh | sh
#   curl -fsSL BASE-URL/install.sh | sh -s -- SERVER-KEY@ADDRESS
#
# This is a template. scripts/publish.sh fills in BASE_URL and JOIN.

{ # The shell runs nothing before it has read the closing brace on the last line.

BASE_URL=''
JOIN=''
ROOT='' # only the tests change this

# Limits for downloads, in seconds: for all attempts together, and for a connection over
# which almost nothing arrives.
SUMS_TIME=120
PROGRAM_TIME=900
STALL_TIME=30
RETRY_DELAY=2

set -eu

main() {
	LC_ALL=C
	export LC_ALL
	case $BASE_URL in
	http://* | https://*) ;;
	*) die "this is only the template; scripts/publish.sh creates the real one" ;;
	esac
	[ $# -le 1 ] || die "too many arguments; the only one is SERVER-KEY@ADDRESS"
	join=${1:-$JOIN}

	find_platform
	find_installed "${1:-}"
	if [ -n "$installed" ]; then
		if [ $# -gt 0 ] && [ -z "$restore" ]; then
			say "This machine is set up already and keeps its configuration; the argument is not used."
		fi
	elif [ -z "$join" ]; then
		explain_join
		exit 1
	else
		check_join
	fi
	check_tools

	# The directory will hold a private key, so nobody else may look into it.
	umask 077
	tmp=
	trap cleanup EXIT
	trap 'exit 1' HUP INT PIPE TERM
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/vlan-install.XXXXXXXXXX")
	download

	if [ -z "$installed" ]; then
		# Its output is about the steps that this script does itself.
		(cd "$tmp" && ./vlan init node "$join" >/dev/null) || die "cannot create the configuration; nothing was installed"
	fi
	if [ "$(id -u)" != 0 ]; then
		say "Installing the service needs administrator rights, so sudo may ask for your password."
	fi
	if [ -z "$installed" ]; then
		say "Installing the node. A new device waits about 15 seconds for the server."
		# This ends with the command that lets the device in on the VPS.
		install_service node "$tmp/node.json"
	fi
	for role in $installed; do
		say "Updating the $role."
		install_service "$role" "$config_dir/$role.json"
	done
}

say() { printf '%s\n' "$*"; }

die() {
	printf 'install.sh: %s\n' "$*" >&2
	exit 1
}

cleanup() {
	if [ -n "$tmp" ]; then
		rm -rf "$tmp"
	fi
}

# find_platform sets the name of the program to download, the directory of the
# installed configuration and the services that this system can run.
find_platform() {
	system=$(uname -s)
	machine=$(uname -m)
	case $system in
	Darwin)
		os=darwin
		config_dir="$ROOT/Library/Application Support/vlan"
		roles=node
		# A shell under Rosetta sees an Intel processor.
		if [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
			machine=arm64
		fi
		;;
	Linux)
		os=linux
		config_dir=$ROOT/etc/vlan
		# The server comes first, because the node needs it to connect.
		roles='server node'
		# Without a running systemd the installation would stop halfway.
		if ! command -v systemctl >/dev/null || [ ! -d "$ROOT/run/systemd/system" ]; then
			die "this needs a Linux that runs systemd"
		fi
		;;
	*) die "$system is not supported; this installer is for macOS and Linux" ;;
	esac
	case $machine in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "the processor type $machine is not supported, only amd64 and arm64" ;;
	esac
	program=vlan-$os-$arch
	ui=vlan-ui-$os-$arch
}

# Uninstall leaves the configuration and key behind. Only restore them on request.
find_installed() {
	if [ -d "$config_dir" ] && [ ! -x "$config_dir" ]; then
		die "only root can look into $config_dir; run this again as root, with \"| sudo sh\" at the end"
	fi
	installed=
	restore=
	case $1 in
	restore-node) restore=node ;;
	restore-server) [ "$os" = linux ] || die "only Linux supports the server"; restore=server ;;
	esac
	saved=
	for role in $roles; do
		case $os-$role in
		darwin-node) definition=$ROOT/Library/LaunchDaemons/io.github.zephyr-zdz.vlan.plist ;;
		linux-node) definition=$ROOT/etc/systemd/system/vlan.service ;;
		linux-server) definition=$ROOT/etc/systemd/system/vlan-server.service ;;
		esac
		if [ -n "$restore" ] && [ "$restore" != "$role" ]; then
			continue
		fi
		if [ -e "$definition" ] || [ -n "$restore" ]; then
			[ -f "$config_dir/$role.json" ] || die "missing $config_dir/$role.json"
			installed="$installed $role"
		elif [ -e "$config_dir/$role.json" ]; then
			saved=$role
			say "Found a saved $role configuration. To restore it, run: curl -fsSL $BASE_URL/install.sh | sh -s -- restore-$role"
		fi
	done
	if [ -z "$installed" ] && [ -n "$saved" ]; then
		die "no service is installed; nothing was changed"
	fi
}

explain_join() {
	cat >&2 <<EOF
vlan is not set up on this machine, and nothing was changed. To set it up, add the
key and the address of your server:

  curl -fsSL $BASE_URL/install.sh | sh -s -- SERVER-KEY@ADDRESS

"vlan init server" printed the key on the VPS. To see it there again:

  sudo vlan pubkey -key /etc/vlan/server.key
EOF
}

# check_join finds obvious mistakes before the download. vlan checks the rest.
# The first ] after ! is literal. Both brackets are allowed for IPv6 addresses.
check_join() {
	case $join in
	-* | *@*@* | *[!][A-Za-z0-9+/=@.:_-]*) ;;
	?*@?*) return 0 ;;
	esac
	die "the argument must have the form SERVER-KEY@ADDRESS"
}

check_tools() {
	command -v curl >/dev/null || die "this needs curl"
	command -v sha256sum >/dev/null || command -v shasum >/dev/null || die "this needs sha256sum or shasum"
	if [ "$(id -u)" != 0 ] && ! command -v sudo >/dev/null; then
		die "installing the service needs root rights, and there is no sudo; run this as root"
	fi
}

# download gets the program and runs it only after its checksum is right. The graphical
# front end is not published for every system.
download() {
	say "Downloading $program from $BASE_URL"
	fetch SHA256SUMS "$SUMS_TIME"
	get "$program" vlan
	if [ -n "$(checksum "$ui")" ]; then
		say "Downloading $ui"
		get "$ui" vlan-ui
	fi
	"$tmp/vlan" version || die "the program does not run; nothing was installed.
If programs may not run in ${TMPDIR:-/tmp}, set TMPDIR to another directory."
}

checksum() {
	awk -v name="$1" '$2 == name { print $1 }' "$tmp/SHA256SUMS"
}

# get downloads and checks a program, and gives it another name.
get() {
	want=$(checksum "$1")
	[ -n "$want" ] || die "SHA256SUMS has no entry for $1; nothing was installed"
	fetch "$1" "$PROGRAM_TIME"
	got=$(sha256 <"$tmp/$1")
	[ "${got%% *}" = "$want" ] || die "the checksum of $1 is wrong; nothing was installed.
If a new version is being published right now, try again in a moment."
	mv "$tmp/$1" "$tmp/$2"
	chmod 700 "$tmp/$2"
}

# fetch downloads a file within a time limit. It tries again after problems that may pass.
# The option --retry of curl is no help: with it, version 8.14.1, which is part of macOS
# 26, reports success for a file that does not exist.
fetch() {
	end=$(($(date +%s) + $2))
	attempt=1
	while :; do
		left=$((end - $(date +%s)))
		[ "$left" -gt 0 ] || break
		status=0
		# The limit on the protocol also holds for redirects.
		code=$(curl -fsSL --proto "=${BASE_URL%%:*}" --connect-timeout 20 \
			--max-time "$left" --speed-limit 1000 --speed-time "$STALL_TIME" \
			-w '%{http_code}' -o "$tmp/$1" "$BASE_URL/$1") || status=$?
		case $status:$code in
		0:*) return 0 ;;
		22:408 | 22:429 | 22:5??) ;;
		22:*) break ;;
		esac
		[ "$attempt" -lt 4 ] || break
		attempt=$((attempt + 1))
		sleep "$RETRY_DELAY"
	done
	[ "$status" != 28 ] || die "the download of $BASE_URL/$1 took too long; nothing was installed. Try again later"
	die "cannot download $BASE_URL/$1; nothing was installed"
}

sha256() {
	if command -v sha256sum >/dev/null; then
		sha256sum
	else
		shasum -a 256
	fi
}

install_service() {
	as_root "$tmp/vlan" service install "$1" -config "$2" ||
		die "installing the $1 failed; the message above says why"
}

# as_root resets the umask, because vlan creates directories that everyone has to
# be able to enter.
as_root() (
	umask 022
	if [ "$(id -u)" = 0 ]; then
		"$@"
	else
		sudo "$@"
	fi
)

# The script itself arrives on stdin, so nothing may read from there.
main "$@" </dev/null; }
