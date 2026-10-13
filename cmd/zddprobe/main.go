// Command zddprobe is the probe app for the zero-downtime deploy roll notes
// (docs/superpowers/plans/2026-10-07-zero-downtime-deploys-6-roll-notes.md).
// It serves HTTP on a unix socket. Every request sleeps 50 ms, so requests are
// in flight across a swap, then answers "ok <version>". SIGTERM or SIGINT
// drains in-flight requests, waiting at most 15 s, and exits 0.
//
// The platform starts an exec-backed instance as
// `<binary> --socket <sock> --db <db>`, and `carlos deploy`'s vet starts it as
// `<binary> -socket <sock>`. The probe takes both. It keeps no data, so --db
// is accepted and ignored.
//
// version is set at build time with -ldflags "-X main.version=...".
//
// With ZDDPROBE_TRACE=1 the probe writes one line, "serving", to stdout as a
// request enters the handler, so a test can tell a request is in flight
// before it signals. Without it the probe writes nothing to stdout.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

var version = "dev"

func main() {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	if err := run(os.Args[1:], sigs); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stop <-chan os.Signal) error {
	fs := flag.NewFlagSet("zddprobe", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	sock := fs.String("socket", "", "unix socket to serve on")
	fs.String("db", "", "accepted for the platform's argv and ignored")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sock == "" {
		return errors.New("zddprobe: --socket is required")
	}
	_ = os.Remove(*sock)
	l, err := net.Listen("unix", *sock)
	if err != nil {
		return err
	}

	trace := os.Getenv("ZDDPROBE_TRACE") == "1"
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if trace {
			fmt.Fprintln(os.Stdout, "serving")
		}
		time.Sleep(50 * time.Millisecond) // keep requests in flight across the switch
		_, _ = io.WriteString(w, "ok "+version+"\n")
	})
	srv := &http.Server{Handler: mux}

	drained := make(chan error, 1)
	go func() {
		<-stop
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		drained <- srv.Shutdown(ctx)
	}()
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-drained
}
