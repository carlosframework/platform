package share

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/tunnelclient"
)

func TestParseTarget(t *testing.T) {
	for in, want := range map[string]Target{
		"3000":           {"tcp", "127.0.0.1:3000"},
		"localhost:3000": {"tcp", "127.0.0.1:3000"},
		"127.0.0.1:3000": {"tcp", "127.0.0.1:3000"},
		"[::1]:3000":     {"tcp", "[::1]:3000"},
		"./run/app.sock": {"unix", "./run/app.sock"},
		"/tmp/app.sock":  {"unix", "/tmp/app.sock"},
	} {
		if got, err := ParseTarget(in); err != nil || got != want {
			t.Errorf("ParseTarget(%q) = %v %v, want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"0", "70000", "example.com:80", "10.0.0.5:80", ":3000", "", "03000", "3000x"} {
		if _, err := ParseTarget(bad); !errors.Is(err, ErrTarget) {
			t.Errorf("ParseTarget(%q) = %v, want ErrTarget", bad, err)
		}
	}
}

func TestHandlerServesOnlyItsName(t *testing.T) {
	var mu sync.Mutex
	var seen []*http.Request
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
		io.WriteString(w, "hello")
	}))
	t.Cleanup(backend.Close)
	tgt, err := ParseTarget(strings.TrimPrefix(backend.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	h := Handler("demo", tgt, nil)
	do := func(vals ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://demo.bah.apps.example.com/x?y=1", nil)
		r.Host = "demo.bah.apps.example.com"
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		r.Header.Set("X-Forwarded-Host", "demo.bah.apps.example.com")
		r.Header.Set("X-Forwarded-Proto", "https")
		for _, v := range vals {
			r.Header.Add(tunnelclient.LinkAppHeader, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, vals := range [][]string{nil, {"other"}, {"demo", "demo"}, {""}} {
		if w := do(vals...); w.Code != http.StatusNotFound {
			t.Errorf("header %q = %d, want 404", vals, w.Code)
		}
	}
	mu.Lock()
	n := len(seen)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("the target saw %d refused requests", n)
	}
	if w := do("demo"); w.Code != http.StatusOK || w.Body.String() != "hello" {
		t.Fatalf("its own name = %d %q", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	r := seen[0]
	if r.Host != "demo.bah.apps.example.com" || r.URL.RequestURI() != "/x?y=1" ||
		r.Header.Get(tunnelclient.LinkAppHeader) != "" ||
		r.Header.Get("X-Forwarded-For") != "203.0.113.9" || r.Header.Get("X-Forwarded-Proto") != "https" ||
		r.Header.Get("X-Forwarded-Host") != "demo.bah.apps.example.com" {
		t.Fatalf("target got host %q uri %q headers %v", r.Host, r.URL.RequestURI(), r.Header)
	}
}

func TestHandlerUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "a.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "sock") })}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	h := Handler("demo", Target{"unix", sock}, nil)
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set(tunnelclient.LinkAppHeader, "demo")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || w.Body.String() != "sock" {
		t.Fatalf("socket target = %d %q", w.Code, w.Body.String())
	}
}

func TestHandlerDeadTargetLogsOnce(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	var logs []string
	h := Handler("demo", Target{"tcp", addr}, func(f string, a ...any) { logs = append(logs, f) })
	for i := 0; i < 3; i++ {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set(tunnelclient.LinkAppHeader, "demo")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("dead target = %d, want 502", w.Code)
		}
	}
	if len(logs) != 1 {
		t.Fatalf("logged %d times, want once", len(logs))
	}
}

// fakeConsole records Run's calls.
type fakeConsole struct {
	mu       sync.Mutex
	calls    []string
	status   error
	stop     StopResult
	statuses int
}

func (f *fakeConsole) note(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }
func (f *fakeConsole) MintShare(ctx context.Context, name string) (Grant, error) {
	f.note("mint")
	return Grant{LinkID: "0123456789ab", Token: "tok", Name: "demo", Channel: "link:0123456789ab/home",
		TunnelURL: "https://tunnel.example.com/register", ExpiresAt: time.Now().Add(8 * time.Hour)}, nil
}
func (f *fakeConsole) PublishShare(ctx context.Context, g Grant) (string, error) {
	f.note("publish")
	return "https://demo.bah.apps.example.com", nil
}
func (f *fakeConsole) ShareLive(ctx context.Context, g Grant) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses++
	return f.status
}
func (f *fakeConsole) StopShare(ctx context.Context, g Grant) StopResult {
	f.note("stop")
	return f.stop
}
func (f *fakeConsole) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// fakeLoop reports the states it is sent, records that it ran, and ends
// when its context does.
type fakeLoop struct {
	states  chan string
	started chan tunnelclient.Config
	ended   chan struct{}
}

func newFakeLoop() *fakeLoop {
	return &fakeLoop{states: make(chan string), started: make(chan tunnelclient.Config, 1), ended: make(chan struct{})}
}

func (l *fakeLoop) run(ctx context.Context, c tunnelclient.Config) {
	l.started <- c
	defer close(l.ended)
	for {
		select {
		case <-ctx.Done():
			return
		case s := <-l.states:
			c.OnState(s)
		}
	}
}

func TestRunPublishesAfterConnectAndStopsLoopFirst(t *testing.T) {
	fc := &fakeConsole{}
	fl := newFakeLoop()
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan string, 1)
	done := make(chan Result, 1)
	go func() {
		res, err := Run(ctx, fc, Target{"tcp", "127.0.0.1:1"}, "", Events{Ready: func(u string, g Grant) { ready <- u }},
			Options{Loop: fl.run, Tick: make(chan time.Time)})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	cfg := <-fl.started
	if cfg.Name != "link:0123456789ab/home" || cfg.Token != "tok" || cfg.URL != "https://tunnel.example.com/register" {
		t.Fatalf("loop config = %+v", cfg)
	}
	if got := fc.log(); len(got) != 1 {
		t.Fatalf("calls before connecting = %v, want only mint", got)
	}
	fl.states <- tunnelclient.StateConnected
	if u := <-ready; u != "https://demo.bah.apps.example.com" {
		t.Fatalf("ready url %q", u)
	}
	cancel()
	res := <-done
	<-fl.ended
	if res.Outcome != EndedHere || res.Stop != StopConfirmed {
		t.Fatalf("result = %+v", res)
	}
	if got := fc.log(); strings.Join(got, ",") != "mint,publish,stop" {
		t.Fatalf("calls = %v", got)
	}
}

func TestRunNeverConnected(t *testing.T) {
	fc := &fakeConsole{}
	fl := newFakeLoop()
	res, err := Run(t.Context(), fc, Target{"tcp", "127.0.0.1:1"}, "", Events{}, Options{Loop: fl.run, DialWindow: time.Millisecond})
	if err != nil || res.Outcome != NeverConnected {
		t.Fatalf("result = %+v %v", res, err)
	}
	if got := fc.log(); strings.Join(got, ",") != "mint,stop" {
		t.Fatalf("calls = %v", got)
	}
}

func TestRunStatusChecksAreRateLimited(t *testing.T) {
	fc := &fakeConsole{status: ErrStopped}
	fl := newFakeLoop()
	tick := make(chan time.Time)
	var nowMu sync.Mutex
	now := time.Unix(1_800_000_000, 0)
	clock := func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return now }
	done := make(chan Result, 1)
	ready := make(chan struct{})
	go func() {
		res, _ := Run(t.Context(), fc, Target{"tcp", "127.0.0.1:1"}, "", Events{Ready: func(string, Grant) { close(ready) }},
			Options{Loop: fl.run, Tick: tick, Now: clock})
		done <- res
	}()
	<-fl.started
	fl.states <- tunnelclient.StateConnected
	<-ready
	// Inside the first minute, neither redials nor ticks check: a check
	// would see the stop and end Run.
	for i := 0; i < 50; i++ {
		fl.states <- tunnelclient.StateReconnecting
		tick <- time.Now()
	}
	fc.mu.Lock()
	n := fc.statuses
	fc.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d status checks inside the first minute, want 0", n)
	}
	nowMu.Lock()
	now = now.Add(time.Minute)
	nowMu.Unlock()
	// A redial still queued in Run may make the minute's check before the
	// tick does; either way it is one check, and it ends Run.
	var res Result
	select {
	case tick <- time.Now():
		res = <-done
	case res = <-done:
	}
	if res.Outcome != EndedElsewhere {
		t.Fatalf("result = %+v", res)
	}
	fc.mu.Lock()
	n = fc.statuses
	fc.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d status checks, want exactly 1", n)
	}
	if got := fc.log(); strings.Join(got, ",") != "mint,publish" {
		t.Fatalf("calls = %v (a share stopped elsewhere sends no stop)", got)
	}
}

