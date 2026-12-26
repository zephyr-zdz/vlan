package node

import (
	"slices"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestHandleOffers(t *testing.T) {
	one := []wire.Offer{{Name: "a", Port: 1, Protocol: "tcp"}}
	two := []wire.Offer{{Name: "b", Port: 2, Protocol: "http"}}
	bad := []wire.Offer{{Name: "c", Port: 3, Protocol: "javascript"}}
	var p peer
	for i, step := range []struct {
		pong wire.Pong
		ask  bool
		want []wire.Offer
	}{
		{wire.Pong{}, false, nil}, // an older version
		{wire.Pong{OffersRev: 5}, true, nil},
		{wire.Pong{OffersRev: 5}, true, nil}, // the answer was lost
		{wire.Pong{OffersRev: 5, Offers: one}, false, one},
		{wire.Pong{OffersRev: 5}, false, one},
		{wire.Pong{OffersRev: 6}, true, one}, // the peer was restarted with others
		{wire.Pong{OffersRev: 6, Offers: two}, false, two},
		{wire.Pong{OffersRev: 7, Offers: bad}, false, nil},
		{wire.Pong{OffersRev: 7}, false, nil}, // do not ask for them again and again
		{wire.Pong{OffersRev: 5, Offers: one}, false, one},
		{wire.Pong{}, false, nil}, // withdrawn, or replaced by an older version
	} {
		p.handleOffers(step.pong)
		if p.askOffers != step.ask || !slices.Equal(p.offers, step.want) {
			t.Errorf("step %d: asks %v, has %v", i, p.askOffers, p.offers)
		}
	}
}
