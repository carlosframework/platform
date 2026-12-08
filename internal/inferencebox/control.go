package inferencebox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The control socket: HTTP over the root-only unix socket at ControlSocket,
// served by the running gateway (D5: no root process writes the database,
// so no root-owned -wal or -shm can lock the gateway out, and the confirm
// needs no store credentials).
//
//	GET  /restore          {"pending":bool,"evidence":Evidence}
//	POST /restore/confirm  {"fingerprint":"<16 hex>"}
//
// Every request first checks the peer's SO_PEERCRED uid: anything but 0 is
// 403, and nothing else is read. "Pending" is always the store's flag as
// Confirmed reads it (durable), never the server's readiness.
//
// A confirm answers:
//
//	409 {"error":"not_pending"}            the store reads confirmed
//	409 {"error":"fingerprint_mismatch"}   not the captured evidence's
//	200 {"confirmed":true}                 ConfirmRestore returned nil
//	200 {"confirmed":true,"recovery_error":"..."}
//	    it failed, but the store reads confirmed: plan 1's ConfirmRestore
//	    commits the flag and writes the sidecar before it recovers, so
//	    replication is permitted and the sweeper retries the recovery
//	503 {"confirmed":false,"error":"..."}  it failed and the store reads pending
//	503 {"state":"unknown","error":"..."}  it failed and the flag cannot be read

// Control protocol paths and error codes.
const (
	controlStatusPath  = "/restore"
	controlConfirmPath = "/restore/confirm"

	codeForbidden   = "forbidden"
	codeNotPending  = "not_pending"
	codeMismatch    = "fingerprint_mismatch"
	codeBadRequest  = "bad_request"
	codeNotFound    = "not_found"
	stateUnknown    = "unknown"
	maxConfirmBytes = 1 << 10
)

const (
	// confirmTimeout bounds one confirm: plan 1's ConfirmRestore and the
	// recovery it runs. A recovery cut short is retried by the sweeper.
	confirmTimeout = 60 * time.Second
	// durableTimeout bounds one read of the store's flag.
	durableTimeout = 15 * time.Second
	// controlShutdownGrace is how long Serve waits for a request in flight
	// once its ctx ends.
	controlShutdownGrace = 2 * time.Second
)

// errNoEvidence answers a database that reads pending when the gateway
// captured no evidence: it opened confirmed, and the file or its sidecar
// changed under it since, so a restart captures the facts. Its text is the
// approved reason.changed line, reused (fix round 1: no new copy); the
// client prints it inside msgConfirmStateUnreadable.
var errNoEvidence = errors.New(ReasonChanged)

// RestoreGate is the running gateway's side of a confirm: plan 1's
// *inference.Server. ConfirmRestore is Server.ConfirmRestore:
// store.ConfirmRestore (the flag cleared, the marker rotated and the
// sidecar written at once), then recovery.
type RestoreGate interface {
	RestorePending() bool
	ConfirmRestore(ctx context.Context) error
}

// controlReply is every control answer's body; the client reads the same
// type.
type controlReply struct {
	Pending       *bool     `json:"pending,omitempty"`
	Evidence      *Evidence `json:"evidence,omitempty"`
	Confirmed     *bool     `json:"confirmed,omitempty"`
	RecoveryError string    `json:"recovery_error,omitempty"`
	State         string    `json:"state,omitempty"`
	Error         string    `json:"error,omitempty"`
}

type confirmBody struct {
	Fingerprint string `json:"fingerprint"`
}

// Control serves the control socket.
type Control struct {
	ev      *Evidence // nil when the database opened confirmed
	gate    RestoreGate
	durable func(context.Context) (bool, error)
	dir     string
	now     func() time.Time // reserved (NewControl)

	// peerUID is the SO_PEERCRED seam; tests replace it.
	peerUID func(net.Conn) (uint32, error)
	// turn makes one confirm at a time: a second waits, then reads the
	// store confirmed and answers 409. A shutdown ends the wait.
	turn chan struct{}
	// queued, when set by a test, runs just before a confirm waits for
	// its turn.
	queued func()
	// grace is how long Shutdown waits for connections before closing
	// them (controlShutdownGrace; a test seam).
	grace time.Duration

	// life is Serve's lifetime: every handler's work derives from it, and
	// Serve cancels it first when it shuts down.
	life context.Context
	// mu guards closing. Once closing is set no handler starts, so
	// handlers.Wait never races a handlers.Add.
	mu       sync.Mutex
	closing  bool
	handlers sync.WaitGroup
}

