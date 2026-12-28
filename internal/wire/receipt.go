package wire

import (
	"bytes"
	"crypto/sha256"
	"net/netip"
)

// RegisteredCheck is optional, never saved in node state. Bind the count
// to a particular sealed request even if a timestamp repeats after restart.
type RegisteredCheck struct {
	Registered
	Check []byte `json:"c,omitempty"`
}

// RequestTag is an echo for correlation inside an authenticated channel.
// Eleven bytes and the count fit in sixteen base64 characters.
func RequestTag(packet []byte) [11]byte {
	d := sha256.Sum256(packet)
	return [11]byte(d[:])
}

// Matches requires the negotiated encoding, ruling out duplicate fields.
func (r RegisteredCheck) Matches(body []byte) bool {
	want, err := encodeJSON(r)
	return err == nil && bytes.Equal(body, want)
}

// Assignment is local input to the consistency check. Only the bitmap and
// digest travel on the member's existing authenticated channel.
type Assignment struct {
	Key Key
	IP  netip.Addr
}

const bitmapSize = (MaxMembers + 7) / 8

// CheckedReceipt adds one bit per known position in compact wire order.
// Missing positions are zero values. The caller includes itself.
func CheckedReceipt(digest [32]byte, known []Assignment) []byte {
	if len(known) == 0 || len(known) > MaxMembers {
		return nil
	}
	body := make([]byte, sha256.Size+bitmapSize, 2*sha256.Size+bitmapSize)
	copy(body, digest[:])
	h := sha256.New()
	for i, a := range known {
		if !a.IP.IsValid() {
			continue
		}
		body[sha256.Size+i/8] |= 1 << (i % 8)
		h.Write(a.Key[:])
		h.Write(a.IP.AsSlice())
	}
	return h.Sum(body)
}

// MatchesReceipt checks the same subset against the coordinator's view.
// Rebuilding the bitmap also rejects bits outside the roster.
func MatchesReceipt(body []byte, digest [32]byte, roster []Assignment, self Key) bool {
	if len(body) != 2*sha256.Size+bitmapSize || len(roster) > MaxMembers {
		return false
	}
	var known [MaxMembers]Assignment
	found := false
	for i, a := range roster {
		if body[sha256.Size+i/8]&(1<<(i%8)) != 0 {
			known[i] = a
			found = found || a.Key == self
		}
	}
	return found && bytes.Equal(body, CheckedReceipt(digest, known[:len(roster)]))
}
