package host

// A fleet box's runs over the console's run door (rootfs apps Plan 6 Task
// 16, ruling R7): the real runsWorker, its chunker and its execute, over
// relayRunSink, against a fake run door that makes the writes the console
// makes (the console's own side is apirunsbox_test.go's). The box's store
// refuses every Put and Delete, as the fleet store door does. Account bah,
// app shop, host shop.example.com. Linux-only, beside the fake launcher it
// uses (runexec_linux_test.go).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
	"github.com/carlosframework/platform/internal/s3fake"
)

const relayHost = "shop.example.com"

var relayAcct = domains.Sqid(7)

// doorStore is a fleet box's view of the bucket: reads pass, every write
// is refused, and every write attempted is counted.
type doorStore struct {
	release.Store
	writes atomic.Int32
	// grantGets counts reads of run grants.
	grantGets atomic.Int32
}

var errDoorRefuses = errors.New("store door: a fleet box may not write here")

func (d *doorStore) Put(context.Context, string, []byte, string) (string, error) {
	d.writes.Add(1)
	return "", errDoorRefuses
}

func (d *doorStore) Delete(context.Context, string) error {
	d.writes.Add(1)
	return errDoorRefuses
}

func (d *doorStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, "/grant.json") {
		d.grantGets.Add(1)
	}
	return d.Store.Get(ctx, key)
}

// fakeRunDoor plays the console's run door over bucket, the writable
// store: the pickup CAS for the hello's box and boot, each chunk, the
// result (with the console's End back), the finish, and rule 5's lost
// result when the connection drops after the pickup.
type fakeRunDoor struct {
	t      *testing.T
	bucket release.Store
	ts     *httptest.Server

	// answer, when set, replaces the pickup: what to send for the hello,
	// and nothing is written. hold, when set, is waited on before the
	// answer. silent sends no answer at all. dropAfter, when not 0, closes
	// the connection after that many chunks.
	answer    func(interactive.RunHello) interactive.RunPicked
	hold      chan struct{}
	silent    bool
	dropAfter int

	mu      sync.Mutex
	dials   int
	headers []http.Header
	hellos  []interactive.RunHello
	// over gets a value when a connection's handling has finished; conns
	// joins them.
	over  chan struct{}
	conns sync.WaitGroup
}

func newFakeRunDoor(t *testing.T, bucket release.Store) *fakeRunDoor {
	t.Helper()
	d := &fakeRunDoor{t: t, bucket: bucket, over: make(chan struct{}, 16)}
	srv := interactive.NewServer(func(ws *websocket.Conn) {
		ws.MaxPayloadBytes = interactive.RunMaxFrame
		defer func() { d.over <- struct{}{} }()
		d.serve(ws)
	})
	d.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.dials++
		d.headers = append(d.headers, r.Header.Clone())
		d.mu.Unlock()
		d.conns.Add(1)
		defer d.conns.Done()
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(d.ts.Close)
	return d
}

func (d *fakeRunDoor) dialed() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dials
}

