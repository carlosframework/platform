package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

type soleFleetFixture struct {
	fx     *interactiveFx
	reg    *registry.Registry
	edge   http.Handler
	tokens map[string]string
	inc    string
}

func newSoleFleetFixture(t *testing.T, owner string) *soleFleetFixture {
	t.Helper()
	fx := newIxFx(t, "replica-sole-box")
	if owner == "" {
		owner = fx.acct
	}
	b1, b2, a1 := ixFleetWorld(t, fx, owner)
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "console.test", App: "console", Unit: "console.service", Kind: "service", Addr: fx.ts.Listener.Addr().String(), Status: "ready", Version: "v-f8-test"}); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableTunnels(edge.NewTunnelHub("tunnel.test", nil))
	rec, _ := ixRecord(t, fx, ixHost)
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	return &soleFleetFixture{fx: fx, reg: reg, edge: e, inc: inc, tokens: map[string]string{"home/b1": b1, "home/b2": b2, "away/a1": a1}}
}

func (f *soleFleetFixture) post(t *testing.T, caller, door string, payload any, want int) []byte {
	t.Helper()
	_, before := ixRecord(t, f.fx, ixHost)
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "https://tunnel.test/api/fleet/replicas/"+f.fx.acct+"/shop/"+ixHost+"/"+door, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.tokens[caller])
	req.Header.Set("Carlos-Tunnel-Name", caller)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.edge.ServeHTTP(w, req)
	if w.Header().Get("X-Carlos-Version") != "v-f8-test" {
		t.Fatalf("%s: not the console response: %d %v", door, w.Code, w.Header())
	}
	if w.Code != want || want == 404 && w.Body.String() != "404 page not found\n" {
		t.Fatalf("%s: %d %s, want %d", door, w.Code, w.Body.String(), want)
	}
	if want == 404 {
		_, after := ixRecord(t, f.fx, ixHost)
		if !bytes.Equal(before, after) {
			t.Fatal("refused request changed record")
		}
	}
	return w.Body.Bytes()
}

func (f *soleFleetFixture) deploy(t *testing.T, caller, version string, digest ...string) {
	t.Helper()
	before, _ := ixRecord(t, f.fx, ixHost)
	raw := f.post(t, caller, "coordinator", map[string]any{"incarnation": f.inc, "op": "acquire", "boot_id": "boot"}, 200)
	var reply replicas.CoordinatorReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	_, box, _ := strings.Cut(caller, "/")
	if reply.Lease.Box != box || reply.RemainingMS <= 0 {
		t.Fatalf("lease: %+v", reply)
	}
	target := replicas.Build{Version: version, Digest: "digest-" + version}
	if len(digest) == 1 {
		target.Digest = digest[0]
	}
	var d replicas.Deploy
	for _, op := range []string{"begin", "releasing", "released"} {
		raw = f.post(t, caller, "release", map[string]any{"incarnation": f.inc, "op": op, "id": "deploy-" + version, "term": reply.Lease.Term, "revision": d.Revision, "target": target}, 200)
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := ixRecord(t, f.fx, ixHost)
	if after.Coordinator == nil || after.Coordinator.Box != box || after.ReplicaDeploy == nil || after.ReplicaDeploy.Phase != "released" || after.ReplicaDeploy.Target.Version != version || after.FleetBox != before.FleetBox || after.FleetBoxAt != before.FleetBoxAt || after.FleetBoxMoved != before.FleetBoxMoved {
		t.Fatalf("result: %+v", after)
	}
}

func (f *soleFleetFixture) refuse(t *testing.T, caller string) {
	t.Helper()
	f.post(t, caller, "coordinator", map[string]any{"incarnation": f.inc, "op": "acquire", "boot_id": "boot"}, 404)
	f.post(t, caller, "release", map[string]any{"incarnation": f.inc, "op": "begin"}, 404)
}

func TestReplicaCoordinatorSoleFleetBox(t *testing.T) {
	for _, kind := range []string{"one-active", "detached-caller", "other-fleet", "other-owner", "labelled-other", "set-other", "set-caller"} {
		t.Run(kind, func(t *testing.T) {
			owner := ""
			if kind == "other-owner" {
				owner = "baj"
			}
			f := newSoleFleetFixture(t, owner)
			rec, _ := ixRecord(t, f.fx, ixHost)
			caller := "home/b1"
			switch kind {
			case "detached-caller":
				caller = "home/b2"
			case "other-fleet":
				caller = "away/a1"
			case "labelled-other":
				rec.FleetBox = "b2"
				ixPutRecord(t, f.fx, rec)
			case "set-other", "set-caller":
				box := "b2"
				if kind == "set-caller" {
					box = "b1"
				}
				rec.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{box}}
				rec.RecordSeq = 1
				ixPutRecord(t, f.fx, rec)
			}
			ds := f.fx.rel.(*deletableStore)
			var extra atomic.Int32
			ds.setGetHook(func(_ context.Context, key string) error {
				if strings.HasPrefix(key, "fleets/") {
					extra.Add(1)
				}
				return nil
			})
			t.Cleanup(func() { ds.setGetHook(nil) })
			if kind == "one-active" || kind == "set-caller" {
				f.deploy(t, caller, "s2")
			} else {
				f.refuse(t, caller)
			}
			if extra.Load() != 0 {
				t.Fatalf("added fleet bucket reads: %d", extra.Load())
			}
		})
	}
}

