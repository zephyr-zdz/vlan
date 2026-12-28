// Package wire defines node identities and the sealed control packets that
// nodes and the server exchange. See docs/design.md, section 4.
package wire

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

const (
	magic     = "VLN1"
	headerLen = len(magic) + 32

	// Relayed tunnel packets have their own framing; see SealTunnel.
	magicRelay      = "VLNT"
	magicRelayed    = "VLNF"
	macLen          = 16
	tunnelHeaderLen = len(magicRelay) + 32 + 32 + macLen

	controlLabel = "vlan v1 control"
	tunnelLabel  = "vlan v1 tunnel relay"

	// MaxPacket is the receive buffer size, large enough for any UDP datagram.
	MaxPacket = 65535
)

// Type identifies the body of a packet. It is encrypted together with the body.
type Type byte

const (
	TypeRegister    Type = iota + 1 // node to server: Register
	TypeRegistered                  // server to node: Registered
	TypePeer                        // server to node: Peer
	TypeRelay                       // to a relay: destination key, then a packet
	TypeRelayed                     // from a relay: origin key, then a packet
	TypePing                        // node to node: Ping
	TypePong                        // node to node: Pong
	TypeGoodbye                     // server to node: Goodbye
	TypeIntroduce                   // node to node: Introduce
	TypeIntroduced                  // node to node: Introduced
	TypeWhereabouts                 // node to node through a mailbox: Whereabouts

	TypeGatewayQuery // gateway to server
	TypeGatewayGrant // server to gateway
	// TypeMembershipReceipt starts with SHA-256 of the sealed Registered
	// datagram, sent only after applying its complete compact membership list.
	TypeMembershipReceipt

	// Direct member-coordinator wake control only. All use Wake.
	TypeWakeBegin
	TypeWakeChallenge
	TypeWakeConfirm
	TypeWakeReady
	TypeWakeRedeem
	TypeWakePermit
	TypeWakeSent
	TypeWakeCheck
	TypeWakeObserved

	// Direct peer Channels only. Never accept these via relay envelopes.
	TypeWakeAsk
	TypeWakeAccepted
	TypeWakeWritten
	TypeWakeAck
)

// Register announces a node and the local endpoints it can be reached on.
type Register struct {
	Time      int64            `json:"time"` // strictly increasing, Unix nanoseconds
	Endpoints []netip.AddrPort `json:"endpoints"`
	// Preferred marks the route which the node has seen work and uses for relaying.
	Preferred bool `json:"preferred,omitempty"`
	// Receipt advertises support for TypeMembershipReceipt.
	Receipt bool `json:"receipt,omitempty"`
	// Checked requests the retained-assignment check instead of a bare receipt.
	Checked bool `json:"checked,omitempty"`
}

// Registered acknowledges a Register.
type Registered struct {
	Time     int64          `json:"time"` // echoed from Register
	Observed netip.AddrPort `json:"observed"`
	Name     string         `json:"name"`
	IP       netip.Addr     `json:"ip"`
	Network  netip.Prefix   `json:"network"`
	Relay    bool           `json:"relay"` // the server relays packets
	// Members are all devices that belong to the network. A node drops the others.
	// Servers that predate this field leave it out, which means nothing.
	Members Members `json:"members,omitempty"`
	// Mailbox is the URL of a mailbox for the time when the server is down, if any.
	Mailbox string `json:"mailbox,omitempty"`
}

// Goodbye says that the server stops, probably to restart.
type Goodbye struct {
	Time int64 `json:"time"` // of the latest Register from the node
}

// MaxMembers keeps Registered, which contains all members, within one packet of
// 1280 bytes, the minimum MTU of IPv6.
const MaxMembers = 70

const fingerprintLen = 8

// Members is a set of public keys, shortened to their first bytes. It says who was
// let in, not who someone is: that takes the private key.
type Members []byte

// HasCount checks the framing of a roster against a known member count.
func (m Members) HasCount(n int) bool {
	return n > 0 && n <= MaxMembers && len(m) == n*fingerprintLen
}

