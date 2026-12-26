package release

import (
	"bytes"
	"crypto/mldsa"
	"errors"
	"testing"
)

func newKey(t *testing.T) *mldsa.PrivateKey {
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestOpen(t *testing.T) {
	first, backup, stranger := newKey(t), newKey(t), newKey(t)
	keys, err := ParseKeys("# comment\n\n" + FormatKey("first", first.PublicKey()) + FormatKey("backup", backup.PublicKey()))
	if err != nil || len(keys) != 2 {
		t.Fatal(keys, err)
	}
	list := []byte("aa  one\nbb *two\n")
	sign := func(key *mldsa.PrivateKey, list []byte) []byte {
		signature, err := Sign(key, list)
		if err != nil {
			t.Fatal(err)
		}
		return signature
	}
	other, err := first.Sign(nil, list, &mldsa.Options{Context: "something else"})
	if err != nil {
		t.Fatal(err)
	}
	good := sign(first, list)
	broken := bytes.Clone(good)
	broken[100] ^= 1
	for name, test := range map[string]struct {
		list, signature []byte
		signer          string
	}{
		"first key":         {list, good, "first"},
		"backup key":        {list, sign(backup, list), "backup"},
		"unknown key":       {list, sign(stranger, list), ""},
		"changed list":      {append(bytes.Clone(list), "cc  three\n"...), good, ""},
		"changed signature": {list, broken, ""},
		"other purpose":     {list, other, ""},
		"no signature":      {list, nil, ""},
		"too long":          {list, append(bytes.Clone(good), 0), ""},
	} {
		signer, sums, err := keys.Open(test.list, test.signature)
		if signer != test.signer || errors.Is(err, ErrSignature) != (test.signer == "") {
			t.Errorf("%s: %q, %v", name, signer, err)
		}
		if right := sums["one"] == "aa" && sums["two"] == "bb"; right != (test.signer != "") {
			t.Errorf("%s: %v", name, sums)
		}
	}
	if _, sums, err := (Keys{}).Open(list, good); err == nil || sums != nil {
		t.Error("a list was accepted without any key")
	}
}

func TestParseKeys(t *testing.T) {
	line := FormatKey("a", newKey(t).PublicKey())
	for _, text := range []string{"a\n", "a AAAA\n", "a !\n", line + line, line[:len(line)-2] + " x\n"} {
		if _, err := ParseKeys(text); err == nil {
			t.Errorf("%.20q was accepted", text)
		}
	}
	// A mistake in the embedded file would keep every device from updating.
	if _, err := Trusted(); err != nil {
		t.Error(err)
	}
}
