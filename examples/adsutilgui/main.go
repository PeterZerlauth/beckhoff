// Command adsutilgui is the graphical face of AdsUtil: it edits the AMS
// route table of a router settings file (the schema the official TcpRouter
// reads) in a dark, immediate-mode window — broadcast search, single-host
// search, status refresh and a route form with advanced settings. It shares
// the adsutility core with the command-line face (examples/adsutil).
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/PeterZerlauth/beckhoff/adsutility"
	"github.com/PeterZerlauth/beckhoff/adsutility/gui"
	"github.com/PeterZerlauth/beckhoff/adsutility/gui/x11"
)

func main() {
	file := flag.String("file", adsutility.DefaultRouteFile,
		"router settings file to edit")
	flag.Parse()
	state := NewAppState(*file)
	err := x11.Run("AdsUtil — AMS Route Manager", 1200, 780,
		func(frame *gui.Frame) bool { return drawUI(frame, state) },
		state.Busy)
	if err != nil {
		fmt.Fprintln(os.Stderr, "adsutilgui:", err)
		os.Exit(1)
	}
}