// With returns the set with one more key.
func (m Members) With(key Key) Members { return append(m, key[:fingerprintLen]...) }

// Contains reports whether the key is in the set.
func (m Members) Contains(key Key) bool {
	for f := range slices.Chunk(m, fingerprintLen) {
		if bytes.Equal(f, key[:fingerprintLen]) {
			return true
		}
	}
	return false
}

// Peer describes another online node.
type Peer struct {
	Time      int64            `json:"time"` // server clock, Unix nanoseconds
	Key       Key              `json:"key"`
	Name      string           `json:"name"`
	IP        netip.Addr       `json:"ip"`
	Endpoints []netip.AddrPort `json:"endpoints"`
}

// Ping probes one path to a peer.
type Ping struct {
	Tx uint64 `json:"tx"`
	// Offers asks for the services that the peer offers.
	Offers bool `json:"offers,omitempty"`
}

// Pong answers the Ping with the same transaction ID.
type Pong struct {
	Tx uint64 `json:"tx"`
	// Relay reports willingness to forward for other members. Older peers omit it.
	Relay *bool `json:"relay,omitempty"`
	// Services are the ports of the services that others may find on this device.
	Services []uint16 `json:"services,omitempty"`
	// OS is the operating system, as Go calls it. It is only told with Services.
	OS string `json:"os,omitempty"`
	// Version is the version of the program, and Country the two letters of the country
	// that the device seems to be in, if known. Both are only for people to read.
	Version string `json:"version,omitempty"`
	Country string `json:"country,omitempty"`
	// OffersRev changes with the offers. It is 0 if there are none, and in versions that
	// do not know them.
	OffersRev uint32 `json:"offers_rev,omitempty"`
	// Offers are only told to a node that asks, because they can be long.
	Offers []Offer `json:"offers,omitempty"`
}

// Introduce asks a node to introduce the sender to another peer, while the server
// cannot do that.
type Introduce struct {
	Key       Key              `json:"key"`       // of the other peer
	Endpoints []netip.AddrPort `json:"endpoints"` // of the sender
}

// Introduced tells where another peer can probably be reached right now.
type Introduced struct {
	Key       Key              `json:"key"`
	Endpoints []netip.AddrPort `json:"endpoints"`
}

// Whereabouts tells a peer where the sender can probably be reached.
type Whereabouts struct {
	Time      int64            `json:"time"` // clock of the sender, Unix nanoseconds
	Endpoints []netip.AddrPort `json:"endpoints"`
}

// Key is an X25519 public key.
type Key [32]byte

func (k Key) String() string { return base64.StdEncoding.EncodeToString(k[:]) }

