// Command router starts the AMS router from the settings.json in its working
// directory. Run it from this directory (cd examples/router) so the bundled
// settings.json is picked up. The file layout matches the official Beckhoff
// router's appsettings.json, so the same configuration drives both routers.
package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/PeterZerlauth/beckhoff/router"
)

func main() {
	rt := router.NewRouter()
	if err := rt.Start(); err != nil {
		log.Fatal(err)
	}
	defer rt.Stop()
	log.Println("AMS router listening on 127.0.0.1:48898")

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
}
