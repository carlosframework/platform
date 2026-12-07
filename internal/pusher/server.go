// Package pusher is the box-local pusher (platform push submission design,
// docs/superpowers/specs/2026-11-20-platform-push-submission-design.md §5).
// An instance of a granted app submits an Apple push notification on its
// own control socket; the agent stamps it with that socket's route and
// forwards it here over /run/carlos-pusher/pusher.sock. The pusher admits
// only the agent's main process (decision 3), checks the app's topic grant
// and the instance's rate, signs an ES256 provider token with the APNs auth
// key only it can read, and sends to Apple over HTTP/2.
//
// It runs as uid carlos-pusher, under carlos-pusher.service, with no AWS
// credential and no bucket read (decision 4): its whole authority is the
// key and the grant file an operator writes into /etc/carlos-pusher.
//
// Device tokens and payloads are never logged, nor anything derived from
// them (decision 11).
package pusher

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

// Config is one pusher server.
type Config struct {
	// Listener is the socket systemd passed (ActivatedListener).
	Listener net.Listener
	// PeerOK decides each connection before a byte is read. Production
	// passes instancectl.EdgeMainPIDPeer(): uid carlos AND the MainPID of
	// carlos-edge.service. Nil refuses every connection.
	PeerOK func(net.Conn) error
	// Handler serves admitted connections. Nil serves NewHandler(nil, nil),
	// which is never healthy.
	Handler http.Handler
	// Logf is the journal; nil discards.
	Logf func(string, ...any)
}

// Serve serves cfg.Handler on cfg.Listener until ctx ends, with the peer
// rule applied inside Accept. It returns nil when ctx ended it.
func Serve(ctx context.Context, cfg Config) error {
	if cfg.Listener == nil {
		return errors.New("pusher: no listener")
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
		// A whole request is at most 8 KiB over a local socket; a peer
		// that trickles it is cut off.
		ReadTimeout: 10 * time.Second,
		// Past the agent's own 30 s forward timeout, and twice Apple's
		// 15 s request deadline (one ExpiredProviderToken retry): the
		// answer still reaches the agent before it gives up.
		WriteTimeout: 45 * time.Second,
	}
	// One request per connection: the agent dials afresh for every push.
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

// NewHandler is the pusher's routes: GET /v1/health, and POST /v1/send when
// send is not nil. healthy decides the health answer: 200 {"ok":true} while
// it returns nil, 503 {"ok":false} while it returns an error, which the box
// reports as not armed. A nil healthy is never healthy: a pusher that was
// not told whether its configuration loaded must not report armed.
func NewHandler(send http.Handler, healthy func() error) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if healthy == nil || healthy() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": false})
			return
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
// and the pusher refuses to start: it never binds the path itself, so the
// socket's owner and mode are always the socket unit's.
func ActivatedListener(getenv func(string) string, pid int) (net.Listener, error) {
	if getenv("LISTEN_PID") != strconv.Itoa(pid) {
		return nil, errors.New("no socket from systemd (LISTEN_PID does not name this process); carlos-pusher.socket starts this")
	}
	if n := getenv("LISTEN_FDS"); n != "1" {
		return nil, fmt.Errorf("LISTEN_FDS=%q, want 1", n)
	}
	f := os.NewFile(3, "pusher.sock")
	defer f.Close()
	return net.FileListener(f)
}