// MarshalText implements encoding.TextMarshaler.
func (k Key) MarshalText() ([]byte, error) { return []byte(k.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (k *Key) UnmarshalText(text []byte) error {
	raw, err := base64.StdEncoding.DecodeString(string(text))
	if err != nil || len(raw) != len(k) {
		return fmt.Errorf("invalid public key %q: want 32 bytes in base64", text)
	}
	copy(k[:], raw)
	return nil
}

// Identity is a private key together with its public key.
type Identity struct {
	private *ecdh.PrivateKey
	public  Key
}

// NewIdentity generates a random identity.
func NewIdentity() (*Identity, error) {
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return newIdentity(private), nil
}

// ParseIdentity decodes the output of EncodePrivate.
func ParseIdentity(text string) (*Identity, error) {
	// Errors deliberately omit the input, which may be a private key.
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil {
		return nil, errors.New("private key is not valid base64")
	}
	private, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, errors.New("private key is not 32 bytes long")
	}
	return newIdentity(private), nil
}

func newIdentity(private *ecdh.PrivateKey) *Identity {
	id := &Identity{private: private}
	copy(id.public[:], private.PublicKey().Bytes())
	return id
}

// Public returns the public key.
func (id *Identity) Public() Key { return id.public }

// PrivateBytes returns the private key, for use as the WireGuard key.
func (id *Identity) PrivateBytes() []byte { return id.private.Bytes() }

// Derive returns a secret for another purpose, which does not reveal the private key.
func (id *Identity) Derive(label string) []byte {
	key, err := hkdf.Key(sha256.New, id.private.Bytes(), nil, label, 32)
	if err != nil {
		panic(err) // the length is valid
	}
	return key
}

// EncodePrivate returns the private key in base64, for storage in a key file.
func (id *Identity) EncodePrivate() string {
	return base64.StdEncoding.EncodeToString(id.private.Bytes())
}

// Channel seals and opens packets between an identity and one peer. It is safe
// for concurrent use.
type Channel struct {
	self, peer Key
	send, recv cipher.AEAD
	// Keys that authenticate relayed tunnel packets.
	macSend, macRecv []byte
}

// Channel derives the channel to peer.
func (id *Identity) Channel(peer Key) (*Channel, error) {
	public, err := ecdh.X25519().NewPublicKey(peer[:])
	if err != nil {
		return nil, err
	}
	secret, err := id.private.ECDH(public)
	if err != nil {
		return nil, fmt.Errorf("unusable public key %s: %w", peer, err)
	}
	c := &Channel{self: id.public, peer: peer}
	if c.send, err = newAEAD(secret, id.public, peer); err != nil {
		return nil, err
	}
	if c.recv, err = newAEAD(secret, peer, id.public); err != nil {
		return nil, err
	}
	if c.macSend, err = deriveKey(secret, tunnelLabel, id.public, peer); err != nil {
		return nil, err
	}
	if c.macRecv, err = deriveKey(secret, tunnelLabel, peer, id.public); err != nil {
		return nil, err
	}
	return c, nil
}

func deriveKey(secret []byte, label string, from, to Key) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, nil, label+string(from[:])+string(to[:]), 32)
}

