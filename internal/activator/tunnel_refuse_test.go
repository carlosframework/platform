package activator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// stoppedOutsideBackend is the fake backend with ExecBackend's
// StoppedOutside answer under the test's control.
type stoppedOutsideBackend struct {
	*fakeBackend
	stopped atomic.Bool
}

func (b *stoppedOutsideBackend) StoppedOutside(string) bool { return b.stopped.Load() }

// refuseBox is a real Service behind the production tunnel loop, its
// streams arriving from a fake hub's ClientConn (cc). Its instance waits in
// awaitStartup (a.Startup open) until the test stops the activator.
type refuseBox struct {
	a *Service
	b *stoppedOutsideBackend
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	cc       *http2.ClientConn
	drain    chan struct{}
	entered  chan struct{}
	appReads atomic.Int32
}

// replicaRoute is testRoute as one copy of a two-copy replica set.
func replicaRoute(host string) registry.Route {
	rt := testRoute(host)
	rt.Region, rt.Stateless = "fleet/pi", true
	rt.FleetBoxes, rt.Copies, rt.ReplicaRevision, rt.ReplicaIncarnation = `["box-1","box-2"]`, 2, 1, "life"
	return rt
}

func newRefuseBox(t *testing.T, rt registry.Route) *refuseBox {
	t.Helper()
	x := &refuseBox{b: &stoppedOutsideBackend{fakeBackend: &fakeBackend{}}, drain: make(chan struct{}), entered: make(chan struct{}, 4)}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	x.a = newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, &SplitBackend{Exec: x.b}, reg)
	x.a.Startup = make(chan struct{})
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	conns := make(chan *http2.ClientConn, 1)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, bufrw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		fmt.Fprintf(bufrw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: carlos-tunnel/1\r\nConnection: Upgrade\r\n\r\n")
		bufrw.Flush()
		//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
		cc, err := (&http2.Transport{}).NewClientConn(conn)
		if err != nil {
			t.Errorf("h2 client: %v", err)
			return
		}
		conns <- cc
	}))
	t.Cleanup(hub.Close)
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { x.appReads.Add(1); io.WriteString(w, "app") })
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x.entered <- struct{}{}
		if !x.a.ServeHTTP(w, r, rt, app) {
			app.ServeHTTP(w, r)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tunnelclient.Loop(ctx, tunnelclient.Config{URL: hub.URL, Name: "pi/box-1", Token: "t", Handler: handler, Drain: x.drain, Logf: func(string, ...any) {}})
	}()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case x.cc = <-conns:
	case <-time.After(5 * time.Second):
		t.Fatal("the box never connected")
	}
	return x
}

