package netif

import (
	"net"
	"net/netip"
	"strings"
	"testing"
)

var config = Config{
	Name: "x0", IP: netip.MustParseAddr("10.77.0.2"), Network: netip.MustParsePrefix("10.77.0.0/20"), MTU: 1280,
}

func TestCommands(t *testing.T) {
	t.Setenv("SystemRoot", "W")
	tests := []struct {
		goos          string
		capture, fail bool
		want          []string
	}{
		{"linux", false, false, []string{"ip address replace 10.77.0.2/20 dev x0", "ip link set dev x0 mtu 1280 up"}},
		{"linux", true, false, []string{"", "", "ip route replace 255.255.255.255/32 dev x0 src 10.77.0.2",
			"ip route replace 224.0.0.0/4 dev x0 src 10.77.0.2"}},
		{"darwin", false, false, []string{"/sbin/ifconfig x0 inet 10.77.0.2 10.77.0.2 netmask 255.255.240.0 mtu 1280 up",
			"/sbin/route -q -n add -inet -net 10.77.0.0/20 -interface x0"}},
		{"darwin", true, true, nil},
		{"windows", false, false, []string{"", ""}},
		{"windows", true, false, []string{"", "", ""}},
		{"plan9", false, true, nil},
	}
	for _, test := range tests {
		c := config
		c.CaptureBroadcast = test.capture
		got, err := commands(test.goos, c)
		if (err != nil) != test.fail || len(got) != len(test.want) {
			t.Errorf("%s: got %v, %v", test.goos, got, err)
			continue
		}
		for i, want := range test.want {
			line := strings.Join(got[i], " ")
			if want != "" && line != want {
				t.Errorf("%s: got %q, want %q", test.goos, line, want)
			}
			if strings.Contains(line, "default") || strings.Contains(line, "0.0.0.0/0") {
				t.Errorf("%s: %q touches the default route", test.goos, line)
			}
		}
	}
}

func TestCheckOverlap(t *testing.T) {
	c := config
	c.Network = netip.MustParsePrefix("127.0.0.0/8") // the loopback interface is always there
	if _, err := net.InterfaceByIndex(1); err != nil {
		t.Skip("no interfaces")
	}
	if checkOverlap(c) == nil {
		t.Fatal("accepted a network that is in use")
	}
}
