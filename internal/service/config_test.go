package service

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestConvertAmbiguous(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, fields := range []string{
		`"relay":true,"Relay":false`, `"Relay":false,"relay":true`, `"relay":true,"relay":null`,
		`"mailbox":"example","Mailbox":""`, `"PRIVATE_KEY_FILE":"elsewhere"`,
		`"control_socket":"a","control_ſocket":"b"`,
		`"server":{"address":"one","Address":"two"}`,
		`"nodes":[{"name":"one","n\u0061me":"two"}]`,
		`"gateway":{"allow":[],"ALLOW":[]}`,
		`"wake_rules":[{"target":"a","Target":"b"}]`,
		`"wake_requester":[{"alias":"a","ALIAS":"b"}]`,
		`"wake_helper":{"targets":[{"target_mac":"a","Target_MAC":"b"}]}`,
		`"services":[{"port":1,"Port":2}]`,
		`"relay_budget":{"network":null,"Network":null}`,
	} {
		data := []byte(`{"private_key_file":"fixture",` + fields + `}`)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if out, source, err := convert(path, "new", ""); err == nil || out != nil || source != "" {
			t.Fatal("ambiguous configuration converted")
		}
	}
}

func TestConvertPreservesFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	const extra = `{"x":1,"X":2,"number":12345678901234567890,"list":[null,false,1e400]}`
	data := []byte(`{"PRIVATE_KEY_FILE":"old","Control_Socket":"previous","Relay":false,"extra":` + extra + `,"services":[{"name":"a"},{"Name":"b"}]}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, socket := range []string{"", "new-socket"} {
		out, source, err := convert(path, "new", socket)
		if err != nil || source != filepath.Join(filepath.Dir(path), "old") {
			t.Fatal("legacy path not relocated", err)
		}
		fields, err := ConfigFields(out)
		if err != nil || string(fields["private_key_file"]) != `"new"` || string(fields["Relay"]) != "false" || len(fields["services"]) == 0 {
			t.Fatal("lost configuration", err)
		}
		var compact bytes.Buffer
		if json.Compact(&compact, fields["extra"]) != nil || compact.String() != extra {
			t.Fatal("extension changed")
		}
		if socket == "" && fields["control_socket"] != nil || socket != "" && string(fields["control_socket"]) != `"new-socket"` || fields["Control_Socket"] != nil {
			t.Fatal("stale control socket")
		}
	}
}
