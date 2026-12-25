package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/node"
)

func TestHandler(t *testing.T) {
	const host = "127.0.0.1:1234"
	var failure error
	handler := newHandler(host, "secret", func(context.Context) (node.Status, error) {
		return node.Status{Name: "laptop"}, failure
	})
	get := func(host, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	tests := []struct {
		host, path string
		code       int
		body       string
	}{
		{host, "/secret/", 200, "app.js"},
		{host, "/secret/app.js", 200, "fetch"},
		{host, "/secret/status", 200, `"name":"laptop"`},
		{host, "/", 404, ""},
		{host, "/status", 404, ""},
		{host, "/wrong/status", 404, ""},
		{"evil.example:1234", "/secret/status", 403, ""},
	}
	for _, test := range tests {
		w := get(test.host, test.path)
		if w.Code != test.code || !strings.Contains(w.Body.String(), test.body) {
			t.Errorf("%s%s: got %d %.80q", test.host, test.path, w.Code, w.Body)
		}
	}
	failure = errors.New("no running node")
	if w := get(host, "/secret/status"); w.Code != http.StatusBadGateway {
		t.Errorf("got %d without a node", w.Code)
	}
}
