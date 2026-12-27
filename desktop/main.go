// Command desktop is VLAN.app, the graphical front end in a window of its own. It shows the
// same page as vlan-ui, but needs neither a browser nor a port.
package main

import (
	"flag"
	"log"
	"strings"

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
			TitleBarStyle: mygo.TitleBarHidden, TrafficLightPosition: &mygo.Point{X: 20, Y: 20}, // over the page's own bar
			Hidden: true, BackgroundColor: "light-dark(#ffffff, #1b1e24)", // as in style.css
		})
		// File shares and screens belong to other apps. WebKit does not pass these links on.
		window.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
			if !strings.HasPrefix(e.URL, "smb://") && !strings.HasPrefix(e.URL, "vnc://") {
				return
			}
			e.PreventDefault()
			go func() {
				if err := mygo.Shell.OpenExternal(e.URL); err != nil {
					log.Print("cannot open the link: ", err)
				}
			}()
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
