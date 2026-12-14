package activator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// gatedRoutes is the wake's route lookup (Service.Routes) over the box's
// registry, with every Get held until release closes: a wake that began
// before the copy retired reads the row only after it is gone.
type gatedRoutes struct {
	reg     *registry.Registry
	release chan struct{}
	entered atomic.Int32
}

func (g *gatedRoutes) Get(host string) (*registry.Route, error) {
	g.entered.Add(1)
	<-g.release
	return g.reg.Get(host)
}

type retireResult struct {
	method, body  string
	code          int
	got           string
	answer, retry string
}

func retireSend(srvURL, method, body string) retireResult {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srvURL+"/", rd)
	if err != nil {
		return retireResult{method: method, body: body, got: err.Error()}
	}
	req.Host = "shop.example.com"
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return retireResult{method: method, body: body, got: err.Error()}
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return retireResult{method, body, resp.StatusCode, string(b), resp.Header.Get("X-Carlos-Answer"), resp.Header.Get("Retry-After")}
}

func retireAwait(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
		time.Sleep(time.Millisecond)
	}
}

type copyGapRig struct {
	url                  string
	reg                  *registry.Registry
	held                 *registry.Route
	box                  *edge.Edge
	a                    *Service
	routes               *gatedRoutes
	reached, reads, peer atomic.Int32
	errors               atomic.Int32
}

func (g *copyGapRig) Add(_, _ string, r apperr.Record) {
	if r.Status == 503 {
		g.errors.Add(1)
	}
}

// The previous agent's wrapper exposed pool eligibility but hid
// StoppedOutside. Keep the real exec watcher state behind that interface.
type before1943 struct{ Backend }

func (b before1943) poolEligible(rt registry.Route) bool {
	return b.Backend.(*SplitBackend).poolEligible(rt)
}

type gapOptions struct{ restart, oldAgent, allStopping bool }

