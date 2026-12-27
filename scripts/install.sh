#!/bin/sh
# Installs or updates vlan on macOS and Linux:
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
	uid=$(id -u)
	mode=system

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
	if [ "$mode" = check ]; then
		say "Checking permission to install a system service. sudo may ask for your password."
		if can_install; then
			mode=system
			check_systemd
		else
			use_home
		fi
	elif [ "$mode" = system ] && [ "$uid" != 0 ]; then
		say "Installing the service needs administrator rights, so sudo may ask for your password."
	fi
	if [ "$mode" = user ]; then
		say "Using a userspace node for your account. Connect with vlan nc DEVICE PORT."
		say "Without user systemd the built-in supervisor needs /etc/machine-id. Check vlan logs if the node stops."
	elif [ "$os" = linux ]; then
		say "Using the system service."
	fi

	if [ -z "$installed" ]; then
		# Its output is about the steps that this script does itself.
		set -- "$join"
		if [ "$mode" = user ]; then set -- "$@" -userspace; fi
		(cd "$tmp" && ./vlan init node "$@" >/dev/null) || die "cannot create the configuration; nothing was installed"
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

use_home() {
	[ "$uid" != 0 ] || die "a user node already exists; run this as its owner without sudo"
	case ${HOME:-} in
	/*) ;;
	*) die "a user node needs an absolute HOME directory" ;;
	esac
	mode=user
	roles=node
	config_dir=$HOME/.config/vlan
}

# Prefer an installed service over a saved configuration. Never guess
# which identity to use when both scopes would be updated or restored.
find_user_node() {
	[ -n "${HOME:-}" ] || return 0
	user_dir=$HOME/.config/vlan
	unit=$HOME/.config/systemd/user/vlan.service
	if [ -e "$user_dir/daemon" ]; then unit=$user_dir/daemon; fi
	if [ ! -e "$unit" ] && [ ! -e "$user_dir/node.json" ] && [ ! -e "$user_dir/node.key" ]; then
		return 0
	fi
	if [ -e "$ROOT/etc/systemd/system/vlan.service" ] ||
		{ [ -z "$restore" ] && [ -e "$ROOT/etc/systemd/system/vlan-server.service" ]; }; then
		[ ! -e "$unit" ] && [ -z "$restore" ] && return 0
		die "both user and system services found; update them separately with vlan update"
	fi
	if [ "$restore" = node ] && [ -e "$config_dir/node.json" ]; then
		die "both user and system node configurations found; specify the configuration with vlan service install"
	fi
	[ -f "$user_dir/node.json" ] || die "missing $user_dir/node.json; keep the existing key and check the configuration"
	use_home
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
	if [ "$os" = linux ] && [ "$restore" != server ]; then
		find_user_node
	fi
	saved=
	for role in $roles; do
		case $os-$role in
		darwin-node) definition=$ROOT/Library/LaunchDaemons/io.github.zephyr-zdz.vlan.plist ;;
		linux-node) definition=$ROOT/etc/systemd/system/vlan.service ;;
		linux-server) definition=$ROOT/etc/systemd/system/vlan-server.service ;;
		esac
		if [ "$mode" = user ]; then definition=$unit; fi
		if [ -n "$restore" ] && [ "$restore" != "$role" ]; then
			continue
		fi
		if [ -e "$definition" ] || [ -n "$restore" ]; then
			[ -f "$config_dir/$role.json" ] || die "missing $config_dir/$role.json"
			installed="$installed $role"
		elif [ -e "$config_dir/$role.json" ]; then
			saved=$role
			say "Found a saved $role configuration. To restore it, run: curl -fsSL $BASE_URL/install.sh | sh -s -- restore-$role"
		elif [ "$os" = linux ] && [ -e "$config_dir/$role.key" ]; then
			die "found $config_dir/$role.key without a configuration; nothing was changed"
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
	if [ "$mode" = user ]; then return; fi
	if [ "$os" = linux ] && [ "$uid" != 0 ] && [ -z "$installed" ]; then
		if command -v sudo >/dev/null; then mode=check; else use_home; fi
		return
	fi
	if [ "$uid" != 0 ] && ! command -v sudo >/dev/null; then
		die "installing the service needs root rights, and there is no sudo; run this as root"
	fi
	if [ "$os" = linux ]; then check_systemd; fi
}

check_systemd() {
	if ! command -v systemctl >/dev/null || [ ! -d "$ROOT/run/systemd/system" ]; then
		die "the system service needs a Linux that runs systemd. For a fresh user node, run vlan init node SERVER-KEY@ADDRESS -userspace and vlan service install node -user without sudo."
	fi
}

# Ask about the exact verified executable and arguments without running
# them. A password requirement or an expired timestamp is not a denial.
can_install() {
	set -- -l -- "$tmp/vlan" service install node -config "$tmp/node.json"
	for check in initial prompt policy retry; do
		case $check in
		initial | retry)
			if reply=$(sudo -n "$@" 2>&1); then return 0; else status=$?; fi ;;
		prompt)
			if reply=$(sudo "$@" 2>&1); then return 0; else status=$?; fi ;;
		policy)
			# A command listing can fail silently. Confirm that policy can
			# be listed without prompting before checking the command again.
			if reply=$(sudo -n -l 2>&1); then continue; else status=$?; fi ;;
		esac
		[ "$status" = 1 ] || break
		case $reply in
		*"no password was provided"* | *"incorrect password"* | *"authentication failure"*) break ;;
		*" is not in the sudoers file"* | *" is not allowed to run sudo "* | \
		*" may not run sudo "* | *" is not allowed to execute "*) return 1 ;;
		esac
		case $check in
		initial) continue ;;
		prompt) [ -z "$reply" ] || break ;;
		policy) break ;;
		retry) [ -n "$reply" ] || return 1 ;;
		esac
	done
	die "could not confirm sudo permission; check with sudo -v or install a user node explicitly. Nothing was installed."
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
	if [ "$mode" = user ]; then
		"$tmp/vlan" service install node -config "$2" -user ||
			die "installing the user node failed; check user systemd or /etc/machine-id and the message above"
		return
	fi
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