// TestServeRefusesBeforeAppRead (#511 R27) drives the real activator's
// serve: a fleet tunnel stream waits in awaitStartup, then the activator
// stops, so serve fails before its proxy runs (errStartupStopped, drill 3's
// box-2 answer). Once the box's tunnel drain has begun (any row), or when
// the app last ended outside the activator on a route with more than one
// copy, the stream is refused with REFUSED_STREAM and the app never read
// it; otherwise, a single-copy row stopped outside included (review round
// 3), and off a tunnel, it is answered 503 as before.
func TestServeRefusesBeforeAppRead(t *testing.T) {
	single := testRoute("shop.example.com")
	set := replicaRoute("shop.example.com")
	one := set
	one.Hibernate, one.Copies, one.FleetBoxes = false, 1, `["box-1"]`
	if !one.ValidReplicaProjection() {
		t.Fatal("invalid single-copy test route")
	}
	for _, c := range []struct {
		name            string
		rt              registry.Route
		drain, outside  bool
		retiring        bool
		wantRefusedCode bool
	}{
		{"shutdown begun, one copy", single, true, false, false, true},
		{"shutdown begun, two copies", set, true, false, false, true},
		{"app stopped outside, two copies", set, false, true, false, true},
		{"app stopped outside, one copy", single, false, true, false, false},
		{"app stopped outside, one assigned resident", one, false, true, false, false},
		// #511 R28 review round 2: the edge's retired-copy set.
		{"copy retiring, two copies", set, false, false, true, true},
		{"copy retiring, one copy", single, false, false, true, false},
		{"neither", set, false, false, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newRefuseBox(t, c.rt)
			x.b.stopped.Store(c.outside)
			x.a.SetRetiringCopy(func(string) bool { return c.retiring })
			type result struct {
				resp *http.Response
				err  error
			}
			res := make(chan result, 1)
			go func() {
				req, _ := http.NewRequest("POST", "https://shop.example.com/", strings.NewReader("order"))
				resp, err := x.cc.RoundTrip(req)
				res <- result{resp, err}
			}()
			<-x.entered
			if c.drain {
				close(x.drain)
			}
			x.a.lifeStop()
			r := <-res
			var se http2.StreamError
			refused := errors.As(r.err, &se) && se.Code == http2.ErrCodeRefusedStream
			// TestServeRefusesBeforeAppRead
			if refused != c.wantRefusedCode || x.appReads.Load() != 0 {
				t.Fatalf("%s: refused %v (%v), app reads %d", c.name, refused, r.err, x.appReads.Load())
			}
			if !c.wantRefusedCode && (r.err != nil || r.resp.StatusCode != http.StatusServiceUnavailable) {
				t.Fatalf("%s: want the 503 answer, got %v %v", c.name, r.resp, r.err)
			}
			if r.resp != nil {
				r.resp.Body.Close()
			}
		})
	}
	t.Run("off a tunnel", func(t *testing.T) {
		b := &stoppedOutsideBackend{fakeBackend: &fakeBackend{}}
		b.stopped.Store(true)
		reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
		if err != nil {
			t.Fatal(err)
		}
		a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, b, reg)
		a.Startup = make(chan struct{})
		a.lifeStop()
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("POST", "https://shop.example.com/", strings.NewReader("x")), testRoute("shop.example.com"), http.NotFoundHandler())
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("off a tunnel: %d, want the 503 answer", w.Code)
		}
	})
}

// TestStoppedOutsideFollowsTheRunUnit (#511 R27): the unit watcher records
// a run unit that ended without the activator asking it to stop, not one
// it stopped, and the host's next run unit clears it.
func TestStoppedOutsideFollowsTheRunUnit(t *testing.T) {
	const host = "shop.example.com"
	var running atomic.Bool
	b := &ExecBackend{
		UnitState: func(context.Context, string) (string, string, error) {
			if running.Load() {
				return "active", "inv", nil
			}
			return "inactive", "inv", nil
		},
		CgroupEvents: func(string, string) (bool, bool, error) { return running.Load(), running.Load(), nil },
		ObservePoll:  time.Millisecond,
	}
	unit, err := unitName(instancectl.RoleRun, host, 0)
	if err != nil {
		t.Fatal(err)
	}
	rt := registry.Route{Host: host, Kind: "instance"}
	exit := func(requested bool) {
		t.Helper()
		p := &unitProc{b: b, rt: rt, role: instancectl.RoleRun, unit: unit, slice: instancectl.SliceName(host), invocation: "inv", runDir: t.TempDir(), done: make(chan struct{})}
		p.stopRequested.Store(requested)
		go b.observe(p)
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			t.Fatal("the watcher never saw the exit")
		}
	}
	exit(true)
	if b.StoppedOutside(host) {
		t.Fatal("a stop the activator asked for counted as outside")
	}
	exit(false)
	// TestStoppedOutsideFollowsTheRunUnit
	if !b.StoppedOutside(host) {
		t.Fatal("an exit the activator did not ask for was not recorded")
	}
	running.Store(true)
	p, err := b.newUnitProcFor(rt, instancectl.RoleRun, 0, instancePaths{runDir: t.TempDir()}, instancectl.StartResponse{Unit: unit, InvocationID: "inv", Sandbox: execsandbox.EffectiveSystemd}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.StoppedOutside(host) {
		t.Fatal("the host's next run unit did not clear the record")
	}
	p.stopRequested.Store(true)
	running.Store(false)
	<-p.done
}
