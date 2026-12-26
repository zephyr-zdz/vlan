package mailbox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestCheck(t *testing.T) {
	for url, valid := range map[string]bool{
		"https://a.example.workers.dev/" + secret:          true,
		"http://a.example/" + secret:                       false,
		"https:///" + secret:                               false,
		"https://user@a.example/" + secret:                 false,
		"https://a.example/" + secret + "?a=b":             false,
		"https://a.example/" + secret + "#a":               false,
		"https://a.example/short":                          false,
		"https://a.example/" + strings.Repeat("a", maxURL): false,
		"": false, "%": false,
	} {
		if err := Check(url); (err == nil) != valid {
			t.Errorf("%s: %v", url, err)
		}
	}
}

func TestExchange(t *testing.T) {
	want := Request{Token: []byte{1, 2}, For: "me", Messages: map[string][]byte{"you": {3}}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /secret", func(w http.ResponseWriter, r *http.Request) {
		var got Request
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, %v", got, err)
		}
		_, _ = w.Write([]byte(`{"stored": true, "messages": ["BA=="], "later": 1}`))
	})
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/secret", http.StatusTemporaryRedirect)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	reply, err := Exchange(context.Background(), server.URL+"/secret", want)
	if err != nil || !reply.Stored || len(reply.Messages) != 1 || reply.Messages[0][0] != 4 {
		t.Errorf("got %+v, %v", reply, err)
	}
	for _, path := range []string{"/moved", "/wrong"} {
		if _, err := Exchange(context.Background(), server.URL+path, want); err == nil {
			t.Errorf("%s: no error", path)
		}
	}
	server.Close()
	if _, err := Exchange(context.Background(), server.URL+"/secret", want); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("got %v", err)
	}
}

func TestNames(t *testing.T) {
	a, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	b, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if ID("m", a.Public()) != ID("m", a.Public()) || ID("m", a.Public()) == ID("m", b.Public()) || ID("m", a.Public()) == ID("n", a.Public()) {
		t.Error("IDs must depend on the node and the mailbox, and on nothing else")
	}
	if ta, tb := string(Token("m", a)), string(Token("m", b)); ta == tb || ta == string(Token("n", a)) || len(ta) != 32 {
		t.Error("tokens must depend on the node and the mailbox")
	}
}
