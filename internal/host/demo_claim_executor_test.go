package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/net/websocket"
)

type claimActFake struct {
	owner            string
	gen              uint64
	quiet, uncertain bool
	missingHistory   bool
	onFence          func()
	calls            int
}

func (a *claimActFake) FenceAndStopAs(_ context.Context, _ string, g uint64, o string) (*activator.StopEvidence, error) {
	a.calls++
	if a.onFence != nil {
		a.onFence()
	}
	if a.owner != "" && (a.owner != o || a.gen != g) {
		return nil, activator.ErrFenceHeld
	}
	a.owner = o
	a.gen = g
	if a.uncertain || a.missingHistory {
		return nil, activator.ErrStopUnproven
	}
	return nil, nil
}
func (a *claimActFake) Quiesced(string) bool      { return a.quiet }
func (a *claimActFake) StopUncertain(string) bool { return a.uncertain }
func (a *claimActFake) LiftFenceAs(_ string, g uint64, o string) bool {
	if a.gen != g || a.owner != o {
		return false
	}
	a.owner = ""
	a.gen = 0
	return true
}

type claimFixture struct {
	w                           *demoWorker
	work                        democlaim.Work
	key                         ed25519.PrivateKey
	rec                         provision.Record
	act                         *claimActFake
	regPath                     string
	reads, stops, acks, cancels int
	refuse, rollback            bool
	failAck                     bool
}

func newClaimFixture(t *testing.T) *claimFixture {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	id, _ := demobuild.NewJobID()
	f := &claimFixture{key: key, rollback: true, act: &claimActFake{quiet: true}, regPath: filepath.Join(t.TempDir(), "registry.db")}
	f.work = democlaim.Work{ID: id, Demo: demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "bright-otter-42.example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}, Account: "shop", App: "tmp-demo-bright-otter-42", Fleet: "demo", Box: "box", Generation: 1, Action: "freeze", Deadline: time.Now().Add(25 * time.Second).UTC()}
	reg, err := registry.Open(f.regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.w.reg.Close() })
	store := release.NewDirStore(t.TempDir())
	f.rec = provision.Record{Schema: 1, Account: f.work.Account, App: f.work.App, Host: f.work.Demo.Host, Region: "fleet/demo", FleetBox: "box", Channel: "edge", Demo: &f.work.Demo}
	rt := provision.RouteFor(f.rec, t.TempDir(), "", true, nil)
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	f.rec.DemoClaim = &democlaim.Hold{ID: id, Generation: 1}
	traffic, err := openDemoTraffic(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { traffic.Close() })
	f.w = &demoWorker{reg: reg, store: store, traffic: traffic, cfg: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com", EdgeProtections: true}, pub: pub, box: "box", claimActivator: f.act, credentials: func() (string, string, bool) { return "demo/box", "secret", true }}
	f.writeRecord(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("Carlos-Tunnel-Name") != "demo/box" {
			t.Error("missing auth")
		}
		if f.refuse {
			w.WriteHeader(409)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/pickup"):
			wire, _ := democlaim.SignWork(key, f.work)
			json.NewEncoder(w).Encode(democlaim.PickupResponse{Work: wire, RollbackProven: f.rollback})
		case strings.HasSuffix(r.URL.Path, "/snapshot"):
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/ack"):
			if f.failAck {
				w.WriteHeader(503)
				return
			}
			f.acks++
			w.WriteHeader(204)
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	f.w.base = srv.URL
	f.w.http = srv.Client()
	root := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in instancectl.DemoFreezeRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Demo != f.work.Demo || in.OperationID != f.work.ID || r.URL.Path != "/demo-freeze" {
			t.Error("freeze identity contract")
			w.WriteHeader(409)
			return
		}
		rt, err := f.w.reg.Get(in.Demo.Host)
		if err != nil || rt == nil || rt.HoldOp != "demo-claim/"+in.OperationID {
			t.Error("root stop before durable hold")
			w.WriteHeader(409)
			return
		}
		f.stops++
		w.WriteHeader(204)
	}))
	t.Cleanup(root.Close)
	client := &instancectl.Client{Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", root.Listener.Addr().String())
	}}
	f.w.claimFreeze = client.FreezeDemo
	f.w.claimSnapshot = func(context.Context, democlaim.Work, registry.Route) (demoClaimSnapshot, error) {
		f.reads++
		return demoClaimSnapshot{Body: io.NopCloser(strings.NewReader("sqlite")), Bytes: 6, SHA256: strings.Repeat("a", 64)}, nil
	}
	f.w.serving.cancel = func(...demo.TrafficIdentity) { f.cancels++ }
	now := time.Now()
	f.w.beginDemoServing()
	probe := f.w.demoHeartbeat(now).ServingProbe
	identity := demo.TrafficIdentity{ID: f.work.Demo.ID, Lifetime: f.work.Demo.Lifetime, Host: f.work.Demo.Host}
	if err := f.w.applyDemoServing(demo.ServingControl{Revision: 1, Probe: probe, Enabled: true, ValidUntil: now.Add(30 * time.Second).Unix(), Demos: []demo.ServingDemo{{Identity: identity, ExpiresAt: f.work.Demo.ExpiresAt, Caps: demo.TrafficCaps{Requests: 10, BodyBytes: 100}, Initialize: true}}}, now); err != nil {
		t.Fatal(err)
	}
	if err := traffic.Admit(t.Context(), identity); err != nil {
		t.Fatal(err)
	}
	if n, err := traffic.DebitBytes(t.Context(), identity, 7); err != nil || n != 7 {
		t.Fatal("debit", n, err)
	}
	return f
}
func (f *claimFixture) writeRecord(t *testing.T) {
	t.Helper()
	key := provision.RecordKey(f.rec.Account, f.rec.App, f.rec.Host)
	_, etag, err := f.w.store.Get(t.Context(), key)
	if err != nil {
		etag = ""
	}
	raw, _ := json.Marshal(f.rec)
	if _, err := f.w.store.Put(t.Context(), key, raw, etag); err != nil {
		t.Fatal(err)
	}
}
func (f *claimFixture) run(t *testing.T) error {
	t.Helper()
	wire, err := democlaim.SignWork(f.key, f.work)
	if err != nil {
		t.Fatal(err)
	}
	return f.w.claimDemo(t.Context(), wire)
}