// NewControl returns the control server: the brief's signature, which
// Task 4's serve calls. ev is the evidence captured at start, nil when the
// store opened confirmed. durable reads the store's flag read-only; serve
// passes func(ctx) { return Confirmed(ctx, DBPath) }. dir is the directory
// the socket is bound in (filepath.Dir(ControlSocket), systemd's
// RuntimeDirectory= with mode 0700): Serve refuses a listener outside it,
// or a dir that group or others can enter. now is the control server's
// clock, nil for time.Now. It is reserved: nothing the control socket
// answers depends on the time today, and the approved printout has no
// line that would show one (its "captured at" is the evidence's own
// CapturedAt).
func NewControl(ev *Evidence, gate RestoreGate, durable func(context.Context) (bool, error),
	dir string, now func() time.Time) *Control {
	if now == nil {
		now = time.Now
	}
	return &Control{ev: ev, gate: gate, durable: durable, dir: dir, now: now, peerUID: peerUID,
		turn: make(chan struct{}, 1), grace: controlShutdownGrace}
}

// Serve answers on ln until ctx ends, then shuts down and returns nil. It
// closes ln. A listener that is not a unix socket in dir, or a dir others
// can enter, is refused at once. Serve runs once per Control.
//
// Shutdown cancels every handler's work at once (a confirm in flight sees
// its ctx end; a confirm waiting its turn gives up), stops new requests,
// and returns only after every handler has returned, so a caller that
// closes the store after Serve returns closes it under no confirm or
// recovery (Task 4). A ConfirmRestore that ignored its ctx would hold
// Serve; plan 1's passes ctx to every store call.
func (c *Control) Serve(ctx context.Context, ln net.Listener) error {
	if err := c.check(ln); err != nil {
		ln.Close()
		return err
	}
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	c.life = life
	srv := &http.Server{
		BaseContext:       func(net.Listener) context.Context { return life },
		Handler:           http.HandlerFunc(c.serveHTTP),
		ConnContext:       c.connContext,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      confirmTimeout + durableTimeout + 5*time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	var err error
	served := false
	select {
	case err = <-done:
		served, err = true, fmt.Errorf("inference box: control: %w", err)
	case <-ctx.Done():
	}
	c.mu.Lock()
	c.closing = true
	c.mu.Unlock()
	stop()
	sctx, cancel := context.WithTimeout(context.Background(), c.grace)
	defer cancel()
	if serr := srv.Shutdown(sctx); serr != nil {
		srv.Close()
	}
	if !served {
		<-done
	}
	c.handlers.Wait()
	return err
}

// enter admits a handler unless Serve is shutting down.
func (c *Control) enter() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return false
	}
	c.handlers.Add(1)
	return true
}

// check refuses a control server with no gate or durable, a listener that
// is not a unix socket directly in dir, and a dir that is not a directory
// closed to group and others.
func (c *Control) check(ln net.Listener) error {
	if c.gate == nil || c.durable == nil || c.peerUID == nil {
		return errors.New("inference box: control: no gate or no durable flag")
	}
	info, err := os.Lstat(c.dir)
	if err != nil {
		return fmt.Errorf("inference box: control: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("inference box: control: %s must be a directory only its owner can enter; it is %s", c.dir, info.Mode())
	}
	a, ok := ln.Addr().(*net.UnixAddr)
	if !ok || a == nil {
		return fmt.Errorf("inference box: control: listener %v is not a unix socket", ln.Addr())
	}
	if filepath.Dir(a.Name) != filepath.Clean(c.dir) {
		return fmt.Errorf("inference box: control: socket %s is not in %s", a.Name, c.dir)
	}
	return nil
}

type peerKey struct{}

// peer is a connection's SO_PEERCRED result.
type peer struct {
	uid uint32
	err error
}

// connContext stamps each connection with its peer's uid, read once at
// accept (http.Server.ConnContext).
func (c *Control) connContext(ctx context.Context, conn net.Conn) context.Context {
	uid, err := c.peerUID(conn)
	return context.WithValue(ctx, peerKey{}, peer{uid: uid, err: err})
}

// rootPeer reports whether the request came from uid 0. A connection
// whose uid could not be read is not root.
func rootPeer(r *http.Request) bool {
	p, ok := r.Context().Value(peerKey{}).(peer)
	return ok && p.err == nil && p.uid == 0
}

func (c *Control) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !rootPeer(r) {
		reply(w, http.StatusForbidden, controlReply{Error: codeForbidden})
		return
	}
	if !c.enter() {
		// Shutting down: nothing was read or done.
		reply(w, http.StatusServiceUnavailable, controlReply{Confirmed: ptr(false), Error: context.Canceled.Error()})
		return
	}
	defer c.handlers.Done()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == controlStatusPath:
		c.status(w, r)
	case r.Method == http.MethodPost && r.URL.Path == controlConfirmPath:
		c.confirm(w, r)
	default:
		reply(w, http.StatusNotFound, controlReply{Error: codeNotFound})
	}
}

