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

	"github.com/carlosframework/platform/internal/edge"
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
	method, body string
	code         int
	got          string
}

func retireSend(srvURL, method, body string) retireResult {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srvURL+"/", rd)
	if err != nil {
		return retireResult{method, body, 0, err.Error()}
	}
	req.Host = "shop.example.com"
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return retireResult{method, body, 0, err.Error()}
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return retireResult{method, body, resp.StatusCode, string(b)}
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
	var appReads atomic.Int32
	sock := tmpSock(t)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appReads.Add(1)
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, "box-1 "+r.Method+" "+string(b))
	})}
	go app.Serve(ln)
	t.Cleanup(func() { app.Close() })
	reg1, err := registry.Open(filepath.Join(t.TempDir(), "box1.db"))
	if err != nil {
		t.Fatal(err)
	}
	row := registry.Route{Host: host, Kind: "instance", Status: "ready", Socket: sock, DBPath: filepath.Join(t.TempDir(), "shop.db"), Hibernate: true, Incarnation: 1,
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
	b := &fakeBackend{}
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Hour}, b, reg1)
	routes := &gatedRoutes{reg: reg1, release: make(chan struct{})}
	a.Routes = routes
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
	var reached1 atomic.Int32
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
	loop("box-1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached1.Add(1); boxEdge.ServeHTTP(w, r) }))
	var survivor atomic.Int32
	loop("box-2", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		survivor.Add(1)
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

	// Two requests choose box-1's row and wait in begin on one wake. The
	// hub picks copies in turn, and box-2 answers at once, so each is sent
	// until box-1's edge has it.
	var parked []chan retireResult
	for _, c := range []struct{ method, body string }{{"POST", "order"}, {"GET", ""}} {
		want := reached1.Load() + 1
		for landed := false; !landed; {
			ch := make(chan retireResult, 1)
			go func() { ch <- retireSend(srv.URL, c.method, c.body) }()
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
					if reached1.Load() >= want {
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
	if deleted, err := reg1.DeleteReplicaAssignment(*held); err != nil || !deleted {
		t.Fatalf("retire box-1's copy: %v %v", deleted, err)
	}
	if err := boxEdge.Reload(); err != nil {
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
	if appReads.Load() != 0 {
		t.Fatalf("box-1's app read %d of the held requests", appReads.Load())
	}
}
