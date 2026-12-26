// Command sign makes and checks the signatures of published versions. Run it in the
// directory of the repository:
//
//	go run ./scripts/sign keygen NAME FILE   create a key, and trust it from now on
//	go run ./scripts/sign sign FILE DIR      sign the files that publish.sh has put into DIR
//	go run ./scripts/sign verify DIR         check downloaded files
package main

import (
	"crypto/mldsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zephyr-zdz/vlan/internal/release"
)

const keysFile = "internal/release/keys.txt"

var validName = regexp.MustCompile(`^[a-z0-9-]+$`)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "sign:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	command := strings.Join(args[:min(1, len(args))], "")
	switch {
	case command == "keygen" && len(args) == 3:
		return keygen(args[1], args[2], out)
	case command == "sign" && len(args) == 3:
		return sign(args[1], args[2], out)
	case command == "verify" && len(args) == 2:
		return verify(args[1], out)
	}
	return errors.New("usage: go run ./scripts/sign keygen NAME FILE | sign FILE DIR | verify DIR")
}

// trusted reads the keys from the repository, so that a new one counts at once.
func trusted() (string, release.Keys, error) {
	text, err := os.ReadFile(keysFile)
	if err != nil {
		return "", nil, fmt.Errorf("run this in the directory of the repository: %w", err)
	}
	keys, err := release.ParseKeys(string(text))
	return string(text), keys, err
}

func keygen(name, path string, out io.Writer) error {
	text, keys, err := trusted()
	if err != nil {
		return err
	}
	if !validName.MatchString(name) || keys[name] != nil {
		return fmt.Errorf("%q is not a new name of small letters, digits and hyphens", name)
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(base64.StdEncoding.EncodeToString(key.Bytes()) + "\n")
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.WriteFile(keysFile, []byte(text+release.FormatKey(name, key.PublicKey())), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(out, "The private key is in %s. Never publish or commit it.\nThe public key was added to %s as %q.\n", path, keysFile, name)
	return nil
}

func sign(path, dir string, out io.Writer) error {
	_, keys, err := trusted()
	if err != nil {
		return err
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		return fmt.Errorf("%s does not hold a key", path) // without its content
	}
	key, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), seed)
	if err != nil {
		return fmt.Errorf("%s does not hold a key: %w", path, err)
	}
	list, err := os.ReadFile(filepath.Join(dir, release.List))
	if err != nil {
		return err
	}
	signature, err := release.Sign(key, list)
	if err != nil {
		return err
	}
	// Devices would refuse a signature by a key that they do not have.
	name, _, err := keys.Open(list, signature)
	if err != nil {
		return fmt.Errorf("the key in %s is not in %s", path, keysFile)
	}
	if err := os.WriteFile(filepath.Join(dir, release.Signature), signature, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(out, "Signed with the key %q.\n", name)
	return nil
}

func verify(dir string, out io.Writer) error {
	_, keys, err := trusted()
	if err != nil {
		return err
	}
	list, err := os.ReadFile(filepath.Join(dir, release.List))
	if err != nil {
		return err
	}
	signature, err := os.ReadFile(filepath.Join(dir, release.Signature))
	if err != nil {
		return err
	}
	name, sums, err := keys.Open(list, signature)
	if err != nil {
		return err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	checked := 0
	for _, file := range files {
		if file.Name() == release.List || file.Name() == release.Signature {
			continue
		}
		if sums[file.Name()] == "" {
			return fmt.Errorf("%s is not on the signed list", file.Name())
		}
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			return err
		}
		if release.Checksum(data) != sums[file.Name()] {
			return fmt.Errorf("%s is not the file that was signed", file.Name())
		}
		checked++
	}
	fmt.Fprintf(out, "Signed with the key %q. Files that are right: %d of %d on the list.\n", name, checked, len(sums))
	return nil
}
