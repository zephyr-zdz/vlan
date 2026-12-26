package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/release"
)

func TestSign(t *testing.T) {
	t.Chdir(t.TempDir())
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"internal/release", "dist"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(keysFile, "# comment\n")
	write("dist/vlan", "program")
	write("dist/SHA256SUMS", release.Checksum([]byte("program"))+"  vlan\n"+release.Checksum(nil)+"  other\n")
	step := func(want string, ok bool, args ...string) {
		t.Helper()
		var out bytes.Buffer
		err := run(args, &out)
		if err != nil {
			out.WriteString(err.Error())
		}
		if (err == nil) != ok || !strings.Contains(out.String(), want) {
			t.Errorf("%q: %v, output %q, want %q", args, err, &out, want)
		}
	}
	step("usage", false)
	step("usage", false, "sign", "a.key")
	step("SHA256SUMS.sig", false, "verify", "dist")
	step("added to", true, "keygen", "first", "a.key")
	step("not a new name", false, "keygen", "first", "b.key")
	step("not a new name", false, "keygen", "a b", "b.key")
	step("exists", false, "keygen", "backup", "a.key")
	step("added to", true, "keygen", "backup", "b.key")
	step(`the key "first"`, true, "sign", "a.key", "dist")
	step("1 of 2", true, "verify", "dist")
	step(`the key "backup"`, true, "sign", "b.key", "dist")
	step(`the key "backup"`, true, "verify", "dist")

	secret, err := os.ReadFile("a.key")
	if err != nil {
		t.Fatal(err)
	}
	if keys, _ := os.ReadFile(keysFile); bytes.Contains(keys, bytes.TrimSpace(secret)) {
		t.Error("the private key is among the public ones")
	}
	write("dist/extra", "x")
	step("extra is not on the signed list", false, "verify", "dist")
	if err := os.Remove("dist/extra"); err != nil {
		t.Fatal(err)
	}
	write("dist/vlan", "changed")
	step("vlan is not the file that was signed", false, "verify", "dist")
	write("no.key", "secret text")
	step("no.key does not hold a key", false, "sign", "no.key", "dist")
	write(keysFile, "")
	step("is not in internal/release/keys.txt", false, "sign", "a.key", "dist")
	step("the signature is wrong", false, "verify", "dist")
}
