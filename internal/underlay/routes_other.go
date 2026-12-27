//go:build !linux && !darwin && !windows

package underlay

func observeNetwork() snapshot { return snapshot{links: links()} }

func listen(chan<- struct{}) func() { return func() {} }