// status answers GET /restore.
func (c *Control) status(w http.ResponseWriter, r *http.Request) {
	confirmed, err := c.readDurable(r.Context())
	switch {
	case err != nil:
		reply(w, http.StatusServiceUnavailable, controlReply{State: stateUnknown, Error: err.Error()})
	case confirmed:
		reply(w, http.StatusOK, controlReply{Pending: ptr(false)})
	case c.ev == nil:
		reply(w, http.StatusServiceUnavailable, controlReply{State: stateUnknown, Error: errNoEvidence.Error()})
	default:
		reply(w, http.StatusOK, controlReply{Pending: ptr(true), Evidence: c.ev})
	}
}

// confirm answers POST /restore/confirm (the protocol above).
func (c *Control) confirm(w http.ResponseWriter, r *http.Request) {
	var body confirmBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxConfirmBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.More() {
		reply(w, http.StatusBadRequest, controlReply{Error: codeBadRequest})
		return
	}
	if c.queued != nil {
		c.queued()
	}
	stopping := func() {
		reply(w, http.StatusServiceUnavailable, controlReply{Confirmed: ptr(false), Error: c.life.Err().Error()})
	}
	select {
	case c.turn <- struct{}{}:
	case <-c.life.Done():
		stopping()
		return
	}
	defer func() { <-c.turn }()
	if c.life.Err() != nil { // the turn and the shutdown came together
		stopping()
		return
	}
	// The confirm's work belongs to Serve's lifetime, not the request's: a
	// client that goes away does not cut it short (its half-heard answer
	// is "result unknown"), and a shutdown does.
	base := c.life
	confirmed, err := c.readDurable(base)
	switch {
	case err != nil:
		reply(w, http.StatusServiceUnavailable, controlReply{State: stateUnknown, Error: err.Error()})
		return
	case confirmed:
		reply(w, http.StatusConflict, controlReply{Pending: ptr(false), Error: codeNotPending})
		return
	case c.ev == nil || c.ev.Fingerprint == "" || body.Fingerprint != c.ev.Fingerprint:
		reply(w, http.StatusConflict, controlReply{Pending: ptr(true), Error: codeMismatch})
		return
	}
	cctx, cancel := context.WithTimeout(base, confirmTimeout)
	cerr := c.gate.ConfirmRestore(cctx)
	cancel()
	if cerr == nil {
		reply(w, http.StatusOK, controlReply{Confirmed: ptr(true)})
		return
	}
	// The confirm failed somewhere: the store's flag says where.
	confirmed, err = c.readDurable(base)
	switch {
	case err != nil:
		reply(w, http.StatusServiceUnavailable, controlReply{State: stateUnknown,
			Error: fmt.Sprintf("%v; then reading the store: %v", cerr, err)})
	case confirmed:
		reply(w, http.StatusOK, controlReply{Confirmed: ptr(true), RecoveryError: cerr.Error()})
	default:
		reply(w, http.StatusServiceUnavailable, controlReply{Confirmed: ptr(false), Error: cerr.Error()})
	}
}

func (c *Control) readDurable(ctx context.Context) (bool, error) {
	dctx, cancel := context.WithTimeout(ctx, durableTimeout)
	defer cancel()
	return c.durable(dctx)
}

func reply(w http.ResponseWriter, status int, body controlReply) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func ptr[T any](v T) *T { return &v }
