// Command rootfswitness is the dev-box witness for rootfs apps (spec §8,
// "The isolation probe in rootfs mode, run on a dev box"; plan 2 task 10).
// It is a static test app, as cmd/zddprobe is, that the operator ships as a
// rootfs release and wakes on the dev fleet box, then reads what the
// isolation looks like from the inside.
//
//	rootfswitness                   serve HTTP on $CARLOS_SOCKET
//	rootfswitness worker            run as a worker process: log a line and wait
//	rootfswitness make-oci SRC DST  write SRC as an OCI image layout at DST
//
// There are no flags: a rootfs app gets its socket from the environment
// (spec §5.2), and exits 1 with a line on stderr when CARLOS_SOCKET is
// unset. GET / answers 200 "ok". GET /facts answers the facts in facts.go.
// SIGTERM and SIGINT drain in-flight requests and exit 0.
//
// The witness is not a general tool. The one thing it does on a caller's
// say-so is a TCP connect for GET /facts?try=<addr:port>, and it makes that
// connect only to an address the operator listed in its own WITNESS_DIAL
// variable (set in the processes file). Any other address is answered
// without a connect.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	args := os.Args[1:]
	// Only the two long-running modes handle SIGTERM and SIGINT. make-oci
	// keeps the default, so Ctrl-C stops it at once.
	var stop <-chan os.Signal
	if len(args) == 0 || args[0] == "worker" {
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
		stop = sigs
	}
	if err := dispatch(args, stop); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func dispatch(args []string, stop <-chan os.Signal) error {
	switch {
	case len(args) == 0:
		return serve(os.Getenv("CARLOS_SOCKET"), realSources(defaultPaths), stop)
	case args[0] == "worker" && len(args) == 1:
		return worker(os.Stdout, 10*time.Second, stop)
	case args[0] == "make-oci" && len(args) == 3:
		return writeOCILayout(args[1], args[2], 0o777|fs.ModeSticky)
	}
	return errors.New("usage: rootfswitness | rootfswitness worker | rootfswitness make-oci <src-dir> <dst-dir>")
}

// serve listens on the unix socket sock and serves until stop, then drains
// for at most 15 s.
func serve(sock string, src sources, stop <-chan os.Signal) error {
	if sock == "" {
		return errors.New("rootfswitness: CARLOS_SOCKET is not set")
	}
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: handler(src)}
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

// handler is GET / and GET /facts.
func handler(src sources) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /facts", func(w http.ResponseWriter, r *http.Request) {
		f := gather(r.Context(), src, r.URL.Query().Get("try"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f)
	})
	return mux
}

// worker is the witness run as a worker process: it logs a line when it
// starts and one every interval, and returns nil on a signal. It touches
// no socket: a worker has none.
func worker(out io.Writer, every time.Duration, stop <-chan os.Signal) error {
	fmt.Fprintln(out, "rootfswitness worker: started")
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			fmt.Fprintln(out, "rootfswitness worker: stopping")
			return nil
		case <-t.C:
			fmt.Fprintln(out, "rootfswitness worker: alive")
		}
	}
}