func (d *fakeRunDoor) serve(ws *websocket.Conn) {
	defer ws.Close()
	ctx := context.Background()
	kind, payload, err := interactive.Receive(ws)
	var hello interactive.RunHello
	if err != nil || kind != interactive.KindOpen || json.Unmarshal(payload, &hello) != nil {
		return
	}
	d.mu.Lock()
	d.hellos = append(d.hellos, hello)
	d.mu.Unlock()
	if d.hold != nil {
		<-d.hold
	}
	if d.silent {
		for {
			if _, _, err := interactive.Receive(ws); err != nil {
				return
			}
		}
	}
	send := func(kind byte, v any) {
		raw, _ := json.Marshal(v)
		_ = interactive.SendFrame(ws, kind, raw, interactive.RunMaxFrame)
	}
	if d.answer != nil {
		send(interactive.KindStatus, d.answer(hello))
		for {
			if _, _, err := interactive.Receive(ws); err != nil {
				return
			}
		}
	}
	req, err := runs.ReadRequest(ctx, d.bucket, relayAcct, "shop", hello.Run)
	if err != nil {
		send(interactive.KindStatus, interactive.RunPicked{State: interactive.RunStateNotPicked})
		return
	}
	deadline := time.Now().UTC().Add(req.Timeout())
	if _, err := provision.SetRecordRun(ctx, d.bucket, relayAcct, "shop", relayHost, provision.RunPick(hello.Run, hello.Box, hello.Boot, deadline)); err != nil {
		send(interactive.KindStatus, interactive.RunPicked{State: interactive.RunStateNotPicked})
		return
	}
	send(interactive.KindStatus, interactive.RunPicked{State: interactive.RunStatePicked, Box: hello.Box, Boot: hello.Boot, Deadline: deadline})
	var last int64
	finish := func(res runs.Result) {
		res.Box, res.LastSeq = hello.Box, last
		if err := runs.WriteResult(ctx, d.bucket, relayAcct, "shop", hello.Run, res); err != nil {
			d.t.Errorf("fake door: result: %v", err)
		}
		if _, err := provision.SetRecordRun(ctx, d.bucket, relayAcct, "shop", relayHost, provision.RunFinishBy(hello.Run, hello.Box, hello.Boot)); err != nil {
			d.t.Errorf("fake door: finish: %v", err)
		}
	}
	for {
		kind, payload, err := interactive.Receive(ws)
		if err != nil {
			finish(runs.Result{Interrupted: runs.InterruptedLost, Ended: time.Now().UTC()})
			return
		}
		switch kind {
		case interactive.KindData:
			seq, stream, body, err := interactive.ParseRunChunk(payload)
			if err != nil || int64(seq) != last+1 {
				d.t.Errorf("fake door: chunk %d after %d: %v", seq, last, err)
				return
			}
			if _, err := d.bucket.Put(ctx, runs.ChunkKey(relayAcct, "shop", hello.Run, int64(seq), stream), body, ""); err != nil {
				d.t.Errorf("fake door: chunk: %v", err)
			}
			last = int64(seq)
			if d.dropAfter > 0 && int(last) >= d.dropAfter {
				finish(runs.Result{Interrupted: runs.InterruptedLost, Ended: time.Now().UTC()})
				return
			}
		case interactive.KindEnd:
			var res runs.Result
			if json.Unmarshal(payload, &res) != nil {
				return
			}
			res.Box, res.LastSeq = hello.Box, last
			if err := runs.WriteResult(ctx, d.bucket, relayAcct, "shop", hello.Run, res); err != nil {
				d.t.Errorf("fake door: result: %v", err)
				return
			}
			send(interactive.KindEnd, res)
			if _, err := provision.SetRecordRun(ctx, d.bucket, relayAcct, "shop", relayHost, provision.RunFinishBy(hello.Run, hello.Box, hello.Boot)); err != nil {
				d.t.Errorf("fake door: finish: %v", err)
			}
			return
		}
	}
}

// relayWorld is a queued run on relayHost, its signed grant pointing at
// door, and a fleet box-a/b00t worker whose store is the door's view.
type relayWorld struct {
	bucket   release.Store
	box      *doorStore
	door     *fakeRunDoor
	w        *runsWorker
	rec      provision.Record
	id       string
	events   *eventLog
	priv     ed25519.PrivateKey
	launcher *fakeLauncher
	handle   *fakeHandle
}

func relayRoute(rt registry.Route) func(string) (*registry.Route, error) {
	return func(h string) (*registry.Route, error) {
		if h != relayHost {
			return nil, nil
		}
		return &rt, nil
	}
}

func baseRelayRoute() registry.Route {
	return registry.Route{Host: relayHost, Kind: "instance", Hibernate: true, Socket: "/run/x.sock", Provisioned: true, App: "shop", Account: relayAcct}
}

