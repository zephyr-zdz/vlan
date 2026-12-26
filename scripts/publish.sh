#!/bin/sh
# Builds vlan for macOS and Linux and puts it into dist/, together with the
# installer, ready to be served inside a tailnet:
#
#   scripts/publish.sh [--allow-dirty] BASE-URL [SERVER-KEY@ADDRESS]
#
# BASE-URL is where dist/ will be served. With SERVER-KEY@ADDRESS new devices join
# that server without an argument to the installer.

set -eu

platforms='darwin-amd64 darwin-arm64 linux-amd64 linux-arm64'

main() {
	LC_ALL=C
	export LC_ALL
	allow_dirty=
	if [ "${1:-}" = --allow-dirty ]; then
		allow_dirty=yes
		shift
	fi
	if [ $# -lt 1 ] || [ $# -gt 2 ]; then
		die "usage: scripts/publish.sh [--allow-dirty] BASE-URL [SERVER-KEY@ADDRESS]"
	fi
	base=${1%/}
	join=${2:-}
	check_base
	[ $# -eq 1 ] || check_join

	root=$(cd "$(dirname "$0")/.." && pwd -P)
	dist=$root/dist
	files='SHA256SUMS install.sh'
	for platform in $platforms; do
		files="$files vlan-$platform"
	done
	check_dist
	cd "$root"
	commit=$(git rev-parse --verify HEAD)
	changes=$(git --no-optional-locks status --porcelain)
	if [ -n "$changes" ] && [ -z "$allow_dirty" ]; then
		die "there are changes that are not committed; commit them, or use --allow-dirty for a test"
	fi

	new=
	old=
	trap cleanup EXIT
	trap 'exit 1' HUP INT PIPE TERM
	new=$(mktemp -d "$root/.dist-new.XXXXXXXXXX")
	# Hides the directory from git. Otherwise Go would see a change in the tree.
	echo '*' >"$new/.gitignore"
	build
	fill_in
	(cd "$new" && sha256 vlan-*) >"$new/SHA256SUMS"
	rm "$new/.gitignore"
	# shellcheck disable=SC2086 # the list has to be split
	(cd "$new" && chmod 644 $files)
	chmod 755 "$new"
	swap
	report
}

die() {
	printf 'publish.sh: %s\n' "$*" >&2
	exit 1
}

# matches reports whether all of a text fits an expression. Both values end up in a
# shell script, so what is not known to be harmless is refused.
matches() {
	case $1 in
	*[!][A-Za-z0-9+/=@.:_-]*) return 1 ;; # above all line breaks, as grep sees single lines
	esac
	printf '%s\n' "$1" | grep -Eqx "$2"
}

name='[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?'
port='(:[0-9]{1,5})?'

check_base() {
	matches "$base" "https?://$name$port(/[A-Za-z0-9][A-Za-z0-9._-]*)*" ||
		die "the base URL must look like https://host.tailnet.ts.net/vlan"
	case $base in
	http:*) echo "Warning: http is only safe within the tailnet, which encrypts it. Prefer https." >&2 ;;
	esac
}

check_join() {
	ipv6='[0-9A-Fa-f]*:[0-9A-Fa-f]*:[0-9A-Fa-f:.]*'
	matches "$join" "[A-Za-z0-9+/]{43}=@($name$port|\[$ipv6\]$port|$ipv6)" ||
		die "the server must have the form SERVER-KEY@ADDRESS, as \"vlan init server\" prints it"
}

# check_dist makes sure that dist/ holds nothing but the result of this script,
# because it will be replaced.
check_dist() {
	if [ -L "$dist" ] || { [ -e "$dist" ] && [ ! -d "$dist" ]; }; then
		die "$dist is not a directory"
	fi
	for path in "$dist"/* "$dist"/.[!.]* "$dist"/..?*; do
		if [ ! -e "$path" ] && [ ! -L "$path" ]; then
			continue # a pattern without a match
		fi
		case " $files " in
		*" ${path##*/} "*) ;;
		*) die "$path is not from this script; move it away first" ;;
		esac
	done
}

build() {
	for platform in $platforms; do
		file=vlan-$platform
		echo "Building $file"
		CGO_ENABLED=0 GOOS=${platform%-*} GOARCH=${platform#*-} \
			go build -trimpath -buildvcs=true -o "$new/$file" ./cmd/vlan
		# The commit or a file may have changed since the check above.
		info=$(go version -m "$new/$file")
		case $info in
		*"vcs.revision=$commit"*) ;;
		*) die "$file does not contain the commit $commit" ;;
		esac
		case $allow_dirty$info in
		yes* | *vcs.modified=false*) ;;
		*) die "a file changed during the build" ;;
		esac
	done
}

fill_in() {
	sed -e "s|^BASE_URL=''\$|BASE_URL='$base'|" -e "s|^JOIN=''\$|JOIN='$join'|" scripts/install.sh >"$new/install.sh"
	for line in "BASE_URL='$base'" "JOIN='$join'"; do
		[ "$(grep -Fxc "$line" "$new/install.sh")" = 1 ] || die "cannot fill in scripts/install.sh"
	done
	sh -n "$new/install.sh"
}

sha256() {
	if command -v sha256sum >/dev/null; then
		sha256sum "$@"
	else
		shasum -a 256 "$@"
	fi
}

# swap replaces dist/ as a whole. For a moment there is none, and a download fails.
# One that began before gets a wrong checksum at worst, which the installer refuses.
swap() {
	check_dist
	if [ -d "$dist" ]; then
		old=$new.old
		mv "$dist" "$old"
	fi
	mv "$new" "$dist"
	new=
}

cleanup() {
	if [ -n "$old" ] && [ -d "$old" ]; then
		if [ ! -e "$dist" ]; then
			mv "$old" "$dist" # the swap failed halfway
		else
			# shellcheck disable=SC2086 # the list has to be split
			(cd "$old" && rm -f $files)
			rmdir "$old" || echo "publish.sh: $old holds files that are not from this script" >&2
		fi
	fi
	if [ -n "$new" ]; then
		rm -rf "$new"
	fi
}

report() {
	address=${base#*://}
	host=${address%%/*}
	case $base in
	https:*) option=--https=443 ;;
	*) option=--http=80 ;;
	esac
	case $host in
	*:*) option=${option%=*}=${host##*:} ;;
	esac
	case $address in
	*/*) option="$option --set-path=/${address#*/}" ;;
	esac
	quoted=$(printf '%s\n' "$dist" | sed "s/'/'\\\\''/g")
	cat <<EOF

dist/ now holds commit $commit${changes:+ with uncommitted changes}.
To serve it to your tailnet only, on the machine behind $host:

  tailscale serve --bg $option '$quoted'

Linux needs sudo for this. The Tailscale app for macOS cannot serve a directory, so
copy dist/ to a Linux machine instead.

To install or update vlan on a device:

  curl -fsSL $base/install.sh | sh
EOF
	if [ -z "$join" ]; then
		echo "
A new device also needs the server: add \"-s -- SERVER-KEY@ADDRESS\" to the end."
	fi
}

main "$@"
