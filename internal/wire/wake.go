package wire

import "encoding/binary"

// WakeParties pins one direction and one target by full member keys.
type WakeParties struct {
	Requester, Helper, Target Key
}

// Wake is a fixed-size body inside an authenticated control Channel.
// Binding identifies the sender's sealed Registered reply. The coordinator
// echoes it. Request and Ticket identify the operation, Nonce correlates
// a helper redemption or requester check. Permit correlates a send report.
type Wake struct {
	WakeParties
	Binding                        [32]byte
	Request, Ticket, Nonce, Permit [16]byte
}

func (w Wake) Body() []byte {
	b, err := binary.Append(nil, binary.BigEndian, w)
	if err != nil {
		panic(err) // fixed arrays only
	}
	return b
}

func ParseWake(body []byte) (Wake, bool) {
	var w Wake
	if len(body) != binary.Size(w) {
		return Wake{}, false
	}
	_, err := binary.Decode(body, binary.BigEndian, &w)
	return w, err == nil
}