func TestReplicaCoordinatorSoleFleetBoxJoinsAndLabels(t *testing.T) {
	f := newSoleFleetFixture(t, "")
	f.deploy(t, "home/b1", "s2")
	if err := f.reg.SetFleetBoxStatus("home", "b2", "active"); err != nil {
		t.Fatal(err)
	}
	f.refuse(t, "home/b1")
	rec, _ := ixRecord(t, f.fx, ixHost)
	if err := provision.SetRecordFleetBox(context.Background(), f.fx.rel, rec.Account, rec.App, rec.Host, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "b1", time.Now()); err != nil {
		t.Fatal(err)
	}
	f.post(t, "home/b1", "coordinator", map[string]any{"incarnation": f.inc, "op": "renew", "boot_id": "boot", "term": rec.Coordinator.Term}, 200)
	f.post(t, "home/b1", "release", map[string]any{"incarnation": f.inc, "op": "released", "id": "deploy-s2", "term": rec.Coordinator.Term, "revision": 3, "target": replicas.Build{Version: "s2", Digest: "digest-s2"}}, 200)
	f.refuse(t, "home/b2")
}

func TestReplicaCoordinatorSoleFleetBoxReplacement(t *testing.T) {
	f := newSoleFleetFixture(t, "")
	if err := f.reg.SetFleetBoxStatus("home", "b1", "detached"); err != nil {
		t.Fatal(err)
	}
	f.refuse(t, "home/b1")
	if _, ok := soleActiveFleetBox(f.reg, "home"); ok {
		t.Fatal("empty fleet has a coordinator")
	}
	if err := f.reg.SetFleetBoxStatus("home", "b2", "active"); err != nil {
		t.Fatal(err)
	}
	f.deploy(t, "home/b2", "s2")
	f.refuse(t, "home/b1")
}

func TestReplicaCoordinatorSoleFleetBoxRechecksUnderLock(t *testing.T) {
	for _, door := range []string{"coordinator", "release"} {
		t.Run(door, func(t *testing.T) {
			f := newSoleFleetFixture(t, "")
			f.deploy(t, "home/b1", "s2")
			_, before := ixRecord(t, f.fx, ixHost)
			ds := f.fx.rel.(*deletableStore)
			key := provision.RecordKey(f.fx.acct, "shop", ixHost)
			var reads atomic.Int32
			ds.setGetHook(func(_ context.Context, k string) error {
				if k == key && reads.Add(1) == 2 {
					return f.reg.SetFleetBoxStatus("home", "b2", "active")
				}
				return nil
			})
			t.Cleanup(func() { ds.setGetHook(nil) })
			body, _ := json.Marshal(map[string]any{"incarnation": f.inc, "op": "acquire", "boot_id": "boot"})
			if door == "release" {
				body, _ = json.Marshal(map[string]any{"incarnation": f.inc, "op": "begin"})
			}
			req := httptest.NewRequest(http.MethodPost, "https://tunnel.test/api/fleet/replicas/"+f.fx.acct+"/shop/"+ixHost+"/"+door, bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+f.tokens["home/b1"])
			req.Header.Set("Carlos-Tunnel-Name", "home/b1")
			w := httptest.NewRecorder()
			f.edge.ServeHTTP(w, req)
			if w.Code != 404 || w.Header().Get("X-Carlos-Version") != "v-f8-test" || reads.Load() != 2 {
				t.Fatalf("locked recheck: %d %s, reads %d", w.Code, w.Body.String(), reads.Load())
			}
			ds.setGetHook(nil)
			_, after := ixRecord(t, f.fx, ixHost)
			if !bytes.Equal(before, after) {
				t.Fatal("locked refusal changed record")
			}
		})
	}
}

