// echoapp is the e2e/vet test tenant: a minimal app honoring the platform
// contract — it accepts -socket (unix) or -addr (TCP), answers GET /healthz
// with "ok", and echoes its BUILD env everywhere else.
package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
)

func main() {
	socket := flag.String("socket", "", "unix socket to listen on")
	addr := flag.String("addr", "", "TCP host:port to listen on")
	flag.Parse()

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "echoapp BUILD=%s", os.Getenv("BUILD"))
	})

	network, address := "tcp", *addr
	if *socket != "" {
		network, address = "unix", *socket
		os.Remove(*socket)
	}
	ln, err := net.Listen(network, address)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := http.Serve(ln, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
