package underlay

import (
	"encoding/binary"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinDefaultRoutes(t *testing.T) {
	record := func(gateway byte, mask byte) []byte {
		body := make([]byte, 3*16)
		for _, i := range []int{0, 16, 32} {
			body[i], body[i+1] = 16, unix.AF_INET
		}
		copy(body[20:], []byte{192, 168, 1, gateway})
		body[36] = mask
		h := syscall.RtMsghdr{
			Msglen: uint16(unix.SizeofRtMsghdr + len(body)), Version: unix.RTM_VERSION,
			Type: unix.RTM_GET, Flags: unix.RTF_UP | unix.RTF_GATEWAY,
			Addrs: unix.RTA_DST | unix.RTA_GATEWAY | unix.RTA_NETMASK, Index: 1,
		}
		b, err := binary.Append(nil, binary.NativeEndian, h)
		if err != nil || len(b) != unix.SizeofRtMsghdr {
			t.Fatalf("bad route header size %d: %v", len(b), err)
		}
		return append(b, body...)
	}
	before := parseRoutes(record(1, 0))
	if len(before) != 1 || slices.Equal(before, parseRoutes(record(2, 0))) {
		t.Fatal("missed a gateway change")
	}
	if !slices.Equal(before, parseRoutes(append(record(2, 255), record(1, 0)...))) {
		t.Fatal("included a more specific route")
	}
	b := record(1, 0)
	for _, n := range []int{50, len(b) - 1} {
		if parseRoutes(b[:n]) != nil {
			t.Fatalf("accepted a table cut at byte %d", n)
		}
	}
}