func newCopyGapRig(t *testing.T, opts gapOptions) *copyGapRig {
	t.Helper()
	g := &copyGapRig{}
	restart := opts.restart
	requireUnixSockets(t)
	const host = "shop.example.com"
	set := registry.Route{Host: host, Kind: registry.KindForward, Region: "fleet/pi", Account: "bab", App: "shop", Stateless: true,
		FleetBoxes: `["box-1","box-2"]`, Copies: 2, ReplicaRevision: 1, ReplicaIncarnation: "life"}

	// The hub.
	hubReg, err := registry.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := hubReg.UpsertFleet(registry.Fleet{Name: "pi", Account: "bab", Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"box-1", "box-2"} {
		sum := sha256.Sum256([]byte("tok-" + b))
		if err := hubReg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: b, TokenHash: hex.EncodeToString(sum[:]), Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := hubReg.PutForward(set); err != nil {
		t.Fatal(err)
	}
	hubEdge, err := edge.New(hubReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hubEdge)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_TUNNEL_HOST", u.Hostname())
	t.Setenv("CARLOS_FLEET", "")
	hub := edge.NewTunnelHub(u.Hostname(), nil)
	hubEdge.EnableTunnels(hub)
	// A copy is healthy while its channel is connected (no box-side probe):
	// the hub keeps choosing box-1 until a refusal ejects it.
	hubEdge.ReplicaProbe = func(_ context.Context, channel, h string) (replicas.Copy, error) {
		if hub.State(channel) != "connected" {
			return replicas.Copy{}, io.ErrUnexpectedEOF
		}
		row, err := hubReg.Get(h)
		if err != nil || row == nil {
			return replicas.Copy{}, errors.New("no row")
		}
		box := strings.TrimPrefix(channel, "pi/")
		return replicas.Copy{Host: h, Account: row.Account, App: row.App, Fleet: "pi", Box: box, BootID: "boot", Incarnation: row.ReplicaIncarnation,
			AssignmentRevision: row.ReplicaRevision, Generation: 10, Version: "v1", Digest: strings.Repeat("a", 64), State: "running", Healthy: true}, nil
	}
	if err := hubEdge.Reload(); err != nil {
		t.Fatal(err)
	}
	// The probing jobs end with the set (Sync), before the tunnels close.
	t.Cleanup(func() {
		hubReg.DeleteForward(host)
		hubEdge.Reload()
	})

	// box-1: the real activator behind a real box edge.
	hubEdge.EnableErrors(g)
	sock := tmpSock(t)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.reads.Add(1)
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, "box-1 "+r.Method+" "+string(b))
	})}
	go app.Serve(ln)
	t.Cleanup(func() { app.Close() })
	reg1, err := registry.Open(filepath.Join(t.TempDir(), "box1.db"))
	if err != nil {
		t.Fatal(err)
	}
	row := registry.Route{Host: host, Kind: "instance", Status: "ready", Socket: sock, DBPath: filepath.Join(t.TempDir(), "shop.db"), Hibernate: !restart, Incarnation: 1,
		Account: "bab", App: "shop", Provisioned: true, Region: "fleet/pi", Stateless: true,
		FleetBoxes: `["box-1","box-2"]`, Copies: 2, ReplicaRevision: 1, ReplicaIncarnation: "life"}
	if !edge.ManyCopies(row) {
		t.Fatalf("box-1's row is not a two-copy set: %+v", row)
	}
	if err := reg1.Upsert(row); err != nil {
		t.Fatal(err)
	}
	held, err := reg1.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	var b Backend = &fakeBackend{}
	if restart {
		exec := &ExecBackend{ServedPools: func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[""]`) }}
		exec.stoppedOutside.Store(host, true)
		b = &SplitBackend{Exec: exec, Unit: &UnitBackend{}}
		if opts.oldAgent {
			b = before1943{b}
		}
	}
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, b, reg1)
	routes := &gatedRoutes{reg: reg1, release: make(chan struct{})}
	a.Routes = routes
	if restart {
		now := time.Now()
		a.now = func() time.Time { return now }
	}
	t.Cleanup(func() {
		select {
		case <-routes.release:
		default:
			close(routes.release)
		}
	})
	boxEdge, err := edge.New(reg1, a)
	if err != nil {
		t.Fatal(err)
	}
	boxEdge.EnableErrors(g)
	// Each box's loop carries a drain, as the agent gives every fleet
	// channel (tunnelDrainFor): that is what arms the stream refusal. It
	// never closes here.
	loop := func(label string, h http.Handler) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		drain := make(chan struct{})
		go func() {
			defer close(done)
			tunnelclient.Loop(ctx, tunnelclient.Config{URL: srv.URL, Name: "pi/" + label, Token: "tok-" + label, Handler: h, Drain: drain, Logf: func(string, ...any) {}})
		}()
		t.Cleanup(func() { cancel(); <-done })
	}
	loop("box-1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { g.reached.Add(1); boxEdge.ServeHTTP(w, r) }))

	loop("box-2", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.peer.Add(1)
		if opts.allStopping {
			if !tunnelclient.Refuse(r) {
				t.Error("peer could not refuse stream")
			}
			return
		}
		body, _ := io.ReadAll(r.Body)
		io.WriteString(w, "box-2 "+r.Method+" "+string(body))
	}))
	retireAwait(t, "both copies live at the hub", func() bool {
		live := 0
		for _, c := range hubEdge.ReplicaSnapshots()[host].Copies {
			if c.Healthy {
				live++
			}
		}
		return live == 2
	})

	if restart {
		// Freeze the first backoff interval, independent of CI scheduling.
		a.mu.Lock()
		a.noteResidentStopLocked(&actEntry{host: host, route: row, stopWhy: StopExited})
		a.mu.Unlock()
	}
	g.url, g.reg, g.held, g.box, g.a, g.routes = srv.URL, reg1, held, boxEdge, a, routes
	return g
}

// #1943: systemd stopped the resident before signalling its edge. No
// tunnel drain yet, both copies still healthy in the hub's probe view.
func TestResidentExitBeforeTunnelDrain(t *testing.T) {
	for _, method := range []string{"GET", "POST"} {
		t.Run(method, func(t *testing.T) {
			g := newCopyGapRig(t, gapOptions{restart: true})
			body := ""
			if method == "POST" {
				body = "order"
			}
			for range 2 {
				res := retireSend(g.url, method, body)
				if res.code != 200 || res.got != "box-2 "+method+" "+body {
					t.Fatalf("%s during restart returned %d %q", method, res.code, res.got)
				}
			}
			if g.reached.Load() == 0 || g.reads.Load() != 0 || g.peer.Load() != 2 {
				t.Fatal("expected a refusal before the stopped app and one delivery per request")
			}
		})
	}
	t.Run("all stopping", func(t *testing.T) {
		g := newCopyGapRig(t, gapOptions{restart: true, allStopping: true})
		res := retireSend(g.url, "POST", "order")
		if res.code != 503 || res.answer != "replica-unavailable" || res.retry != "2" || g.reached.Load() != 1 || g.peer.Load() != 1 || g.reads.Load() != 0 {
			t.Fatalf("want each copy tried once then unavailable, got %+v, attempts %d/%d", res, g.reached.Load(), g.peer.Load())
		}
	})
	t.Run("old agent with current hub", func(t *testing.T) {
		g := newCopyGapRig(t, gapOptions{restart: true, oldAgent: true})
		for range 2 {
			res := retireSend(g.url, "GET", "")
			if res.code == 503 && res.answer == "resident-backoff" && g.errors.Load() == 0 {
				return
			}
		}
		t.Fatal("expected the old agent's resident-backoff 503, suppressed at both error sinks")
	})
}

// TestRetiringCopyRefusedInBegin is #511 R28 review round 2's witness
// through the REAL activator. A hub Edge and TunnelHub serve a two-copy
// set of shop.example.com on fleet pi; box-1 is a real box Edge whose
// asleep copy the real Service runs, behind the production tunnel loop;
// box-2 is the survivor.
//
// A POST and a GET choose box-1's row and enter the activator's begin:
// the first starts a wake, both wait on it (the wake's registry read is
// held). box-1's copy then retires: its row is dropped as its provision
// pass drops it (DeleteReplicaAssignment), and its edge reloads, which
// records the retired copy and runs RetireExcept on the waking entry. The
// wake then reads the row, finds it gone and fails; begin returns that
// failure before any app read, and serveWakeErrorBeforeApp refuses both
// (the copy is retiring by the edge's retired-copy set). The hub serves
// both from box-2: no 503, and box-1's app reads neither.
//
// Without the retiring condition both get box-1's wake-failed 503.
func TestRetiringCopyRefusedInBegin(t *testing.T) {
	const host = "shop.example.com"
	g := newCopyGapRig(t, gapOptions{})
	a, routes := g.a, g.routes
	// Two requests choose box-1's row and wait in begin on one wake. The
	// hub picks copies in turn, and box-2 answers at once, so each is sent
	// until box-1's edge has it.
	var parked []chan retireResult
	for _, c := range []struct{ method, body string }{{"POST", "order"}, {"GET", ""}} {
		want := g.reached.Load() + 1
		for landed := false; !landed; {
			ch := make(chan retireResult, 1)
			go func() { ch <- retireSend(g.url, c.method, c.body) }()
			deadline := time.After(5 * time.Second)
			for waiting := true; waiting; {
				select {
				case res := <-ch:
					if res.code != http.StatusOK || !strings.HasPrefix(res.got, "box-2 ") {
						t.Fatalf("%s on the survivor: %d %q", c.method, res.code, res.got)
					}
					waiting = false
				case <-deadline:
					t.Fatalf("%s never landed", c.method)
				case <-time.After(time.Millisecond):
					if g.reached.Load() >= want {
						parked = append(parked, ch)
						landed, waiting = true, false
					}
				}
			}
		}
	}
	retireAwait(t, "the wake's registry read", func() bool { return routes.entered.Load() >= 1 })
	retireAwait(t, "both requests waiting on the wake", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[host]
		return e != nil && e.state == actWaking
	})
	time.Sleep(50 * time.Millisecond) // the second request reaches begin's wait

	// box-1's copy retires while they wait.
	if deleted, err := g.reg.DeleteReplicaAssignment(*g.held); err != nil || !deleted {
		t.Fatalf("retire box-1's copy: %v %v", deleted, err)
	}
	if err := g.box.Reload(); err != nil {
		t.Fatal(err)
	}
	retireAwait(t, "RetireExcept to retire the waking entry", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[host]
		return e != nil && e.retired
	})
	close(routes.release)
	for _, ch := range parked {
		res := <-ch
		// TestRetiringCopyRefusedInBegin
		if res.code != http.StatusOK || res.got != "box-2 "+res.method+" "+res.body {
			t.Errorf("a request held in begin across the retirement: %s %d %q, want box-2's answer", res.method, res.code, res.got)
		}
	}
	if g.reads.Load() != 0 {
		t.Fatalf("box-1's app read %d of the held requests", g.reads.Load())
	}
}
