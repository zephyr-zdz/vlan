#!/bin/sh
# Builds vlan for macOS, Linux and Windows, and its graphical front end vlan-ui for macOS
# and Windows, and on macOS as VLAN.app. Puts them into dist/, together with the installers
# and the licences. This needs macOS, because only there the app can be signed:
#
#   scripts/publish.sh [--allow-dirty] BASE-URL [SERVER-KEY@ADDRESS]
#
# BASE-URL is where the files will be, for example the latest release on GitHub:
#
#   https://github.com/OWNER/REPOSITORY/releases/latest/download
#
# The commit needs a tag such as v0.7.0, which becomes the version of the programs. With
# --allow-dirty neither that nor a clean tree is needed, which is good only for tests.
#
# The list of the files is signed with release.key in the root of the repository, or with
# the file in RELEASE_KEY. Without a key, --allow-dirty leaves the signature out; "vlan
# update" refuses such files.
#
# With SERVER-KEY@ADDRESS new devices join that server without an argument to the
# installer. Everybody who can download the installer can read it there.

set -eu

platforms='darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 windows-amd64 windows-arm64'
ui_platforms='darwin-amd64 darwin-arm64 windows-amd64 windows-arm64'

app=vlan-app-darwin.tar.gz # for both processors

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
	key=${RELEASE_KEY:-$root/release.key}
	files="SHA256SUMS SHA256SUMS.sig LICENSES.txt install.sh install.ps1 $app"
	for platform in $platforms; do
		files="$files $(program vlan "$platform")"
	done
	for platform in $ui_platforms; do
		files="$files $(program vlan-ui "$platform")"
	done
	check_dist
	cd "$root"
	commit=$(git rev-parse --verify HEAD)
	changes=$(git --no-optional-locks status --porcelain)
	if [ -n "$changes" ] && [ -z "$allow_dirty" ]; then
		die "there are changes that are not committed; commit them, or use --allow-dirty for a test"
	fi

	version=$(git tag --points-at HEAD | grep -Ex 'v[0-9]+\.[0-9]+\.[0-9]+' || true)
	if [ -z "$allow_dirty" ]; then
		case $version in
		v*[!0-9.]*) die "the commit has more than one version; see: git tag --points-at HEAD" ;;
		v*) ;;
		*) die "the commit has no version; add one with: git tag v0.7.0" ;;
		esac
	fi

	[ "$(uname -s)" = Darwin ] || die "this needs macOS, to sign VLAN.app"
	if [ ! -e "$key" ] && [ -z "$allow_dirty" ]; then
		die "there is no key to sign with at $key; see docs/design.md"
	fi

	new=
	old=
	trap cleanup EXIT
	trap 'exit 1' HUP INT PIPE TERM
	new=$(mktemp -d "$root/.dist-new.XXXXXXXXXX")
	# Hides the directory from git. Otherwise Go would see a change in the tree.
	echo '*' >"$new/.gitignore"
	# shellcheck disable=SC2086 # the lists have to be split
	build vlan $platforms
	# shellcheck disable=SC2086
	build vlan-ui $ui_platforms
	build_app
	collect_licenses
	fill_in
	(cd "$new" && sha256 LICENSES.txt install.sh install.ps1 vlan-*) >"$new/SHA256SUMS"
	rm "$new/.gitignore"
	if [ -e "$key" ]; then
		go run ./scripts/sign sign "$key" "$new"
		go run ./scripts/sign verify "$new"
	else
		echo "Warning: there is no key at $key, so \"vlan update\" will refuse these files." >&2
	fi
	(cd "$new" && chmod 644 ./*)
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
		die "the base URL must look like https://github.com/OWNER/REPOSITORY/releases/latest/download"
	case $base in
	http:*) echo "Warning: with http, anyone on the way can change what gets installed. Prefer https." >&2 ;;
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

# program prints the name of the file of a program for a platform.
program() {
	case $2 in
	windows-*) echo "$1-$2.exe" ;;
	*) echo "$1-$2" ;;
	esac
}

# build builds one of the two programs for the given platforms.
build() {
	command=$1
	shift
	for platform; do
		file=$(program "$command" "$platform")
		echo "Building $file"
		CGO_ENABLED=0 GOOS=${platform%-*} GOARCH=${platform#*-} \
			go build -trimpath -buildvcs=true -ldflags "-X main.updateURL=$base" -o "$new/$file" "./cmd/$command"
		# The commit or a file may have changed since the check above.
		info=$(go version -m "$new/$file")
		check_commit
		case $allow_dirty$(printf '%s\n' "$info" | awk '$1 == "mod" { print $3 }') in
		yes* | "$version") ;;
		*) die "$file does not have the version $version" ;;
		esac
	done
}

# check_commit looks at the commit in $info, which is about $file.
check_commit() {
	case $info in
	*"vcs.revision=$commit"*) ;;
	*) die "$file does not contain the commit $commit" ;;
	esac
	case $allow_dirty$info in
	yes* | *vcs.modified=false*) ;;
	*) die "a file changed during the build" ;;
	esac
}

# build_app builds VLAN.app, which is a Go module of its own. It gets its version from
# here, because the tag does not count for that module.
build_app() {
	file=VLAN.app
	echo "Building $file"
	number=${version#v}
	(cd desktop && go tool mygo build -platform darwin/universal -skip-dmg -version "${number:-0.0.0}" -o "$new/app") >"$new/app.log" 2>&1 || {
		cat "$new/app.log" >&2
		die "cannot build $file"
	}
	built=$new/app/darwin-universal
	app_info=$(go version -m "$built/$file/Contents/MacOS/VLAN")
	info=$app_info
	check_commit
	codesign --verify --strict "$built/$file" || die "the signature of $file is wrong"
	# Without the variable, tar adds files with the attributes of macOS.
	COPYFILE_DISABLE=1 tar -czf "$new/$app" -C "$built" "$file"
	rm -r "$new/app" "$new/app.log"
}

# collect_licenses gathers the licences of everything in the programs, which have to
# accompany them.
collect_licenses() {
	goroot=$(go env GOROOT)
	license=$goroot/LICENSE
	[ -e "$license" ] || license=$goroot/../LICENSE # in Homebrew
	{
		add_license "vlan" LICENSE
		printf '\nThe programs contain the following software of others.\n'
		add_license "Go standard library" "$license"
		for platform in $platforms; do
			GOOS=${platform%-*} GOARCH=${platform#*-} CGO_ENABLED=0 go list -deps \
				-f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}	{{.Dir}}{{end}}{{end}}' ./cmd/...
			case $platform in
			darwin-*) # and the app, where a replaced module is this one
				(cd desktop && GOOS=darwin GOARCH=${platform#*-} CGO_ENABLED=0 go list -deps \
					-f '{{with .Module}}{{if not (or .Main .Replace)}}{{.Path}} {{.Version}}	{{.Dir}}{{end}}{{end}}' .)
				;;
			esac
		done | sort -u | while IFS='	' read -r module dir; do
			[ -z "$module" ] || add_license "$module" "$dir/LICENSE"
		done
	} >"$new/LICENSES.txt"
	# Errors within a pipe do not stop the script.
	for path in $({
		for platform in $platforms; do go version -m "$new/$(program vlan "$platform")"; done
		for platform in $ui_platforms; do go version -m "$new/$(program vlan-ui "$platform")"; done
		printf '%s\n' "$app_info"
	} | awk '$1 == "dep" && $2 != "github.com/zephyr-zdz/vlan" { print $2 }' | sort -u); do
		grep -Fq "== $path " "$new/LICENSES.txt" || die "the licence of $path is missing"
	done
}

add_license() {
	[ -s "$2" ] || die "cannot find the licence of $1"
	printf '\n== %s ==\n\n' "$1"
	cat "$2"
}

fill_in() {
	sed -e "s|^BASE_URL=''\$|BASE_URL='$base'|" -e "s|^JOIN=''\$|JOIN='$join'|" scripts/install.sh >"$new/install.sh"
	for line in "BASE_URL='$base'" "JOIN='$join'"; do
		[ "$(grep -Fxc "$line" "$new/install.sh")" = 1 ] || die "cannot fill in scripts/install.sh"
	done
	sh -n "$new/install.sh"
	sed -e "s|^    \\\$BaseUrl = ''\$|    \\\$BaseUrl = '$base'|" \
		-e "s|^    \\\$DefaultJoin = ''\$|    \\\$DefaultJoin = '$join'|" scripts/install.ps1 >"$new/install.ps1"
	for line in "    \$BaseUrl = '$base'" "    \$DefaultJoin = '$join'"; do
		[ "$(grep -Fxc "$line" "$new/install.ps1")" = 1 ] || die "cannot fill in scripts/install.ps1"
	done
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
	echo "
dist/ now holds ${version:-no version}, commit $commit${changes:+ with uncommitted changes}."
	repository=${base#https://github.com/}
	repository=${repository%/releases/latest/download}
	if [ "$base" = "https://github.com/$repository/releases/latest/download" ]; then
		echo "To publish it:

  gh release create VERSION --repo $repository dist/*"
	else
		echo "Make its files available under $base"
	fi
	echo "
To install or update vlan on a device:

  curl -fsSL $base/install.sh | sh

On Windows, in a PowerShell that runs as administrator:

  irm $base/install.ps1 | iex"
	if [ -z "$join" ]; then
		echo "
A new device also needs the server: add \"-s -- SERVER-KEY@ADDRESS\" to the end, or on Windows:

  & ([scriptblock]::Create((irm $base/install.ps1))) SERVER-KEY@ADDRESS"
	fi
}

main "$@"