// newRelayWorld queues a run of argv with timeoutS on relayHost and signs
// its grant for the fake door.
func newRelayWorld(t *testing.T, rt registry.Route) *relayWorld {
	t.Helper()
	bucket := release.NewDirStore(t.TempDir())
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rec := provision.Record{Schema: 1, Host: relayHost, Slug: "shop", App: "shop", Account: relayAcct, Region: "fleet/home", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(ctx, bucket, rec); err != nil {
		t.Fatal(err)
	}
	id := "run_abcdefghijklmnopqrstuvwxyz"
	inc := recordIncarnation(rec)
	req := runs.Request{Schema: 1, ID: id, Account: relayAcct, App: "shop", Host: relayHost, Incarnation: inc, Argv: []string{"bin/rails", "db:migrate:status"}, TimeoutS: 60, RequestedAt: time.Now(), By: "alice@keymail.dev"}
	putJSONObject(t, bucket, runs.RequestKey(relayAcct, "shop", id), req)
	door := newFakeRunDoor(t, bucket)
	now := time.Now().UTC()
	token, _, _ := interactive.MintToken()
	wire, err := interactive.SignGrant(priv, interactive.Grant{V: 1, Kind: interactive.KindRun, ID: id, Account: relayAcct, App: "shop", Host: relayHost,
		Incarnation: inc, Attach: interactive.RunAttachURL(door.ts.URL, id), Token: token, By: req.By, IssuedAt: now, PickupBy: now.Add(runs.PickupWindow)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put(ctx, interactive.RunGrantKey(relayAcct, "shop", id), wire, ""); err != nil {
		t.Fatal(err)
	}
	got, err := provision.SetRecordRun(ctx, bucket, relayAcct, "shop", relayHost, provision.RunAdmit(provision.RunAdmission{ID: id, By: req.By, Deadline: now.Add(runs.PickupWindow)}))
	if err != nil {
		t.Fatal(err)
	}
	box := &doorStore{Store: bucket}
	h := &fakeHandle{polls: make(chan instancectl.CmdStatus, 1)}
	h.polls <- instancectl.CmdStatus{State: instancectl.CmdDone, InvocationID: "inv1", Result: "exit-code", Status: "0", Code: "1"}
	l := &fakeLauncher{handle: h, out: "tables\n"}
	dataDir := t.TempDir()
	if err := os.MkdirAll(provision.InstanceDir(dataDir, relayHost), 0o700); err != nil {
		t.Fatal(err)
	}
	w := newRunsWorker(box, relayRoute(rt), l, dataDir, "box-a", "b00t")
	w.start = func(f func()) { f() }
	w.booted.Store(true)
	events := &eventLog{}
	w.events = events
	w.relay = newRunRelay(pub, func() (string, string, bool) { return "home/b1", "fleet-bearer", true }, func(string) bool { return true })
	w.launch = runDutyFixture{runLauncher: l, holds: func(host string) bool { return w.relay.holds(host) }}
	w.relay.openWait, w.relay.alive, w.relay.lostAfter = 2*time.Second, 200*time.Millisecond, 2*time.Second
	return &relayWorld{bucket: bucket, box: box, door: door, w: w, rec: *got, id: id, events: events, priv: priv, launcher: l, handle: h}
}

func (rw *relayWorld) consider(t *testing.T) {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), rw.bucket, relayAcct, "shop", relayHost)
	if err != nil {
		t.Fatal(err)
	}
	rw.w.consider(context.Background(), *rec)
	// The door's writes after its End (the finish) land before the test
	// looks.
	rw.door.conns.Wait()
}

func (rw *relayWorld) run(t *testing.T) *provision.RunState {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), rw.bucket, relayAcct, "shop", relayHost)
	if err != nil {
		t.Fatal(err)
	}
	return rec.ActiveRun
}

