//go:build linux

package edge

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestReplicaConsoleSocketSelected: with no operator endpoint, root's
// exclusive record and the console's socket take the call, with the hub's
// version header, and the route scan's console gets nothing.
func TestReplicaConsoleSocketSelected(t *testing.T) {
	f := newFleetSocketFixture(t)
	e, routeHits := socketEdge(t, f)
	if e.LastReplicaConsoleCall() != nil {
		t.Fatal("a call recorded before any call")
	}
	w := postBoxCall(t, e)
	if w.Code != 200 || w.Body.String() != "socket" || f.hits.Load() != 1 || routeHits.Load() != 0 {
		t.Fatalf("%d %q socket %d route %d", w.Code, w.Body.String(), f.hits.Load(), routeHits.Load())
	}
	if v := w.Header().Get("X-Carlos-Version"); v == "" || v == "route-version" {
		t.Fatalf("version header %q, want the hub's build", v)
	}
	if c := e.LastReplicaConsoleCall(); c == nil || c.Source != ReplicaConsoleSourceSocket || c.Result != "ok" || c.At.IsZero() {
		t.Fatalf("last call %+v", c)
	}
	if err := e.ConsoleFleetSocketReady(); err != nil {
		t.Fatalf("ready: %v", err)
	}
}

// TestReplicaConsoleSocketDialFailure: the socket chosen, then gone before
// the dial (the console stopping): 502 with no version header, which the
// box reads as the console unreachable, and no other upstream stands in.
func TestReplicaConsoleSocketDialFailure(t *testing.T) {
	f := newFleetSocketFixture(t)
	e, routeHits := socketEdge(t, f)
	_ = f.srv.Close() // closes the listener; the socket file stays, refusing
	w := postBoxCall(t, e)
	if w.Code != http.StatusBadGateway || w.Header().Get("X-Carlos-Version") != "" || routeHits.Load() != 0 || f.hits.Load() != 0 {
		t.Fatalf("%d version %q route %d socket %d", w.Code, w.Header().Get("X-Carlos-Version"), routeHits.Load(), f.hits.Load())
	}
	if c := e.LastReplicaConsoleCall(); c == nil || c.Source != ReplicaConsoleSourceSocket || c.Result != "502" {
		t.Fatalf("last call %+v", c)
	}
}

// TestReplicaConsoleSocketResults: the console's own refusals are recorded
// as the status it answered.
func TestReplicaConsoleSocketResults(t *testing.T) {
	f := newFleetSocketFixture(t)
	e, _ := socketEdge(t, f)
	for _, tc := range []struct {
		code  int
		early bool
	}{{401, false}, {500, false}, {500, true}, {200, true}} {
		code := tc.code
		f.code.Store(int32(code))
		f.early.Store(tc.early)
		// httptest's recorder keeps the first status written, 103 here, so
		// the final answer is checked through the last-call record below.
		if w := postBoxCall(t, e); !tc.early && w.Code != code {
			t.Fatalf("answered %d, want %d", w.Code, code)
		}
		want := strconv.Itoa(code)
		if code == 200 {
			want = "ok"
		}
		// An informational 103 before the final answer is not the result
		// (task 4 review R1 P2-2).
		if c := e.LastReplicaConsoleCall(); c == nil || c.Source != ReplicaConsoleSourceSocket || c.Result != want {
			t.Fatalf("early=%v: last call %+v, want %s", tc.early, c, want)
		}
	}
}

// TestReplicaConsoleSocketIgnoresRouteRows: a record writer's rows (an
// account console.service row at another upstream) change nothing while
// the socket is used.
func TestReplicaConsoleSocketIgnoresRouteRows(t *testing.T) {
	f := newFleetSocketFixture(t)
	e, routeHits := socketEdge(t, f)
	var injectedHits atomic.Int32
	injected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { injectedHits.Add(1) }))
	defer injected.Close()
	if err := e.reg.Upsert(registry.Route{Host: "injected.test", Account: "x", App: "console", Unit: "console.service", Kind: "instance", Addr: injected.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if w := postBoxCall(t, e); w.Body.String() != "socket" || injectedHits.Load() != 0 || routeHits.Load() != 0 {
		t.Fatalf("%q injected %d route %d", w.Body.String(), injectedHits.Load(), routeHits.Load())
	}
}

// TestDialConsoleFleetRefusesAForeignListener: the one dial to the fleet
// socket proves the listener's uid (SO_PEERCRED) before anything is
// written; a listener under any other uid is closed on with not a byte
// sent (Paul's cut 3, 2026-11-24).
func TestDialConsoleFleetRefusesAForeignListener(t *testing.T) {
	dir, err := os.MkdirTemp("", "cfp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan int, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b, _ := io.ReadAll(c)
			c.Close()
			got <- len(b)
		}
	}()
	c, err := dialConsoleFleet(t.Context(), sock, os.Getuid()+1)
	if err == nil {
		c.Close()
		t.Fatal("a listener under another uid was accepted")
	}
	if !strings.Contains(err.Error(), "not the console's") {
		t.Fatalf("err = %v", err)
	}
	if n := <-got; n != 0 {
		t.Fatalf("%d bytes reached the foreign listener", n)
	}
	c, err = dialConsoleFleet(t.Context(), sock, os.Getuid())
	if err != nil {
		t.Fatalf("own listener refused: %v", err)
	}
	c.Close()
}
