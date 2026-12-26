// Command desktop is VLAN.app, the graphical front end in a window of its own. It shows the
// same page as vlan-ui, but needs neither a browser nor a port.
package main

import (
	"flag"
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/protocol"

	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/webui"
)

func main() {
	socket := flag.String("socket", "", "control socket of the node (default: that of the running node)")
	flag.Parse()
	if !mygo.App.RequestSingleInstanceLock() {
		return // the running one comes to the front
	}
	var window *mygo.Window
	mygo.App.OnSecondInstance(func([]string, string) {
		if window != nil {
			window.Restore()
			window.Focus()
		}
	})
	// Only the pages of this app can reach the scheme.
	if err := protocol.Handle("mygo", webui.Handler(hosts.SuggestName(), "v"+mygo.App.Version(), webui.Node(*socket))); err != nil {
		log.Fatal(err)
	}
	mygo.App.WhenReady(func() {
		window = mygo.NewWindow(mygo.WindowOptions{
			Title: "VLAN", URL: "/", StateKey: "main",
			Width: 1000, Height: 760, MinWidth: 480, MinHeight: 320,
			Hidden: true, BackgroundColor: "light-dark(#f6f7f9, #15171a)", // as in style.css
		})
		window.OnReadyToShow(window.Show)
		window.Page().OnDownloadDone(func(d *mygo.Download) {
			if d.Err != nil {
				log.Print("cannot save the history: ", d.Err)
				return
			}
			mygo.Shell.ShowItemInFolder(d.Path)
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