func (rw *relayWorld) result(t *testing.T) *runs.Result {
	t.Helper()
	res, err := runs.ReadResult(context.Background(), rw.bucket, relayAcct, "shop", rw.id)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// output is what the CLI's poll reads: every chunk in order.
func (rw *relayWorld) output(t *testing.T) ([]byte, []int) {
	t.Helper()
	ctx := context.Background()
	keys, err := runs.ListChunks(ctx, rw.bucket, relayAcct, "shop", rw.id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	var sizes []int
	for _, k := range keys {
		b, _, err := rw.bucket.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b...)
		sizes = append(sizes, len(b))
	}
	return out, sizes
}

func (rw *relayWorld) lines() []string {
	var out []string
	for _, e := range rw.events.all() {
		out = append(out, e.msg)
	}
	return out
}

func TestFleetRunsWorkerWritesNothingToTheBucket(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	rw.consider(t)
	if r := rw.run(t); r.State != provision.RunDone || r.Box != "box-a" || r.BootID != "b00t" {
		t.Fatalf("run %+v, want done under box-a/b00t", r)
	}
	if res := rw.result(t); res == nil || res.Exit != 0 || res.Box != "box-a" || res.LastSeq != 1 {
		t.Fatalf("result %+v", res)
	}
	if out, _ := rw.output(t); string(out) != "tables\n" {
		t.Fatalf("output %q", out)
	}
	if n := rw.box.writes.Load(); n != 0 {
		t.Fatalf("the fleet box attempted %d bucket writes, want none", n)
	}
	hdr := rw.door.headers[0]
	if hdr.Get(interactive.HeaderToken) == "" || hdr.Get("Authorization") != "Bearer fleet-bearer" || hdr.Get("Carlos-Tunnel-Name") != "home/b1" || hdr.Get("X-Carlos-Box") != "box-a" {
		t.Fatalf("dial headers %v", hdr)
	}
	if h := rw.door.hellos[0]; h != (interactive.RunHello{Schema: 1, Run: rw.id, Box: "box-a", Boot: "b00t"}) {
		t.Fatalf("hello %+v", h)
	}
}

func TestFleetRunsWorkerRelaysLargeOutput(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	big := bytes.Repeat([]byte("0123456789abcdef"), 614400/16)
	rw.launcher.out = string(big)
	rw.consider(t)
	out, sizes := rw.output(t)
	if !bytes.Equal(out, big) {
		t.Fatalf("the poll read %d bytes, want the 614,400 written, in order", len(out))
	}
	if len(sizes) != 3 || sizes[0] != 262144 || sizes[1] != 262144 || sizes[2] != 90112 {
		t.Fatalf("chunk sizes %v, want 262144, 262144, 90112", sizes)
	}
	if res := rw.result(t); res == nil || res.LastSeq != 3 || res.Truncated {
		t.Fatalf("result %+v", res)
	}
}

func TestFleetRunsWorkerRelaysARootfsRun(t *testing.T) {
	rt := baseRelayRoute()
	rt.Runtime, rt.Hibernate = registry.RuntimeRootfsV1, false
	rw := newRelayWorld(t, rt)
	rw.handle.polls = make(chan instancectl.CmdStatus, 1)
	rw.handle.polls <- instancectl.CmdStatus{State: instancectl.CmdDone, InvocationID: "inv1", Result: "exit-code", Status: "7", Code: "1"}
	rw.consider(t)
	if res := rw.result(t); res == nil || res.Exit != 7 || res.Box != "box-a" {
		t.Fatalf("the console-written result %+v, want exit 7", res)
	}
	if rw.launcher.started() != 1 || rw.box.writes.Load() != 0 {
		t.Fatalf("started %d, box writes %d", rw.launcher.started(), rw.box.writes.Load())
	}
	// The run directory is the activator's to remove (AfterSettled): the
	// fake handle's Stop called it.
	if _, err := os.Stat(provision.InstanceDir(rw.w.dataDir, relayHost) + "/" + runs.DirName + "/" + rw.id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the run directory: %v", err)
	}
}

func TestPlatformRunsWorkerIsUnchanged(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	w := newRunsWorker(rw.bucket, relayRoute(baseRelayRoute()), rw.launcher, rw.w.dataDir, "box-a", "b00t")
	w.start = func(f func()) { f() }
	w.booted.Store(true)
	if w.relay != nil {
		t.Fatal("a new worker carries a relay")
	}
	rec, _ := provision.GetRecord(context.Background(), rw.bucket, relayAcct, "shop", relayHost)
	if _, ok := w.sinkOfFor(t, *rec).(*bucketRunSink); !ok {
		t.Fatal("a platform box's sink is not the bucket's")
	}
	w.consider(context.Background(), *rec)
	rw.door.conns.Wait()
	if rw.door.dialed() != 0 {
		t.Fatalf("a platform box dialed %d times", rw.door.dialed())
	}
	if r := rw.run(t); r.State != provision.RunDone {
		t.Fatalf("run %+v", r)
	}
	if res := rw.result(t); res == nil || res.LastSeq != 1 {
		t.Fatalf("the box's own result %+v", res)
	}
}

// sinkOfFor is sinkFor for rec's run on the worker's route.
func (w *runsWorker) sinkOfFor(t *testing.T, rec provision.Record) runSink {
	t.Helper()
	req, err := runs.ReadRequest(context.Background(), w.store, rec.Account, rec.App, rec.ActiveRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	rt, _ := w.owned(rec)
	s, err := w.sinkFor(context.Background(), rec, *req, rt)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRelayWorkerStartsNothingBeforeThePickupAck(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		rw := newRelayWorld(t, baseRelayRoute())
		rw.door.hold = make(chan struct{})
		done := make(chan struct{})
		go func() { defer close(done); rw.consider(t) }()
		deadline := time.Now().Add(5 * time.Second)
		for len(rw.door.hellosSeen()) == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		if n := rw.launcher.started(); n != 0 {
			t.Fatalf("RunCmd called %d times before RunPicked", n)
		}
		close(rw.door.hold)
		<-done
		if rw.launcher.started() != 1 {
			t.Fatal("the run did not start after RunPicked")
		}
	})
	for name, answer := range map[string]func(interactive.RunHello) interactive.RunPicked{
		"not picked (cancelled first)": func(interactive.RunHello) interactive.RunPicked {
			return interactive.RunPicked{State: interactive.RunStateNotPicked}
		},
		"another boot": nil, // set below: it needs the world's bucket
	} {
		t.Run(name, func(t *testing.T) {
			rw := newRelayWorld(t, baseRelayRoute())
			if answer == nil {
				// The record says picked by this very box and boot, so the
				// read-back alone would pass: only RunPicked's own boot
				// refuses the run.
				answer = func(h interactive.RunHello) interactive.RunPicked {
					if _, err := provision.SetRecordRun(context.Background(), rw.bucket, relayAcct, "shop", relayHost, provision.RunPick(h.Run, h.Box, h.Boot, time.Now().Add(time.Minute))); err != nil {
						t.Errorf("pick: %v", err)
					}
					return interactive.RunPicked{State: interactive.RunStatePicked, Box: h.Box, Boot: "another-boot", Deadline: time.Now().Add(time.Minute)}
				}
			}
			rw.door.answer = answer
			rw.consider(t)
			if rw.launcher.calls != 0 {
				t.Fatalf("RunCmd called %d times", rw.launcher.calls)
			}
			if res := rw.result(t); res != nil {
				t.Fatalf("a result %+v from the box", res)
			}
		})
	}
	t.Run("silence", func(t *testing.T) {
		rw := newRelayWorld(t, baseRelayRoute())
		rw.door.silent = true
		rw.w.relay.openWait = 300 * time.Millisecond
		rw.consider(t)
		if rw.launcher.calls != 0 {
			t.Fatalf("RunCmd called %d times", rw.launcher.calls)
		}
		select {
		case <-rw.door.over:
		case <-time.After(5 * time.Second):
			t.Fatal("the box did not close a silent connection")
		}
	})
}

func (d *fakeRunDoor) hellosSeen() []interactive.RunHello {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]interactive.RunHello(nil), d.hellos...)
}