func TestDemoClaimFreezeExecutorRecovery(t *testing.T) {
	t.Run("restartBeforeAck", func(t *testing.T) {
		f := newClaimFixture(t)
		f.failAck = true
		if err := f.run(t); err == nil {
			t.Fatal("lost acknowledgment not reported")
		}
		if f.stops != 1 || f.acks != 0 {
			t.Fatal("no stop before lost ack")
		}
		f.failAck = false
		f.w.serving.claimHeld = nil
		f.w.reg.Close()
		reg, err := registry.Open(f.regPath)
		if err != nil {
			t.Fatal(err)
		}
		f.w.reg = reg
		f.act = &claimActFake{quiet: true, missingHistory: true}
		f.w.claimActivator = f.act
		if err := f.w.restoreDemoClaimHolds(t.Context()); err != nil {
			t.Fatal(err)
		}
		rt, _ := reg.Get(f.rec.Host)
		if rt.HoldOp != "demo-claim/"+f.work.ID || f.w.demoServingAllowed(*rt, time.Now()) {
			t.Fatal("restart opened hold")
		}
		if err := f.run(t); err != nil {
			t.Fatal(err)
		}
		if f.stops != 2 || f.act.calls != 1 {
			t.Fatal("stop not reproved")
		}
	})
	for _, name := range []string{"otherHold", "unprovenStop", "notQuiesced", "rootStopFailed", "wrongGeneration", "pickupRefused"} {
		t.Run(name, func(t *testing.T) {
			f := newClaimFixture(t)
			f.work.Action = "export"
			switch name {
			case "otherHold":
				f.w.reg.SetHold(f.rec.Host, "moving", "other")
			case "unprovenStop":
				f.act.uncertain = true
			case "notQuiesced":
				f.act.quiet = false
			case "rootStopFailed":
				f.w.claimFreeze = func(context.Context, demo.Descriptor, string) error { return errors.New("stop") }
			case "wrongGeneration":
				f.work.Generation++
			case "pickupRefused":
				f.refuse = true
			}
			if err := f.run(t); err == nil {
				t.Fatal("unsafe export accepted")
			}
			if f.reads != 0 {
				t.Fatal("data opened before stop proof")
			}
			if name == "otherHold" {
				rt, _ := f.w.reg.Get(f.rec.Host)
				if rt.HoldOp != "other" || f.act.calls != 0 {
					t.Fatal("touched other hold")
				}
			}
		})
	}
	t.Run("exportAndAbortPreserveCounters", func(t *testing.T) {
		f := newClaimFixture(t)
		stale, _ := f.w.reg.Get(f.rec.Host)
		f.work.Action = "export"
		if err := f.run(t); err != nil {
			t.Fatal(err)
		}
		if f.reads != 1 || f.w.demoServingAllowed(*stale, time.Now()) {
			t.Fatal("export or stale route gate")
		}
		f.rec.DemoClaim = nil
		f.writeRecord(t)
		f.work.Action = "abort"
		if err := f.run(t); err != nil {
			t.Fatal(err)
		}
		rt, _ := f.w.reg.Get(f.rec.Host)
		if rt.HoldOp != "" || f.act.owner != "" || !f.w.demoServingAllowed(*rt, time.Now()) {
			t.Fatal("own hold did not lift")
		}
		var spent, bodyBytes int
		if err := f.w.traffic.db.QueryRow(`SELECT requests,body_bytes FROM demo_traffic`).Scan(&spent, &bodyBytes); err != nil || spent != 1 || bodyBytes != 7 {
			t.Fatal("counter reset", spent, err)
		}
		f.work.Action = "freeze"
		if err := f.run(t); err == nil {
			t.Fatal("aborted operation refroze")
		}
	})
	for _, name := range []string{"rollbackUnproven", "recordStillHeld", "otherHold", "otherFence", "expired", "retired"} {
		t.Run("abort/"+name, func(t *testing.T) {
			f := newClaimFixture(t)
			if err := f.run(t); err != nil {
				t.Fatal(err)
			}
			f.work.Action = "abort"
			f.rec.DemoClaim = nil
			switch name {
			case "rollbackUnproven":
				f.rollback = false
			case "otherFence":
				f.act.owner = "other"
			case "recordStillHeld":
				f.rec.DemoClaim = &democlaim.Hold{ID: f.work.ID, Generation: 1}
			case "otherHold":
				f.w.reg.SetHold(f.rec.Host, "releasing", "retirement")
			case "expired":
				f.work.Demo.ExpiresAt = time.Now().Add(-time.Second).Unix()
			case "retired":
				f.w.serving.retired = map[demo.TrafficIdentity]bool{{ID: f.work.Demo.ID, Lifetime: f.work.Demo.Lifetime, Host: f.work.Demo.Host}: true}
			}
			f.writeRecord(t)
			_ = f.run(t)
			rt, _ := f.w.reg.Get(f.rec.Host)
			if rt.HoldOp == "" {
				t.Fatal("unsafe abort resumed source")
			}
		})
	}
	t.Run("snapshotUnwiredCapability", func(t *testing.T) {
		f := newClaimFixture(t)
		f.w.claimSnapshot = nil
		if f.w.demoHeartbeat(time.Now()).ClaimCapability != "" {
			t.Fatal("advertised unwired snapshot")
		}
	})
}