// After a permitted check, a redial and a tick arriving together, in either
// arrival order, still make no second check until another minute passes
// (branch review R2-2, R3-1). Every assertion follows a barrier: a tick
// inside the minute checks nothing, and Run takes a tick only from its
// select, so once the barrier is taken Run has finished whatever it took
// before. A redial still waiting in Run's queue when the clock moves can
// only stand in for the tick's check, so each count holds in every order.
func TestRunNoSecondCheckRightAfterOne(t *testing.T) {
	for _, tickFirst := range []bool{true, false} {
		fc := &fakeConsole{}
		fl := newFakeLoop()
		tick := make(chan time.Time)
		var nowMu sync.Mutex
		now := time.Unix(1_800_000_000, 0)
		clock := func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return now }
		advance := func(d time.Duration) { nowMu.Lock(); now = now.Add(d); nowMu.Unlock() }
		statuses := func() int { fc.mu.Lock(); defer fc.mu.Unlock(); return fc.statuses }
		ctx, cancel := context.WithCancel(t.Context())
		ready := make(chan struct{})
		done := make(chan Result, 1)
		go func() {
			res, _ := Run(ctx, fc, Target{"tcp", "127.0.0.1:1"}, "", Events{Ready: func(string, Grant) { close(ready) }},
				Options{Loop: fl.run, Tick: tick, Now: clock})
			done <- res
		}()
		<-fl.started
		fl.states <- tunnelclient.StateConnected
		<-ready
		tick <- time.Now() // barrier: Run is in its loop, its baseline set
		advance(time.Minute)
		tick <- time.Now() // permitted: one check, which answers fine
		tick <- time.Now() // barrier
		if n := statuses(); n != 1 {
			t.Fatalf("tickFirst=%v: %d checks after the permitted one, want 1", tickFirst, n)
		}
		if tickFirst {
			tick <- time.Now()
			fl.states <- tunnelclient.StateReconnecting
		} else {
			fl.states <- tunnelclient.StateReconnecting
			tick <- time.Now()
		}
		tick <- time.Now() // barrier
		if n := statuses(); n != 1 {
			t.Fatalf("tickFirst=%v: %d checks with both triggers inside the minute, want 1", tickFirst, n)
		}
		advance(time.Minute)
		tick <- time.Now()
		tick <- time.Now() // barrier
		if n := statuses(); n != 2 {
			t.Fatalf("tickFirst=%v: %d checks a minute later, want 2", tickFirst, n)
		}
		cancel()
		<-done
	}
}

// The hub marks a door call it sends down a channel with
// tunnelclient.CacheBypassHeader for a receiving edge (one-platform P15). A
// share has no edge: the mark never reaches its app, in any value.
func TestHandlerNeverPassesTheCacheBypassMark(t *testing.T) {
	var mu sync.Mutex
	var got []string
	var present bool
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got, present = r.Header[tunnelclient.CacheBypassHeader]
		mu.Unlock()
		io.WriteString(w, "hello")
	}))
	t.Cleanup(backend.Close)
	tgt, err := ParseTarget(strings.TrimPrefix(backend.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	h := Handler("demo", tgt, nil)
	for _, vals := range [][]string{{"1"}, {""}, {"1", "junk"}} {
		r := httptest.NewRequest("GET", "https://demo.bah.apps.example.com/x", nil)
		r.Host = "demo.bah.apps.example.com"
		r.Header.Set(tunnelclient.LinkAppHeader, "demo")
		r.Header[tunnelclient.CacheBypassHeader] = vals
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%q: %d %q", vals, w.Code, w.Body.String())
		}
		mu.Lock()
		if present {
			t.Errorf("the app saw %s = %q (sent %q)", tunnelclient.CacheBypassHeader, got, vals)
		}
		mu.Unlock()
	}
}
