// Package release signs the list of the published files, and checks it before an update.
// The signature is ML-DSA-87 (FIPS 204), which is made to resist quantum computers too.
package release

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Names of the published files. The signature is that of the list, which has the checksums
// of all other files.
const (
	List      = "SHA256SUMS"
	Signature = "SHA256SUMS.sig"
)

// purpose keeps a signature from being valid for anything else.
var purpose = &mldsa.Options{Context: "vlan release"}

//go:embed keys.txt
var embedded string

// ErrSignature means that none of the trusted keys has signed the list.
var ErrSignature = errors.New("the signature is wrong")

// Keys are the public keys that are trusted, by name.
type Keys map[string]*mldsa.PublicKey

// Trusted returns the keys that are part of this program.
func Trusted() (Keys, error) { return ParseKeys(embedded) }

// ParseKeys reads lines with a name and a key.
func ParseKeys(text string) (Keys, error) {
	keys := Keys{}
	for line := range strings.Lines(text) {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 2 || keys[fields[0]] != nil {
			return nil, fmt.Errorf("release key %q: the line needs a name of its own and a key", fields[0])
		}
		data, err := base64.StdEncoding.DecodeString(fields[1])
		if err != nil {
			return nil, fmt.Errorf("release key %q: %w", fields[0], err)
		}
		if keys[fields[0]], err = mldsa.NewPublicKey(mldsa.MLDSA87(), data); err != nil {
			return nil, fmt.Errorf("release key %q: %w", fields[0], err)
		}
	}
	return keys, nil
}

// FormatKey returns a line for ParseKeys.
func FormatKey(name string, key *mldsa.PublicKey) string {
	return name + " " + base64.StdEncoding.EncodeToString(key.Bytes()) + "\n"
}

// Sign returns the signature of a list.
func Sign(key *mldsa.PrivateKey, list []byte) ([]byte, error) { return key.Sign(nil, list, purpose) }

// Open checks the signature of a list. It returns the name of the key that signed, and
// the checksums of the files by name. There is no other way to read a list, so that
// nothing can use one without a check.
func (k Keys) Open(list, signature []byte) (signer string, sums map[string]string, err error) {
	for name, key := range k {
		if mldsa.Verify(key, list, signature, purpose) == nil {
			signer = name
		}
	}
	if signer == "" {
		return "", nil, ErrSignature
	}
	sums = map[string]string{}
	for line := range bytes.Lines(list) {
		if fields := strings.Fields(string(line)); len(fields) == 2 {
			sums[strings.TrimPrefix(fields[1], "*")] = fields[0]
		}
	}
	return signer, sums, nil
}

// Checksum returns the checksum of a file as in the list.
func Checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