func newAEAD(secret []byte, from, to Key) (cipher.AEAD, error) {
	key, err := deriveKey(secret, controlLabel, from, to)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// Seal returns a complete packet for the peer.
func (c *Channel) Seal(t Type, body []byte) []byte {
	header := make([]byte, 0, headerLen+1+len(body)+c.send.Overhead())
	header = append(header, magic...)
	header = append(header, c.self[:]...)
	plain := append([]byte{byte(t)}, body...)
	return append(header, c.send.Seal(nil, nil, plain, header)...)
}

// SealJSON seals a message encoded as JSON.
func (c *Channel) SealJSON(t Type, message any) ([]byte, error) {
	body, err := encodeJSON(message)
	if err != nil {
		return nil, err
	}
	return c.Seal(t, body), nil
}

func encodeJSON(message any) ([]byte, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false) // it would make some names much longer
	if err := encoder.Encode(message); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

// Open authenticates a packet from the peer and returns its contents.
func (c *Channel) Open(packet []byte) (Type, []byte, error) {
	sender, ok := Sender(packet)
	if !ok || sender != c.peer {
		return 0, nil, errors.New("packet is not from this peer")
	}
	plain, err := c.recv.Open(nil, nil, packet[headerLen:], packet[:headerLen])
	if err != nil {
		return 0, nil, err
	}
	if len(plain) == 0 {
		return 0, nil, errors.New("empty packet")
	}
	return Type(plain[0]), plain[1:], nil
}

// Sender returns the claimed, not yet authenticated, sender of a packet. It
// reports false if the packet is not a control packet.
func Sender(packet []byte) (Key, bool) {
	var key Key
	if len(packet) < headerLen || !bytes.HasPrefix(packet, []byte(magic)) {
		return key, false
	}
	copy(key[:], packet[len(magic):])
	return key, true
}

// IsTunnel reports whether a packet looks like a WireGuard message.
func IsTunnel(packet []byte) bool {
	return len(packet) >= 32 && packet[0] >= 1 && packet[0] <= 4 &&
		packet[1] == 0 && packet[2] == 0 && packet[3] == 0
}

// SealTunnel frames a WireGuard message for a relay (TypeRelay, where other is
// the destination) or for the destination (TypeRelayed, where other is the
// origin):
//
//	magic (4) | sender key (32) | other key (32) | MAC (16) | message
//
// The message is encrypted already, so the frame only authenticates the hop. It
// uses a MAC and not the AEAD because the random nonces of that would wear out
// under bulk traffic.
func (c *Channel) SealTunnel(t Type, other Key, message []byte) []byte {
	magic := magicRelay
	if t == TypeRelayed {
		magic = magicRelayed
	}
	frame := make([]byte, 0, tunnelHeaderLen+len(message))
	frame = append(frame, magic...)
	frame = append(frame, c.self[:]...)
	frame = append(frame, other[:]...)
	mac := tunnelMAC(c.macSend, frame, message)
	frame = append(frame, mac...)
	return append(frame, message...)
}

// OpenTunnel authenticates a frame made by SealTunnel on the peer's side.
func (c *Channel) OpenTunnel(frame []byte) (t Type, other Key, message []byte, ok bool) {
	sender, ok := TunnelSender(frame)
	if !ok || sender != c.peer {
		return 0, other, nil, false
	}
	const macStart = tunnelHeaderLen - macLen
	message = frame[tunnelHeaderLen:]
	if !hmac.Equal(frame[macStart:tunnelHeaderLen], tunnelMAC(c.macRecv, frame[:macStart], message)) {
		return 0, other, nil, false
	}
	copy(other[:], frame[macStart-len(other):])
	t = TypeRelay
	if string(frame[:len(magicRelayed)]) == magicRelayed {
		t = TypeRelayed
	}
	return t, other, message, IsTunnel(message)
}

func tunnelMAC(key, header, message []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(header)
	h.Write(message)
	return h.Sum(nil)[:macLen]
}

// TunnelSender returns the claimed, not yet authenticated, sender of a frame
// made by SealTunnel. It reports false for any other packet.
func TunnelSender(frame []byte) (Key, bool) {
	var key Key
	if len(frame) < tunnelHeaderLen {
		return key, false
	}
	if m := string(frame[:len(magicRelay)]); m != magicRelay && m != magicRelayed {
		return key, false
	}
	copy(key[:], frame[len(magicRelay):])
	return key, true
}

// CheckNetwork accepts only private IPv4 prefixes. Nodes install a route for the
// prefix that the server names, so this keeps a server from capturing their
// internet traffic.
func CheckNetwork(network netip.Prefix) error {
	if !network.IsValid() || network != network.Masked() || network.Bits() > 30 {
		return fmt.Errorf("network %q must be a prefix such as 10.77.0.0/24", network)
	}
	for _, private := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10"} {
		p := netip.MustParsePrefix(private)
		if p.Contains(network.Addr()) && network.Bits() >= p.Bits() {
			return nil
		}
	}
	return fmt.Errorf("network %v is not a private IPv4 range", network)
}

// Broadcast returns the last address of an IPv4 prefix.
func Broadcast(network netip.Prefix) netip.Addr {
	a := network.Addr().As4()
	host := ^uint32(0) >> network.Bits()
	binary.BigEndian.PutUint32(a[:], binary.BigEndian.Uint32(a[:])|host)
	return netip.AddrFrom4(a)
}

// RelayBody builds the body of a TypeRelay or TypeRelayed packet.
func RelayBody(key Key, packet []byte) []byte {
	return append(key[:len(key):len(key)], packet...)
}

// ParseRelayBody splits the body of a TypeRelay or TypeRelayed packet.
func ParseRelayBody(body []byte) (Key, []byte, bool) {
	var key Key
	if len(body) < len(key) {
		return key, nil, false
	}
	copy(key[:], body)
	return key, body[len(key):], true
}

// Normalize unmaps IPv4-in-IPv6 addresses, which dual-stack sockets report.
func Normalize(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
}

// UsableEndpoint reports whether a claimed endpoint may be probed.
func UsableEndpoint(a netip.AddrPort) bool {
	ip := a.Addr()
	return a.IsValid() && a.Port() != 0 && !ip.IsUnspecified() &&
		!ip.IsMulticast() && !ip.IsLinkLocalUnicast() &&
		ip != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}
