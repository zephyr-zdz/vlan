// Package wire defines node identities and the sealed control packets that
// nodes and the server exchange. See docs/design.md, section 4.
package wire

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

const (
	magic     = "VLN1"
	headerLen = len(magic) + 32
	keyLabel  = "vlan v1 control"

	// MaxPacket is the receive buffer size, large enough for any UDP datagram.
	MaxPacket = 65535
)

// Type identifies the body of a packet. It is encrypted together with the body.
type Type byte

const (
	TypeRegister   Type = iota + 1 // node to server: Register
	TypeRegistered                 // server to node: Registered
	TypePeer                       // server to node: Peer
	TypeRelay                      // to a relay: destination key, then a packet
	TypeRelayed                    // from a relay: origin key, then a packet
	TypePing                       // node to node: Ping
	TypePong                       // node to node: Pong
)

// Register announces a node and the local endpoints it can be reached on.
type Register struct {
	Time      int64            `json:"time"` // strictly increasing, Unix nanoseconds
	Endpoints []netip.AddrPort `json:"endpoints"`
}

// Registered acknowledges a Register.
type Registered struct {
	Time     int64          `json:"time"` // echoed from Register
	Observed netip.AddrPort `json:"observed"`
	Name     string         `json:"name"`
	IP       netip.Addr     `json:"ip"`
	Network  netip.Prefix   `json:"network"`
	Relay    bool           `json:"relay"` // the server relays packets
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
}

// Pong answers the Ping with the same transaction ID.
type Pong struct {
	Tx uint64 `json:"tx"`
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

// EncodePrivate returns the private key in base64, for storage in a key file.
func (id *Identity) EncodePrivate() string {
	return base64.StdEncoding.EncodeToString(id.private.Bytes())
}

// Channel seals and opens packets between an identity and one peer. It is safe
// for concurrent use.
type Channel struct {
	self, peer Key
	send, recv cipher.AEAD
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
	send, err := newAEAD(secret, id.public, peer)
	if err != nil {
		return nil, err
	}
	recv, err := newAEAD(secret, peer, id.public)
	if err != nil {
		return nil, err
	}
	return &Channel{self: id.public, peer: peer, send: send, recv: recv}, nil
}

func newAEAD(secret []byte, from, to Key) (cipher.AEAD, error) {
	info := keyLabel + string(from[:]) + string(to[:])
	key, err := hkdf.Key(sha256.New, secret, nil, info, 32)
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
	body, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	return c.Seal(t, body), nil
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