func TestRelaySinkOnAnHARouteOnlyWhenItHoldsTheHost(t *testing.T) {
	rt := baseRelayRoute()
	rt.HA = true
	rw := newRelayWorld(t, rt)
	held := false
	rw.w.relay.holds = func(string) bool { return held }
	rw.consider(t)
	if rw.box.grantGets.Load() != 0 || rw.door.dialed() != 0 || rw.run(t).State != provision.RunQueued {
		t.Fatalf("not held: %d grant reads, %d dials, run %+v; want none and queued", rw.box.grantGets.Load(), rw.door.dialed(), rw.run(t))
	}
	held = true
	rw.consider(t)
	if rw.door.dialed() != 1 || rw.run(t).State != provision.RunDone {
		t.Fatalf("held: %d dials, run %+v", rw.door.dialed(), rw.run(t))
	}
}

// A grant that verifies but names another host (or account, app or run) is
// ignored as a forged one is: never dialed, said once in carlos logs.
func TestFleetRunsWorkerIgnoresAGrantForAnotherHost(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	key := interactive.RunGrantKey(relayAcct, "shop", rw.id)
	wire, etag, _ := rw.bucket.Get(context.Background(), key)
	g, err := interactive.VerifyGrant(rw.w.relay.pub, wire, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g.Host = "other.example.com"
	other, err := interactive.SignGrant(rw.priv, g)
	if err != nil {
		t.Fatal(err)
	}
	if err := release.DeleteIfMatch(context.Background(), rw.bucket, key, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.bucket.Put(context.Background(), key, other, ""); err != nil {
		t.Fatal(err)
	}
	rw.consider(t)
	if rw.door.dialed() != 0 || rw.launcher.calls != 0 || rw.run(t).State != provision.RunQueued {
		t.Fatalf("%d dials, %d launches, run %+v", rw.door.dialed(), rw.launcher.calls, rw.run(t))
	}
	if l := rw.lines(); len(l) != 1 || l[0] != runGrantUnverifiedLine(rw.id) {
		t.Fatalf("carlos logs %q", l)
	}
}

// The box half of a forged grant (the console's half is
// TestForgedRunGrantExpiresTheRun): a grant signed by another key is never
// dialed, said once in carlos logs (RFS-6-C63), and not read again.
func TestFleetRunsWorkerIgnoresAForgedGrant(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	key := interactive.RunGrantKey(relayAcct, "shop", rw.id)
	wire, etag, _ := rw.bucket.Get(context.Background(), key)
	g, err := interactive.VerifyGrant(rw.w.relay.pub, wire, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := interactive.SignGrant(other, g)
	if err := release.DeleteIfMatch(context.Background(), rw.bucket, key, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.bucket.Put(context.Background(), key, forged, ""); err != nil {
		t.Fatal(err)
	}
	rw.consider(t)
	rw.consider(t)
	if rw.door.dialed() != 0 || rw.launcher.calls != 0 || rw.run(t).State != provision.RunQueued {
		t.Fatalf("%d dials, %d launches, run %+v", rw.door.dialed(), rw.launcher.calls, rw.run(t))
	}
	want := "run " + rw.id + " was not started on this box: its grant could not be verified"
	if l := rw.lines(); len(l) != 1 || l[0] != want {
		t.Fatalf("carlos logs %q, want one %q", l, want)
	}
	if n := rw.box.grantGets.Load(); n != 1 {
		t.Fatalf("the grant was read %d times, want once", n)
	}
}

// A RunPicked that says the console's gate is draining: the box forgets the
// run for good, writes nothing, and its next two passes do not dial.
func TestFleetRunsWorkerForgetsARunNotPickedAtACutover(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	rw.door.answer = func(interactive.RunHello) interactive.RunPicked {
		return interactive.RunPicked{State: interactive.RunStateNotPicked, Why: interactive.RunNotPickedCutover}
	}
	_, before, _ := rw.bucket.Get(context.Background(), provision.RecordKey(relayAcct, "shop", relayHost))
	rw.consider(t)
	rw.consider(t)
	rw.consider(t)
	if rw.door.dialed() != 1 || rw.launcher.calls != 0 || rw.result(t) != nil {
		t.Fatalf("%d dials, %d launches, result %+v; want one dial and nothing else", rw.door.dialed(), rw.launcher.calls, rw.result(t))
	}
	if _, after, _ := rw.bucket.Get(context.Background(), provision.RecordKey(relayAcct, "shop", relayHost)); after != before {
		t.Fatal("the record changed")
	}
}

// A relay that drops mid-run stops the run (RFS-6-C64) and the box writes
// no result: the console ends it as lost.
func TestFleetRunsWorkerStopsARunWhoseRelayDropped(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	rw.door.dropAfter = 1
	// The command keeps running: no done status until stopped.
	rw.handle.polls = make(chan instancectl.CmdStatus)
	start := time.Now()
	rw.consider(t)
	// Stopped for the drop, at once: not at the run's 60 s timeout.
	if took := time.Since(start); took > 15*time.Second {
		t.Fatalf("the run took %s to stop after its relay dropped", took)
	}
	if rw.handle.stops == 0 {
		t.Fatal("the unit was not stopped")
	}
	want := "run " + rw.id + " lost its connection to the console, so it was stopped"
	found := false
	for _, l := range rw.lines() {
		found = found || l == want
	}
	if !found {
		t.Fatalf("carlos logs %q, want %q", rw.lines(), want)
	}
	if res := rw.result(t); res == nil || res.Interrupted != runs.InterruptedLost || res.LastSeq != 1 {
		t.Fatalf("result %+v, want the console's lost result after chunk 1", res)
	}
	if rw.box.writes.Load() != 0 {
		t.Fatalf("the box attempted %d writes", rw.box.writes.Load())
	}
}

// Finding 12 on the box: the record the console picked names this worker's
// box label and agent boot, so launchable passes; a worker whose boot were
// the incarnation would be refused.
func TestFleetRunsWorkerLaunchesUnderItsAgentBoot(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	req, err := runs.ReadRequest(context.Background(), rw.bucket, relayAcct, "shop", rw.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.SetRecordRun(context.Background(), rw.bucket, relayAcct, "shop", relayHost, provision.RunPick(rw.id, "box-a", "b00t", time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := rw.w.launchable(context.Background(), *req, newRunHandle()); err != nil {
		t.Fatalf("box-a/b00t: %v", err)
	}
	w := newRunsWorker(rw.box, relayRoute(baseRelayRoute()), rw.launcher, rw.w.dataDir, "box-a", req.Incarnation)
	if err := w.launchable(context.Background(), *req, newRunHandle()); !errors.Is(err, errRunNotOurs) {
		t.Fatalf("a boot of the incarnation %q: %v, want errRunNotOurs", req.Incarnation, err)
	}
}

// The box's request budget for a fleet run, at the production deployment
// store's wire (NewDeploymentS3Store over a counting s3fake): one run reads
// request.json, the run grant and the record (the read-back after
// RunPicked, then Prepare's two checks), and writes nothing: the console
// makes every write. A pass over a run the box has let go, or over no run
// at all, makes no request: nothing is polled.
func TestFleetRunsWorkerRequestBudget(t *testing.T) {
	rw := newRelayWorld(t, baseRelayRoute())
	dir, ok := rw.bucket.(*release.DirStore)
	if !ok {
		t.Fatalf("bucket %T", rw.bucket)
	}
	count := &ixS3{}
	fake := s3fake.New(dir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.add(r)
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	s3, err := release.NewDeploymentS3Store(context.Background(), "carlos-fixture")
	if err != nil {
		t.Fatal(err)
	}
	rw.w.store = s3
	rw.w.pass(context.Background())
	if got := count.take(); len(got) != 0 {
		t.Fatalf("an idle pass: %q", got)
	}
	rw.consider(t)
	if r := rw.run(t); r.State != provision.RunDone {
		t.Fatalf("run %+v", r)
	}
	b := "/carlos-fixture/"
	record := "GET " + b + provision.RecordKey(relayAcct, "shop", relayHost)
	want := []string{
		"GET " + b + runs.RequestKey(relayAcct, "shop", rw.id),
		"GET " + b + interactive.RunGrantKey(relayAcct, "shop", rw.id),
		record, record, record,
	}
	got := count.take()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("one fleet run:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A run the box let go (here: not picked at a cutover) costs nothing on
	// later passes.
	rw2 := newRelayWorld(t, baseRelayRoute())
	rw2.door.answer = func(interactive.RunHello) interactive.RunPicked {
		return interactive.RunPicked{State: interactive.RunStateNotPicked, Why: interactive.RunNotPickedCutover}
	}
	rw2.consider(t)
	dir2 := rw2.bucket.(*release.DirStore)
	fake2 := s3fake.New(dir2)
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.add(r)
		fake2.ServeHTTP(w, r)
	}))
	t.Cleanup(srv2.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", srv2.URL)
	s3b, err := release.NewDeploymentS3Store(context.Background(), "carlos-fixture")
	if err != nil {
		t.Fatal(err)
	}
	rw2.w.store = s3b
	count.take()
	rw2.consider(t)
	rw2.consider(t)
	if got := count.take(); len(got) != 0 {
		t.Fatalf("a run let go, two passes: %q", got)
	}
}

func TestHADutyRelayLeaseLossAfterPickup(t *testing.T) {
	rt := baseRelayRoute()
	rt.HA = true
	rw := newRelayWorld(t, rt)
	var sink *dutyTrackedSink
	rw.w.start = func(f func()) {
		if rw.run(t).State != provision.RunPicked {
			t.Fatal("not picked before lease loss")
		}
		h := rw.w.active[rw.id]
		sink = &dutyTrackedSink{runSink: h.sink}
		h.sink = sink
		rw.w.relay.holds = func(string) bool { return false }
		f()
	}
	rw.w.consider(context.Background(), rw.rec)
	if sink == nil {
		t.Fatal("not picked")
	}
	defer sink.close()
	if !sink.closed || sink.finishes != 1 || rw.w.active[rw.id] != nil || rw.launcher.calls != 0 {
		t.Fatalf("closed=%v finishes=%d active=%v launches=%d", sink.closed, sink.finishes, rw.w.active[rw.id] != nil, rw.launcher.calls)
	}
	select {
	case <-rw.door.over:
	case <-time.After(time.Second):
		t.Fatal("relay connection stayed open")
	}
	if res := rw.result(t); res.Refused != runs.RefusedIncarnation || rw.run(t).State != provision.RunDone {
		t.Fatalf("result=%+v run=%+v", res, rw.run(t))
	}
	if rw.box.writes.Load() != 0 {
		t.Fatal("fleet wrote to bucket")
	}
}