func TestReplicaCoordinatorSoleFleetBoxStatefulToStateless(t *testing.T) {
	f := newSoleFleetFixture(t, "")
	ctx := context.Background()
	rec, _ := ixRecord(t, f.fx, ixHost)
	rec.Runtime = ""
	ixPutRecord(t, f.fx, rec)
	boxes, err := f.reg.ListFleetBoxes("home")
	if err != nil || len(boxes) != 2 || boxes[0].Status != "active" || boxes[1].Status != "detached" {
		t.Fatalf("r10r boxes: %+v %v", boxes, err)
	}
	ship := func(version string, stateless bool) {
		t.Helper()
		fields := map[string]any{"version": version, "kind": "binary", "stateless": stateless}
		code, out := postShip(t, f.fx.ts.URL+"/api/cli/apps/"+f.fx.acct+"/shop/releases", f.fx.owner, []shipPart{metaOf(t, fields), {name: "linux-" + runtime.GOARCH, body: []byte("test executable " + version)}})
		if code != http.StatusCreated {
			t.Fatalf("ship %s: %d %v", version, code, out)
		}
		m, err := release.GetManifest(ctx, f.fx.rel, f.fx.acct, "shop", version)
		if err != nil || m.Stateless != stateless {
			t.Fatalf("manifest %s: %+v %v", version, m, err)
		}
		if err := release.Promote(ctx, f.fx.rel, f.fx.priv, f.fx.acct, "shop", rec.Channel, version); err != nil {
			t.Fatal(err)
		}
	}
	ship("s1", false)
	boxReg, err := registry.Open(filepath.Join(t.TempDir(), "box.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { boxReg.Close() })
	rt := provision.RouteFor(rec, t.TempDir(), "", false, nil)
	scratch, err := os.MkdirTemp(os.Getenv("TMPDIR"), "f8-s1-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	rt.Socket = filepath.Join(scratch, "app.sock")
	if err := boxReg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := release.Pass(ctx, boxReg, f.fx.rel, f.fx.pub, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	staged, err := boxReg.Get(ixHost)
	if err != nil || staged == nil || staged.Version != "s1" || staged.Stateless {
		t.Fatalf("stateful stage: %+v %v", staged, err)
	}
	listener, err := net.Listen("unix", rt.Socket)
	if err != nil {
		t.Fatal(err)
	}
	app := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("s1")) }))
	app.Listener.Close()
	app.Listener = listener
	app.Start()
	t.Cleanup(app.Close)
	staged.Status = "ready"
	staged.ServingVersion = "s1"
	staged.GoodVersion = "s1"
	if err := boxReg.Upsert(*staged); err != nil {
		t.Fatal(err)
	}
	localEdge, err := edge.New(boxReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	localEdge.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://"+ixHost+"/", nil))
	if w.Code != 200 || w.Body.String() != "s1" || w.Header().Get("X-Carlos-Version") != "s1" {
		t.Fatalf("stateful response: %d %s %v", w.Code, w.Body.String(), w.Header())
	}
	if err := host.WriteFleetBinding(ctx, f.fx.rel, host.FleetBinding{Fleet: "home", Host: ixHost, Box: "b1", BoundAt: time.Now().UnixMilli()}, true); err != nil {
		t.Fatal(err)
	}
	bindingKey := "fleets/home/bindings/" + ixHost + ".json"
	bindingBefore, _, err := f.fx.rel.Get(ctx, bindingKey)
	if err != nil {
		t.Fatal(err)
	}
	ship("s2", true)
	_, manifest, err := release.GetManifestRaw(ctx, f.fx.rel, f.fx.acct, "shop", "s2")
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(manifest))
	ds := f.fx.rel.(*deletableStore)
	var reads atomic.Int32
	ds.setGetHook(func(_ context.Context, key string) error {
		if strings.HasPrefix(key, "fleets/") {
			reads.Add(1)
		}
		return nil
	})
	t.Cleanup(func() { ds.setGetHook(nil) })
	f.deploy(t, "home/b1", "s2", digest)
	if reads.Load() != 0 {
		t.Fatalf("binding used for authorization: %d reads", reads.Load())
	}
	ds.setGetHook(nil)
	bindingAfter, _, err := f.fx.rel.Get(ctx, bindingKey)
	if err != nil || !bytes.Equal(bindingBefore, bindingAfter) {
		t.Fatalf("stateful binding changed: %v", err)
	}
	after, _ := ixRecord(t, f.fx, ixHost)
	if after.FleetBox != "" || after.ReplicaAssignment != nil {
		t.Fatalf("record labelled: %+v", after)
	}
}

func TestReplicaCoordinatorSoleFleetBoxBucketReads(t *testing.T) {
	var baseline map[string]int
	for _, labelled := range []bool{true, false} {
		f := newSoleFleetFixture(t, "")
		if labelled {
			rec, _ := ixRecord(t, f.fx, ixHost)
			if err := provision.SetRecordFleetBox(context.Background(), f.fx.rel, rec.Account, rec.App, rec.Host, provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "b1", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		reads := make(map[string]int)
		var mu sync.Mutex
		ds := f.fx.rel.(*deletableStore)
		ds.setGetHook(func(_ context.Context, key string) error {
			mu.Lock()
			reads[key]++
			mu.Unlock()
			return nil
		})
		f.deploy(t, "home/b1", "s2")
		ds.setGetHook(nil)
		mu.Lock()
		if labelled {
			baseline = reads
		} else if !reflect.DeepEqual(baseline, reads) {
			t.Errorf("bucket reads changed: labelled %v, sole-box %v", baseline, reads)
		}
		mu.Unlock()
	}
}
