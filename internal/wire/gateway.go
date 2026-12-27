package wire

import (
	"net/netip"
	"slices"
)

const (
	MaxGatewayKeys    = 16
	MaxGatewaySeconds = 15
	gatewayHeader     = 16 + 32 + 1 // challenge, Registered datagram digest, count
	gatewaySlot       = 32 + 4 + 1  // key, IPv4, remaining seconds
)

// GatewayQuery names an ordered set of full keys. Use a fresh random
// challenge for each request, even after a timeout.
type GatewayQuery struct {
	Challenge [16]byte
	Binding   [32]byte
	Keys      []Key
}

// GatewayAccess is all zero for every form of denial.
type GatewayAccess struct {
	IP      netip.Addr
	Seconds byte
}

func (q GatewayQuery) valid() bool {
	if q.Challenge == [16]byte{} || q.Binding == [32]byte{} || len(q.Keys) == 0 || len(q.Keys) > MaxGatewayKeys {
		return false
	}
	for i, k := range q.Keys {
		if k == (Key{}) || slices.Contains(q.Keys[:i], k) {
			return false
		}
	}
	return true
}

// Body encodes a query (nil access) or its equal-sized reply.
func (q GatewayQuery) Body(access []GatewayAccess) []byte {
	if !q.valid() || access != nil && len(access) != len(q.Keys) {
		return nil
	}
	b := make([]byte, gatewayHeader+len(q.Keys)*gatewaySlot)
	copy(b, q.Challenge[:])
	copy(b[16:], q.Binding[:])
	b[48] = byte(len(q.Keys))
	for i, k := range q.Keys {
		slot := b[gatewayHeader+i*gatewaySlot:]
		copy(slot, k[:])
		if access != nil && access[i] != (GatewayAccess{}) {
			a := access[i]
			if !a.IP.Is4() || a.IP.IsUnspecified() || a.Seconds == 0 || a.Seconds > MaxGatewaySeconds {
				return nil
			}
			copy(slot[32:], a.IP.AsSlice())
			slot[36] = a.Seconds
		}
	}
	return b
}

func ParseGatewayQuery(b []byte) (GatewayQuery, bool) {
	if len(b) < gatewayHeader || b[48] == 0 || b[48] > MaxGatewayKeys || len(b) != gatewayHeader+int(b[48])*gatewaySlot {
		return GatewayQuery{}, false
	}
	q := GatewayQuery{Challenge: [16]byte(b), Binding: [32]byte(b[16:]), Keys: make([]Key, b[48])}
	for i := range q.Keys {
		slot := b[gatewayHeader+i*gatewaySlot:]
		q.Keys[i] = Key(slot)
		if [5]byte(slot[32:]) != [5]byte{} {
			return GatewayQuery{}, false
		}
	}
	return q, q.valid()
}

// ParseGrant matches an authenticated response against the outstanding
// query and its applied registration. The caller owns freshness and expiry.
func (q GatewayQuery) ParseGrant(b []byte, self netip.Addr, network netip.Prefix) ([]GatewayAccess, bool) {
	if !q.valid() || len(b) != gatewayHeader+len(q.Keys)*gatewaySlot {
		return nil, false
	}
	if [16]byte(b) != q.Challenge || [32]byte(b[16:]) != q.Binding || int(b[48]) != len(q.Keys) {
		return nil, false
	}
	if CheckNetwork(network) != nil || !network.Contains(self) || self == network.Addr() || self == Broadcast(network) {
		return nil, false
	}
	out := make([]GatewayAccess, len(q.Keys))
	for i, k := range q.Keys {
		slot := b[gatewayHeader+i*gatewaySlot:]
		if Key(slot) != k {
			return nil, false
		}
		if [5]byte(slot[32:]) == [5]byte{} {
			continue
		}
		ip := netip.AddrFrom4([4]byte(slot[32:]))
		if slot[36] == 0 || slot[36] > MaxGatewaySeconds || !network.Contains(ip) || ip == self || ip == network.Addr() || ip == Broadcast(network) {
			return nil, false
		}
		for _, a := range out[:i] {
			if a.IP == ip {
				return nil, false
			}
		}
		out[i] = GatewayAccess{ip, slot[36]}
	}
	return out, true
}
