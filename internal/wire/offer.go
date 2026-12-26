package wire

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits that keep a Pong with all offers within one packet of 1280 bytes, relayed too.
const (
	MaxOffers    = 8
	MaxOfferName = 40 // bytes
)

// OfferProtocols are the ones that an offer can have. Only http and https become links.
var OfferProtocols = []string{"http", "https", "tcp", "udp"}

// Offer is a service that the owner of a device wants the other devices to list, at the
// virtual IP of the device.
type Offer struct {
	Name     string `json:"name"` // for people
	Port     uint16 `json:"port"`
	Protocol string `json:"protocol"`
}

// CheckOffers checks the offers of one device. They may come from another one.
func CheckOffers(offers []Offer) error {
	if len(offers) > MaxOffers {
		return fmt.Errorf("a device can offer at most %d services", MaxOffers)
	}
	for _, o := range offers {
		switch {
		case strings.TrimSpace(o.Name) == "" || len(o.Name) > MaxOfferName:
			return fmt.Errorf("the name of a service must have 1 to %d bytes: %q", MaxOfferName, o.Name)
		case !utf8.ValidString(o.Name) || strings.ContainsFunc(o.Name, func(r rune) bool { return !unicode.IsPrint(r) || r == '"' || r == '\\' }):
			return fmt.Errorf("the name of the service %q has a character that is not allowed", o.Name)
		case o.Port == 0:
			return fmt.Errorf("the service %q needs a port from 1 to 65535", o.Name)
		case !slices.Contains(OfferProtocols, o.Protocol):
			return fmt.Errorf("the service %q needs one of the protocols %s", o.Name, strings.Join(OfferProtocols, ", "))
		}
	}
	return nil
}

// OffersRev returns a number that tells different offers apart. It is 0 without any.
func OffersRev(offers []Offer) uint32 {
	if len(offers) == 0 {
		return 0
	}
	hash := fnv.New32a()
	_ = json.NewEncoder(hash).Encode(offers) // neither part can fail
	return max(1, hash.Sum32())
}
