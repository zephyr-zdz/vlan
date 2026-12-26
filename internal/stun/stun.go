// Package stun asks a public server for the address under which a UDP socket appears
// on the internet. It is the small part of RFC 8489 that this takes.
package stun

import (
	"crypto/rand"
	"encoding/binary"
	"net/netip"
)

const (
	headerLen = 20
	cookie    = 0x2112A442

	bindingRequest = 0x0001
	bindingSuccess = 0x0101

	mappedAddress    = 0x0001
	xorMappedAddress = 0x0020
)

// ID connects an answer with its request.
type ID [12]byte

// Request returns a new request.
func Request() (ID, []byte) {
	var id ID
	rand.Read(id[:]) // never fails
	packet := make([]byte, 0, headerLen)
	packet = binary.BigEndian.AppendUint16(packet, bindingRequest)
	packet = binary.BigEndian.AppendUint16(packet, 0) // no attributes
	packet = binary.BigEndian.AppendUint32(packet, cookie)
	return id, append(packet, id[:]...)
}

// Is reports whether a packet looks like a STUN message.
func Is(packet []byte) bool {
	return len(packet) >= headerLen && packet[0]&0xC0 == 0 && binary.BigEndian.Uint32(packet[4:]) == cookie
}

// Answer returns the address in a successful answer, and which request it is for.
func Answer(packet []byte) (ID, netip.AddrPort, bool) {
	var id ID
	if !Is(packet) || binary.BigEndian.Uint16(packet) != bindingSuccess {
		return id, netip.AddrPort{}, false
	}
	copy(id[:], packet[8:])
	rest := packet[headerLen:]
	if size := int(binary.BigEndian.Uint16(packet[2:])); size <= len(rest) {
		rest = rest[:size]
	}
	var plain netip.AddrPort
	for len(rest) >= 4 {
		kind, size := binary.BigEndian.Uint16(rest), int(binary.BigEndian.Uint16(rest[2:]))
		if size > len(rest)-4 {
			break
		}
		value := rest[4 : 4+size]
		switch kind {
		case xorMappedAddress:
			if a, ok := address(value, packet[4:headerLen]); ok {
				return id, a, true
			}
		case mappedAddress:
			plain, _ = address(value, make([]byte, 16))
		}
		rest = rest[min(len(rest), 4+(size+3)&^3):]
	}
	return id, plain, plain.IsValid()
}

func address(value, mask []byte) (netip.AddrPort, bool) {
	if len(value) != 8 && len(value) != 20 || value[1] != byte(len(value)/8) {
		return netip.AddrPort{}, false
	}
	port := binary.BigEndian.Uint16(value[2:]) ^ binary.BigEndian.Uint16(mask)
	raw := make([]byte, len(value)-4)
	for i := range raw {
		raw[i] = value[4+i] ^ mask[i]
	}
	ip, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(ip.Unmap(), port), true
}
