// Package mailer is the box-local mailer (platform mail submission design,
// docs/superpowers/specs/2026-11-12-platform-mail-submission-design.md §5).
// An instance of a switched app submits a message on its own control
// socket; the agent stamps it with that socket's route and forwards it here
// over /run/carlos-mailer/mailer.sock. The mailer admits only the agent's
// main process (decision 3), checks the sender's policy, and sends through
// SES as the region's dedicated IAM user.
//
// It runs as uid carlos-mailer, under carlos-mailer.service. It never
// imports internal/mail: the wire types it shares with the console are in
// internal/mailwire, which keeps internal/mail's IAM and SES walks out of
// the root binary.
package mailer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

// Config is one mailer server.
type Config struct {
	// Listener is the socket systemd passed (ActivatedListener).
	Listener net.Listener
	// PeerOK decides each connection before a byte is read. Production
	// passes instancectl.EdgeMainPIDPeer(): uid carlos AND the MainPID of
	// carlos-edge.service. Nil refuses every connection.
	PeerOK func(net.Conn) error
	// Handler serves admitted connections. Nil serves NewHandler(nil, nil).
	Handler http.Handler
	// Logf is the journal; nil discards.
	Logf func(string, ...any)
}

// Serve serves cfg.Handler on cfg.Listener until ctx ends, with the peer
// rule applied inside Accept. It returns nil when ctx ended it.
func Serve(ctx context.Context, cfg Config) error {
	if cfg.Listener == nil {
		return errors.New("mailer: no listener")
	}
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	h := cfg.Handler
	if h == nil {
		h = NewHandler(nil, nil)
	}
	vetted := &vettedListener{Listener: cfg.Listener, ok: cfg.PeerOK, logf: logf, now: time.Now}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		// A whole request, body included, is at most 14 MiB over a local
		// socket; a peer that trickles it is cut off.
		ReadTimeout: 30 * time.Second,
		// Past the agent's own 60 s forward timeout: the answer to a slow
		// SES call still reaches the agent before it gives up.
		WriteTimeout: 90 * time.Second,
	}
	// One request per connection: the agent dials afresh for every message.
	srv.SetKeepAlivesEnabled(false)
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	err := srv.Serve(vetted)
	if errors.Is(err, http.ErrServerClosed) || ctx.Err() != nil {
		return nil
	}
	return err
}

// NewHandler is the mailer's routes: GET /v1/health, and POST /v1/send
// when send is not nil. healthy, when set, decides the health answer: 503
// while it returns an error, which the box reports as not armed.
func NewHandler(send http.Handler, healthy func() error) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if healthy != nil {
			if err := healthy(); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]bool{"ok": false})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	if send != nil {
		mux.Handle("POST /v1/send", send)
	}
	return mux
}

// ActivatedListener is the one socket systemd passed: LISTEN_PID names
// this process and LISTEN_FDS is 1, at fd 3. Anything else is an error,
// and the mailer refuses to start: it never binds the path itself, so the
// socket's owner and mode are always the socket unit's.
func ActivatedListener(getenv func(string) string, pid int) (net.Listener, error) {
	if getenv("LISTEN_PID") != strconv.Itoa(pid) {
		return nil, errors.New("no socket from systemd (LISTEN_PID does not name this process); carlos-mailer.socket starts this")
	}
	if n := getenv("LISTEN_FDS"); n != "1" {
		return nil, fmt.Errorf("LISTEN_FDS=%q, want 1", n)
	}
	f := os.NewFile(3, "mailer.sock")
	defer f.Close()
	return net.FileListener(f)
}
