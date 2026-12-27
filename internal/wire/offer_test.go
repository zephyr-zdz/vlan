package wire

import (
	"strings"
	"testing"
)

func TestCheckOffers(t *testing.T) {
	good := Offer{Name: "照片 Photos", Port: 8080, Protocol: "https"}
	for name, test := range map[string]struct {
		change func(o *Offer)
		ok     bool
	}{
		"good":           {func(*Offer) {}, true},
		"udp":            {func(o *Offer) { o.Protocol = "udp" }, true},
		"no name":        {func(o *Offer) { o.Name = " " }, false},
		"long name":      {func(o *Offer) { o.Name = strings.Repeat("x", MaxOfferName+1) }, false},
		"line break":     {func(o *Offer) { o.Name = "a\nb" }, false},
		"escape":         {func(o *Offer) { o.Name = "a\x1b[2J" }, false},
		"text direction": {func(o *Offer) { o.Name = "a\u202eb" }, false},
		"not UTF-8":      {func(o *Offer) { o.Name = "a\xff" }, false},
		"no port":        {func(o *Offer) { o.Port = 0 }, false},
		"no protocol":    {func(o *Offer) { o.Protocol = "" }, false},
		"other protocol": {func(o *Offer) { o.Protocol = "javascript" }, false},
	} {
		o := good
		test.change(&o)
		if err := CheckOffers([]Offer{good, o}); (err == nil) != test.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	if CheckOffers(make([]Offer, MaxOffers+1)) == nil {
		t.Error("accepted too many")
	}
}

func TestOffersRev(t *testing.T) {
	a, b := Offer{"a", 1, "tcp"}, Offer{"b", 1, "tcp"}
	if OffersRev(nil) != 0 || OffersRev([]Offer{a}) == 0 || OffersRev([]Offer{a}) != OffersRev([]Offer{a}) || OffersRev([]Offer{a}) == OffersRev([]Offer{b}) {
		t.Error("the number does not tell offers apart")
	}
}

// The longest answer has to fit in a packet of 1280 bytes after a relay has wrapped it.
func TestLongestPong(t *testing.T) {
	a, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	channel, err := a.Channel(b.Public())
	if err != nil {
		t.Fatal(err)
	}
	var offers []Offer
	for range MaxOffers {
		offers = append(offers, Offer{strings.Repeat("&", MaxOfferName), 65535, "https"})
	}
	if err := CheckOffers(offers); err != nil {
		t.Fatal(err)
	}
	pong := Pong{Relay: new(false), Tx: 1<<64 - 1, Services: []uint16{22, 445, 5900}, OS: "windows", Version: "v0.7.1-0.20261226130000-0123456789ab", Country: "JP", OffersRev: 1<<32 - 1, Offers: offers}
	packet, err := channel.SealJSON(TypePong, pong)
	if err != nil {
		t.Fatal(err)
	}
	relayed := channel.Seal(TypeRelayed, RelayBody(a.Public(), packet))
	const headers = 40 + 8 // IPv6 and UDP
	t.Logf("%d bytes", len(relayed)+headers)
	if len(relayed)+headers > 1280 {
		t.Errorf("%d bytes are too many", len(relayed)+headers)
	}
}
