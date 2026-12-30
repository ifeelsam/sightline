// fakeusbmuxd stands in for usbmuxd with one iPhone on a cable, so the hub can
// reach the app in the iPhone simulator "over USB":
//
//	fakeusbmuxd -socket /tmp/mux -app 127.0.0.1:27711 &
//	USBMUXD_SOCKET_ADDRESS=UNIX:/tmp/mux sightline run
package main

import (
	"flag"
	"log"
	"net"
	"os"

	"github.com/ifeelsam/sightline/server/internal/usbmux"
)

func main() {
	socket := flag.String("socket", "", "Unix socket to listen on")
	app := flag.String("app", "127.0.0.1:7701", "where the app listens")
	flag.Parse()
	os.Remove(*socket)
	ln, err := net.Listen("unix", *socket)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(usbmux.Fake(ln, *app))
}
