#!/bin/sh
# Prints the Homebrew formula for the programs in dist/:
#
#   scripts/formula.sh VERSION [BASE-URL] > Formula/vlan.rb
#
# VERSION is the tag of the release that holds them, such as v0.4.0. BASE-URL is where
# the files are, if not in that release.

set -eu

die() {
	printf 'formula.sh: %s\n' "$*" >&2
	exit 1
}

[ $# -eq 1 ] || [ $# -eq 2 ] || die "usage: scripts/formula.sh VERSION [BASE-URL]"
printf '%s\n' "$1" | grep -Eqx 'v[0-9]+\.[0-9]+\.[0-9]+' || die "the version must look like v0.4.0"
version=${1#v}
base=${2:-https://github.com/zephyr-zdz/vlan-releases/releases/download/$1}
sums=$(cd "$(dirname "$0")/.." && pwd -P)/dist/SHA256SUMS
[ -f "$sums" ] || die "there is no $sums; run scripts/publish.sh first"

sum() {
	found=$(awk -v name="$1" '$2 == name { print $1 }' "$sums")
	printf '%s\n' "$found" | grep -Eqx '[0-9a-f]{64}' || die "SHA256SUMS has no entry for $1"
	printf '%s\n' "$found"
}

# Assignments end the script if sum fails, unlike substitutions in the text below.
mac_arm=$(sum vlan-darwin-arm64)
mac_arm_ui=$(sum vlan-ui-darwin-arm64)
mac_intel=$(sum vlan-darwin-amd64)
mac_intel_ui=$(sum vlan-ui-darwin-amd64)
mac_app=$(sum vlan-app-darwin.tar.gz)
linux_arm=$(sum vlan-linux-arm64)
linux_intel=$(sum vlan-linux-amd64)

cat <<END
# Written by scripts/formula.sh; do not edit.
class Vlan < Formula
  desc "Self-hosted virtual LAN with direct connections between devices"
  homepage "https://github.com/zephyr-zdz/vlan-releases"
  version "$version"
  license "MIT"

  on_macos do
    resource "vlan-app" do
      url "$base/vlan-app-darwin.tar.gz"
      sha256 "$mac_app"
    end

    on_arm do
      url "$base/vlan-darwin-arm64"
      sha256 "$mac_arm"

      resource "vlan-ui" do
        url "$base/vlan-ui-darwin-arm64"
        sha256 "$mac_arm_ui"
      end
    end
    on_intel do
      url "$base/vlan-darwin-amd64"
      sha256 "$mac_intel"

      resource "vlan-ui" do
        url "$base/vlan-ui-darwin-amd64"
        sha256 "$mac_intel_ui"
      end
    end
  end

  on_linux do
    on_arm do
      url "$base/vlan-linux-arm64"
      sha256 "$linux_arm"
    end
    on_intel do
      url "$base/vlan-linux-amd64"
      sha256 "$linux_intel"
    end
  end

  def install
    bin.install Dir["vlan-*"].first => "vlan"
    return unless OS.mac?

    resource("vlan-ui").stage { bin.install Dir["vlan-ui-*"].first => "vlan-ui" }
    # Homebrew enters the only directory of an archive.
    resource("vlan-app").stage { (prefix/"VLAN.app").install "Contents" }
  end

  def caveats
    # On Linux, sudo does not look for commands in the directory of Homebrew.
    command = OS.mac? ? "vlan" : "#{opt_bin}/vlan"
    text = <<~EOS
      To add this device to a virtual LAN, run this in an empty directory:
        vlan init node SERVER-KEY@ADDRESS
        sudo vlan service install

      The background service runs a copy of its own, which only administrators can
      change. "brew upgrade" does not update that one. This updates everything:
        brew upgrade vlan && sudo #{command} update
    EOS
    return text unless OS.mac?

    text + <<~EOS

      To have VLAN.app, which shows the connections, among your applications:
        ln -s #{opt_prefix}/VLAN.app /Applications/
    EOS
  end

  test do
    assert_match "vlan v#{version}, commit", shell_output("#{bin}/vlan version")
  end
end
END
