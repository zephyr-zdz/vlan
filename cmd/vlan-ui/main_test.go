package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/webui"
)

func TestHandler(t *testing.T) {
	const host = "127.0.0.1:1234"
	var failure error
	running := "v0.8.0"
	handler := newHandler(host, "secret", "my-laptop", "v0.9.0", webui.Source{
		Status: func(context.Context) (node.Status, error) {
			return node.Status{Name: "laptop", Version: running}, failure
		},
		History: func(context.Context) (node.History, error) {
			return node.History{Peers: []node.PeerHistory{{Name: "nas"}}}, failure
		},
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
		{host, "/secret/status", 200, `"suggested_name":"my-laptop"`},
		{host, "/secret/status", 200, `"front_end":"v0.9.0","update":"`},
		{host, "/secret/history", 200, `"name":"nas"`},
		{host, "/secret/export", 200, `"name": "device-1"`},
		{host, "/wrong/history", 404, ""},
		{"evil.example:1234", "/secret/export", 403, ""},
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
	running = "v0.9.0"
	if w := get(host, "/secret/status"); strings.Contains(w.Body.String(), "update") {
		t.Errorf("the service is not older: got %s", w.Body)
	}
	for want, err := range map[string]error{
		`"problem":"unknown","error":"no running node"`: errors.New("no running node"),
		`"problem":"no-access"`:                         fmt.Errorf("cannot connect: %w", os.ErrPermission),
	} {
		failure = err
		if w := get(host, "/secret/status"); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), want) {
			t.Errorf("without a node: got %d %s, want %s", w.Code, w.Body, want)
		}
	}
	if w := get(host, "/secret/export"); w.Code != http.StatusNoContent {
		t.Errorf("an export without a node: got %d", w.Code)
	}
	failure = control.ErrTooOld
	if w := get(host, "/secret/history"); w.Code != http.StatusNotFound {
		t.Errorf("the history of an older node: got %d", w.Code)
	}
}

func TestWaitIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int64
		start := time.Now()
		go func() {
			for range 10 { // as slow as a page in the background
				time.Sleep(time.Minute)
				requests.Add(1)
			}
		}()
		waitIdle(t.Context(), &requests)
		if got := time.Since(start) - 10*time.Minute; got < idleExit || got > idleExit+10*time.Second {
			t.Errorf("ended %v after the last request, want %v", got, idleExit)
		}
	})
}