func TestDemoClaimFreezeEntryGates(t *testing.T) {
	f := newClaimFixture(t)
	if err := f.run(t); err != nil {
		t.Fatal(err)
	}
	rt, err := f.w.reg.Get(f.rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	if release.Adoptable(*rt) {
		t.Fatal("held route adoptable")
	}
	if f.w.demoJobAllowed(demobuild.Job{Host: rt.Host, DemoID: rt.DemoID, Lifetime: rt.DemoLifetime}, time.Now()) {
		t.Fatal("held update admitted")
	}
	rt.Version = "v1"
	if n := convergeAdopted(func() map[string]string { return map[string]string{rt.Host: "v1"} }, func(string) (*registry.Route, error) { return rt, nil }, func(string, string) bool { t.Error("held generation restarted"); return true }, 1); n != 0 {
		t.Fatal("held adoption cycled")
	}
}

func TestDemoClaimFreezeStreamDelivery(t *testing.T) { testDemoClaimStream(t) }
func testDemoClaimStream(t *testing.T, movedFault ...string) {
	f := newClaimFixture(t)
	wire, _ := democlaim.SignWork(f.key, f.work)
	var moved []byte
	if len(movedFault) > 0 {
		prior, _ := democlaim.SignMoved(f.key, []democlaim.Moved{{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "shop.example.com", TargetHost: "shop.bab.apps.example.com", ExpiresAt: time.Now().Add(time.Hour).Unix()}})
		if err := f.w.reg.CompareDemoMoved(nil, prior); err != nil {
			t.Fatal(err)
		}
		defer func() {
			got, err := f.w.reg.DemoMoved()
			if err != nil || !bytes.Equal(got, prior) {
				t.Error("moved fault replaced prior mapping", err)
			}
		}()
		moved = []byte(`{}`)
		if movedFault[0] == "monotonic" {
			moved, _ = democlaim.SignMoved(f.key, []democlaim.Moved{})
		}
	}
	acked := make(chan struct{})
	streamDone := make(chan struct{})
	stream := interactive.NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		defer close(streamDone)
		var ready demobuild.WorkerReady
		if err := websocket.JSON.Receive(ws, &ready); err != nil {
			return
		}
		if ready.ClaimCapability != "" {
			t.Error("snapshot door not wired")
		}
		if err := websocket.JSON.Send(ws, demobuild.StreamMessage{Moved: moved, Claim: wire}); err != nil {
			return
		}
		select {
		case <-acked:
		case <-time.After(3 * time.Second):
			t.Error("claim stream was not delivered")
		}
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/box/demo-builds" {
			stream.ServeHTTP(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/pickup") {
			json.NewEncoder(w).Encode(democlaim.PickupResponse{Work: wire})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/ack") {
			close(acked)
			w.WriteHeader(204)
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	f.w.base = srv.URL
	f.w.http = srv.Client()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_ = f.w.Connect(ctx)
	<-streamDone
	if f.stops != 1 {
		t.Fatal("stream did not execute freeze")
	}
}

func TestDemoClaimFreezeRestoresBeforeDelivery(t *testing.T) {
	f := newClaimFixture(t)
	// The reconciliation mint persists the hold before publishing the row.
	rt := provision.RouteFor(f.rec, t.TempDir(), "", true, nil)
	if err := f.w.reg.Delete(rt.Host); err != nil {
		t.Fatal(err)
	}
	if err := f.w.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := f.w.restoreDemoClaimHolds(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, _ := f.w.reg.Get(f.rec.Host)
	if row.HoldOp != "demo-claim/"+f.work.ID {
		t.Fatal("record hold was not restored")
	}
	f.rec.DemoClaim = nil
	f.writeRecord(t)
	if err := f.w.restoreDemoClaimHolds(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, _ = f.w.reg.Get(f.rec.Host)
	if row.HoldOp == "" {
		t.Fatal("record clearing auto-resumed without abort")
	}
	if f.stops != 0 || f.reads != 0 {
		t.Fatal("recovery executed work without pickup")
	}
}

func TestDemoClaimExportSerialized(t *testing.T) {
	f := newClaimFixture(t)
	f.work.Action = "export"
	var active, maxActive atomic.Int32
	entered, releaseSnapshot := make(chan struct{}, 2), make(chan struct{})
	f.w.claimSnapshot = func(ctx context.Context, _ democlaim.Work, _ registry.Route) (demoClaimSnapshot, error) {
		n := active.Add(1)
		if n > maxActive.Load() {
			maxActive.Store(n)
		}
		defer active.Add(-1)
		entered <- struct{}{}
		select {
		case <-releaseSnapshot:
		case <-ctx.Done():
			return demoClaimSnapshot{}, ctx.Err()
		}
		return demoClaimSnapshot{Body: io.NopCloser(strings.NewReader("sqlite")), Bytes: 6, SHA256: strings.Repeat("a", 64)}, nil
	}
	wire, _ := democlaim.SignWork(f.key, f.work)
	done := make(chan error, 2)
	go func() { done <- f.w.claimDemo(t.Context(), wire) }()
	<-entered
	go func() { done <- f.w.claimDemo(t.Context(), wire) }()
	select {
	case <-entered:
		t.Error("second export entered while first active")
	case <-time.After(30 * time.Millisecond):
	}
	close(releaseSnapshot)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if maxActive.Load() != 1 {
		t.Fatal("exports overlapped")
	}
}

type claimSnapshotBody struct {
	io.Reader
	closed   bool
	closeErr error
}

func (b *claimSnapshotBody) Close() error { b.closed = true; return b.closeErr }
func TestDemoClaimExportCleanupBeforeAck(t *testing.T) {
	f := newClaimFixture(t)
	f.work.Action = "export"
	body := &claimSnapshotBody{Reader: strings.NewReader("sqlite"), closeErr: errors.New("worker not reaped")}
	f.w.claimSnapshot = func(context.Context, democlaim.Work, registry.Route) (demoClaimSnapshot, error) {
		return demoClaimSnapshot{Body: body, Bytes: 6, SHA256: strings.Repeat("a", 64)}, nil
	}
	if err := f.run(t); err == nil || !body.closed || f.acks != 0 {
		t.Fatal("acknowledged before snapshot cleanup", err, f.acks)
	}
}

func TestDemoClaimFreezeDrainsWrites(t *testing.T) {
	f := newClaimFixture(t)
	before := f.cancels
	f.w.demoServingGate().RLock()
	done := make(chan error, 1)
	go func() { done <- f.w.holdDemoClaim(t.Context(), f.work) }()
	select {
	case <-done:
		t.Fatal("hold crossed active write")
	case <-time.After(20 * time.Millisecond):
	}
	f.w.demoServingGate().RUnlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.cancels != before+1 {
		t.Fatal("active responses not cancelled")
	}
}

func TestDemoClaimFreezeAbortCancelledKeepsHold(t *testing.T) {
	f := newClaimFixture(t)
	if err := f.run(t); err != nil {
		t.Fatal(err)
	}
	f.work.Action = "abort"
	f.rec.DemoClaim = nil
	f.writeRecord(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.act.onFence = cancel
	wire, _ := democlaim.SignWork(f.key, f.work)
	if err := f.w.claimDemo(ctx, wire); err == nil {
		t.Fatal("cancelled abort succeeded")
	}
	rt, _ := f.w.reg.Get(f.rec.Host)
	if rt.HoldOp == "" {
		t.Fatal("cancelled abort lifted hold")
	}
}

func TestDemoClaimRecoveryFailureClearsCapability(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "recovered", true: "failed"}[fail], func(t *testing.T) {
			f := newClaimFixture(t)
			f.w.cfg.BuildConcurrency = 1
			if fail {
				if err := f.w.reg.SetHold(f.rec.Host, "moving", "demo-claim/invalid"); err != nil {
					t.Fatal(err)
				}
				if err := f.w.restoreDemoClaimHolds(t.Context()); err == nil {
					t.Fatal("fixture did not fail hold recovery")
				}
			}
			f.w.readiness = func(context.Context) (demobuild.WorkerReady, error) {
				return demobuild.WorkerReady{Capability: "anonymous-demo-v1", ClaimCapability: democlaim.Capability, GOARCH: "arm64", Slots: 1, BundleSHA256: strings.Repeat("b", 64)}, nil
			}
			observed := make(chan demobuild.WorkerReady, 1)
			stream := interactive.NewServer(func(ws *websocket.Conn) {
				defer ws.Close()
				deadline := time.NewTimer(time.Second)
				defer deadline.Stop()
				tick := time.NewTicker(time.Millisecond)
				defer tick.Stop()
				for !f.w.buildReady().Valid() {
					select {
					case <-deadline.C:
						return
					case <-tick.C:
					}
				}
				observed <- f.w.demoHeartbeat(time.Now())
			})
			srv := httptest.NewServer(stream)
			defer srv.Close()
			f.w.base = srv.URL
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			_ = f.w.Connect(ctx)
			select {
			case got := <-observed:
				if (got.ClaimCapability == democlaim.Capability) == fail {
					t.Fatalf("recovery failed=%v, advertised claim capability %q", fail, got.ClaimCapability)
				}
			default:
				t.Fatal("root readiness was not observed")
			}
		})
	}
}

func TestDemoMovedFaultStillClaims(t *testing.T) {
	for _, fault := range []string{"signature", "monotonic"} {
		t.Run(fault, func(t *testing.T) { testDemoClaimStream(t, fault) })
	}
}
