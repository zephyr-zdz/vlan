// Package webui is the page that shows the state of the node on this machine. The programs
// vlan-ui and VLAN.app show it in a browser and in a window of its own.
package webui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/service"
)

//go:embed page
var page embed.FS

// answer is what the page gets. Without a node only the problem is set.
type answer struct {
	node.Status
	SuggestedName string          `json:"suggested_name"`      // for letting this device in
	FrontEnd      string          `json:"front_end,omitempty"` // its version, if the service is older
	Update        string          `json:"update,omitempty"`    // the command for that case
	Problem       service.Problem `json:"problem,omitempty"`
	ByUser        bool            `json:"by_user,omitempty"` // the service needs no root rights
	Error         string          `json:"error,omitempty"`
}

// Source is the node, as seen from here.
type Source struct {
	Status  func(context.Context) (node.Status, error)
	History func(context.Context) (node.History, error)
}

// Node returns the node that listens on socket, or the running one if that is empty. It
// looks for that one each time, since the node may start later than the front end.
func Node(socket string) Source {
	find := func() (string, error) {
		if socket != "" {
			return socket, nil
		}
		return control.ClientSocket()
	}
	return Source{
		Status: func(ctx context.Context) (node.Status, error) {
			socket, err := find()
			if err != nil {
				return node.Status{}, err
			}
			return control.Status(ctx, socket)
		},
		History: func(ctx context.Context) (node.History, error) {
			socket, err := find()
			if err != nil {
				return node.History{}, err
			}
			return control.History(ctx, socket)
		},
	}
}

// Handler serves the page and what it asks for. The caller has to keep others out. The
// name is a suggestion for a device that has none yet, and the version that of the front end.
func Handler(name, version string, from Source) http.Handler {
	files, err := fs.Sub(page, "page")
	if err != nil {
		panic(err) // the directory is embedded at build time
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		s, err := from.Status(r.Context())
		a := answer{Status: s, SuggestedName: name}
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			a.Problem, a.Error, a.ByUser = service.Diagnose(err), err.Error(), service.ByUser()
			w.WriteHeader(http.StatusBadGateway)
		} else if older(s.Version, version) {
			a.FrontEnd, a.Update = version, service.UpdateCommand()
		}
		_ = json.NewEncoder(w).Encode(a) // the page may have been closed
	})
	history := func(w http.ResponseWriter, r *http.Request, file string) {
		h, err := from.History(r.Context())
		if err != nil && file != "" {
			// The link is followed as any other, since WebKit cannot download from the
			// scheme of VLAN.app by the attribute. This keeps the page, which soon shows
			// what is wrong. An error would replace it, in a window without a back button.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err != nil {
			code := http.StatusBadGateway
			if errors.Is(err, control.ErrTooOld) {
				code = http.StatusNotFound
			}
			http.Error(w, err.Error(), code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		encoder := json.NewEncoder(w)
		if file != "" {
			h = h.Redacted()
			w.Header().Set("Content-Disposition", `attachment; filename="`+file+`"`)
			encoder.SetIndent("", "  ")
		}
		_ = encoder.Encode(h)
	}
	mux.HandleFunc("GET /history", func(w http.ResponseWriter, r *http.Request) { history(w, r, "") })
	mux.HandleFunc("GET /export", func(w http.ResponseWriter, r *http.Request) { history(w, r, "vlan-history.json") })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src data:; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}
