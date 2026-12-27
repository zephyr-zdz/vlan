//go:build !linux && !darwin && !windows

package underlay

func observeNetwork(own string) snapshot { return snapshot{links: links(own)} }

func listen(chan<- struct{}) func() { return func() {} }
