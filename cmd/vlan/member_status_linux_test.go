package main

import (
	"net"
	"os"
	"strconv"
	"testing"
)

func TestInstalledMemberStatus(t *testing.T) {
	for _, pid := range []string{"", "0", "-1", "1", "x"} {
		if installedClient(pid).address != "" {
			t.Fatal(pid)
		}
	}
	e := serverEndpoint("/fixture/server.json", "/fixture")
	if e.address != installedAddress(os.Getpid()) {
		t.Fatal("not the service endpoint")
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: e.address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.DialUnix("unix", nil, l.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	peer, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if e.allow(peer) != (os.Geteuid() == 0) || !installedClient(strconv.Itoa(os.Getpid())).allow(c) || installedClient(strconv.Itoa(os.Getpid()+1)).allow(c) {
		t.Fatal("incorrect peer credentials")
	}
}
