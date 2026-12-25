// Command vlan-ui is the optional graphical front end. It shows the state of the
// node that runs on this machine in the default browser.
package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/node"
)

// idleExit ends the program some time after its page was closed. Browsers slow
// the page's requests down to one a minute while it is in the background.
const idleExit = 5 * time.Minute

//go:embed page
var page embed.FS

func main() {
	socket := flag.String("socket", "", "control socket of the node (default: that of the running node)")
	noBrowser := flag.Bool("no-browser", false, "print the address instead of opening it")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, *socket, *noBrowser); err != nil {
		fmt.Fprintln(os.Stderr, "vlan-ui:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, socket string, noBrowser bool) error {
	if socket == "" {
		var err error
		if socket, err = control.ClientSocket(); err != nil {
			return err
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	token := rand.Text()
	host := listener.Addr().String()
	address := "http://" + host + "/" + token + "/"

	var lastRequest atomic.Int64
	lastRequest.Store(time.Now().UnixNano())
	handler := newHandler(host, token, func(ctx context.Context) (node.Status, error) {
		lastRequest.Store(time.Now().UnixNano())
		return control.Status(ctx, socket)
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for time.Since(time.Unix(0, lastRequest.Load())) < idleExit {
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
		}
		cancel()
	}()
	defer context.AfterFunc(ctx, func() { server.Close() })()

	if noBrowser {
		fmt.Println(address)
	} else if err := openBrowser(address); err != nil {
		fmt.Printf("cannot open a browser (%v); open this address yourself:\n%s\n", err, address)
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// newHandler serves the page under /token/. The token keeps out other local
// users, and the Host check keeps out web pages that rebind their DNS name.
func newHandler(host, token string, status func(context.Context) (node.Status, error)) http.Handler {
	files, err := fs.Sub(page, "page")
	if err != nil {
		panic(err) // the directory is embedded at build time
	}
	mux := http.NewServeMux()
	mux.Handle("GET /"+token+"/", http.StripPrefix("/"+token, http.FileServerFS(files)))
	mux.HandleFunc("GET /"+token+"/status", func(w http.ResponseWriter, r *http.Request) {
		s, err := status(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s) // the page may have been closed
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src data:; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func openBrowser(address string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", address).Run()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", address).Run()
	}
	return exec.Command("xdg-open", address).Run()
}
