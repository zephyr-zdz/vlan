package node

import "testing"

func TestIsTunnel(t *testing.T) {
	for name, want := range map[string]bool{
		"feth655": true, "ztabcdef12": true, "ZeroTier One [abc]": true, "utun11": true,
		"tailscale0": true, "Tailscale": true, "wg0": true,
		"en0": false, "eth0": false, "enp3s0": false, "wlan0": false, "Ethernet": false, "Wi-Fi": false, "以太网": false,
	} {
		if isTunnel(name) != want {
			t.Errorf("isTunnel(%q) = %v", name, !want)
		}
	}
}
