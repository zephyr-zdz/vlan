package node

import "github.com/zephyr-zdz/vlan/internal/wire"

// Classifier returns a test peer's view of control packets from a known
// sender. The filter runs with the simulator locked, so take the channel
// here and never call back into a node from the filter.
func Classifier(receiver *Node, from wire.Key) func([]byte) wire.Type {
	receiver.mu.Lock()
	channel := receiver.peers[from].channel
	receiver.mu.Unlock()
	return func(packet []byte) wire.Type {
		kind, _, _ := channel.Open(packet)
		return kind
	}
}
