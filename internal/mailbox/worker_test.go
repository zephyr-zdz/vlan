package mailbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

const secret = "0123456789abcdefghijklmn"

// startWorker runs the real Worker in Node.js and returns its URL.
func startWorker(t *testing.T, hash string) string {
	t.Helper()
	program, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is not installed")
	}
	if exec.Command(program, "-e", `require("node:module").registerHooks.call; require("node:sqlite")`).Run() != nil {
		t.Skip("this version of Node.js is too old")
	}
	var errors bytes.Buffer
	command := exec.Command(program, "../../worker/local.mjs", "0")
	command.Env = append(command.Environ(), "SECRET_SHA256="+hash)
	command.Stderr = &errors
	out, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
		if t.Failed() {
			t.Logf("worker: %s", &errors)
		}
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the worker does not start: %v", err)
	}
	return strings.TrimSpace(line)
}

func TestWorker(t *testing.T) {
	base := startWorker(t, fmt.Sprintf("%x", sha256.Sum256([]byte(secret))))
	url := base + secret
	var ids []*wire.Identity
	for range 3 {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// exchange returns the messages for one node as text.
	exchange := func(from int, messages map[int]string) (bool, string) {
		t.Helper()
		r := Request{Token: Token(url, ids[from]), For: ID(url, ids[from].Public())}
		for to, text := range messages {
			if r.Messages == nil {
				r.Messages = map[string][]byte{}
			}
			r.Messages[ID(url, ids[to].Public())] = []byte(text)
		}
		reply, err := Exchange(context.Background(), url, r)
		if err != nil {
			t.Fatal(err)
		}
		return reply.Stored, string(bytes.Join(reply.Messages, []byte(",")))
	}
	want := func(from int, messages map[int]string, stored bool, text string) {
		t.Helper()
		if s, got := exchange(from, messages); s != stored || got != text {
			t.Errorf("node %d: got %v %q, want %v %q", from, s, got, stored, text)
		}
	}
	want(0, nil, false, "")
	want(0, map[int]string{1: "0 to 1", 2: "0 to 2"}, true, "")
	want(1, nil, false, "0 to 1")
	want(1, map[int]string{0: "1 to 0"}, true, "0 to 1") // messages stay after they were read
	want(0, nil, true, "1 to 0")
	want(0, map[int]string{2: "new"}, true, "1 to 0") // replaces all earlier ones
	want(1, nil, true, "")
	want(2, nil, false, "new")

	post := func(path, body string) int {
		t.Helper()
		response, err := http.Post(base+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode
	}
	const token, id = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "AAAAAAAAAAAAAAAAAAAAAA"
	valid := `{"token": "` + token + `", "for": "` + id + `"}`
	for _, test := range []struct {
		path, body string
		status     int
	}{
		{secret, valid, 200},
		{"", valid, 404},
		{secret + "x", valid, 404},
		{secret[1:], valid, 404},
		{secret + "/x", valid, 404},
		{secret, "", 400},
		{secret, "null", 400},
		{secret, "[]", 400},
		{secret, `{"for": "` + id + `"}`, 400},
		{secret, `{"token": "short", "for": "` + id + `"}`, 400},
		{secret, `{"token": "` + token + `", "for": "__proto__"}`, 400},
		{secret, strings.TrimSuffix(valid, "}") + `, "messages": []}`, 400},
		{secret, strings.TrimSuffix(valid, "}") + `, "messages": null}`, 400},
		{secret, strings.TrimSuffix(valid, "}") + `, "messages": {"` + id + `": 1}}`, 400},
		{secret, strings.TrimSuffix(valid, "}") + `, "messages": {"` + id + `": "<>"}}`, 400},
		{secret, strings.TrimSuffix(valid, "}") + `, "messages": {"x": ""}}`, 400},
		{secret, strings.Repeat(" ", 256*1024) + valid, 413},
	} {
		if got := post(test.path, test.body); got != test.status {
			t.Errorf("%s %.80s: got %d, want %d", test.path, test.body, got, test.status)
		}
	}
	if response, err := http.Get(url); err != nil || response.StatusCode != 405 {
		t.Errorf("GET: %v %v", response, err)
	}
	// Two senders are there already.
	for i := range 99 {
		want := 200
		if i == 98 {
			want = 507
		}
		body := fmt.Sprintf(`{"token": "%s", "for": "%s", "messages": {}}`, fmt.Sprintf("%043d=", i), id)
		if got := post(secret, body); got != want {
			t.Fatalf("sender %d: got %d, want %d", i, got, want)
		}
	}
	want(0, map[int]string{1: "still possible"}, true, "1 to 0")
	want(1, nil, true, "still possible")
}

// Without a hash, or with a useless one, nobody gets in.
func TestWorkerWithoutSecret(t *testing.T) {
	for _, hash := range []string{"", "undefined", secret} {
		base := startWorker(t, hash)
		for _, path := range []string{"", "undefined", secret} {
			response, err := http.Post(base+path, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 404 {
				t.Errorf("hash %q, path %q: got %d", hash, path, response.StatusCode)
			}
		}
	}
}
