// Command vlan-ui is the optional graphical front end. It shows the state of the
// node that runs on this machine in the default browser.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/webui"
)

// idleExit ends the program some time after its page was closed. Browsers slow
// the page's requests down to one a minute while it is in the background.
const idleExit = 5 * time.Minute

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
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	token := rand.Text()
	host := listener.Addr().String()
	address := "http://" + host + "/" + token + "/"

	var requests atomic.Int64
	from := webui.Node(socket)
	status := from.Status
	from.Status = func(ctx context.Context) (node.Status, error) {
		requests.Add(1)
		return status(ctx)
	}
	handler := newHandler(host, token, hosts.SuggestName(), version(), from)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		waitIdle(ctx, &requests)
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

// version returns the version of this program, which Go takes from the tag of the commit.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return info.Main.Version
}

// waitIdle returns once no request has come for idleExit. It counts its own ticks and does
// not compare times, because a clock may go on while the computer sleeps. The page cannot
// ask then, and the program would end as soon as the computer wakes up.
func waitIdle(ctx context.Context, requests *atomic.Int64) {
	const every = 10 * time.Second
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	seen := requests.Load()
	for idle := time.Duration(0); idle < idleExit; {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		idle += every
		if n := requests.Load(); n != seen {
			seen, idle = n, 0
		}
	}
}

// newHandler serves the page under /token/. The token keeps out other local
// users, and the Host check keeps out web pages that rebind their DNS name.
func newHandler(host, token, name, version string, from webui.Source) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/"+token+"/", http.StripPrefix("/"+token, webui.Handler(name, version, from)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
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
