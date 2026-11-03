package host

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestDepartureIdentityWithoutEdges(t *testing.T) {
	ctx := context.Background()
	s := boxidtest.NewSigner(t)
	store := release.NewDirStore(t.TempDir())
	p := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { reg.Close() }()
	repo := &departureIdentities{Registry: reg, Store: store, Verifier: boxid.Verifier{Account: "111122223333", Certs: s.Certs()}, Fixed: map[string]string{"fixed": "i-1123456789abcdef0"}, Region: "eu-west-1"}
	_, raw := s.Record(t, "fixed", "111122223333", "eu-west-1", "i-1123456789abcdef0")
	if _, err = store.Put(ctx, boxid.Key("fixed"), raw, ""); err != nil {
		t.Fatal(err)
	}
	obs := hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "fixed", Scope: hadeparture.Scope{CloudRegion: "eu-west-1", DataBucket: "data", SecretsKeyFP: "fp"}}, EdgesKey: "control/edges/fixed.json", EdgesETag: "exact"}
	got, err := repo.Observe(ctx, obs)
	if err != nil || got.Box.InstanceID != "i-1123456789abcdef0" {
		t.Fatalf("observe %+v %v", got, err)
	}
	reg.Close()
	reg, err = registry.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	repo.Registry = reg
	got, ok, err := repo.Resolve(ctx, "fixed", "i-1123456789abcdef0")
	if err != nil || !ok || got.EdgesETag != "exact" || !got.Known {
		t.Fatalf("retained %+v %v %v", got, ok, err)
	}
	_, poison := s.Record(t, "poison", "111122223333", "eu-west-1", "i-1123456789abcdef0")
	if _, err = repo.verify(ctx, "poison", poison); err == nil {
		t.Fatal("unsigned reference accepted")
	}
	repo.Fixed["poison"] = "i-1123456789abcdef0"
	if _, err = repo.verify(ctx, "poison", poison); err == nil {
		t.Fatal("duplicate iid accepted")
	}
	obs.PlacementNull = true
	if _, err = repo.Observe(ctx, obs); err == nil {
		t.Fatal("null placement accepted")
	}
}
func TestDepartureUnknownIdentityBudget(t *testing.T) {
	ctx := context.Background()
	s := boxidtest.NewSigner(t)
	store := release.NewDirStore(t.TempDir())
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	repo := &departureIdentities{Registry: reg, Store: store, Verifier: boxid.Verifier{Account: "111122223333", Certs: s.Certs()}, Region: "eu-west-1", Now: func() time.Time { return time.Unix(100, 0) }}
	for n := 0; n < 35; n++ {
		iid := fmt.Sprintf("i-%017x", n+1)
		ref := groupReferenceOf("111122223333", iid)
		_, raw := s.Record(t, ref, "111122223333", "eu-west-1", iid)
		if _, err = store.Put(ctx, boxid.Key(ref), raw, ""); err != nil {
			t.Fatal(err)
		}
	}
	done, _, err := repo.Walk(ctx)
	if err != nil || done {
		t.Fatalf("first page %v %v", done, err)
	}
	walk, err := reg.LoadHAIdentityWalk(ctx)
	if err != nil || walk.Offset != 32 || len(walk.Keys) != 35 {
		t.Fatalf("durable cursor %+v %v", walk, err)
	}
	done, at, err := repo.Walk(ctx)
	if err != nil || !done || !at.Equal(time.Unix(100, 0)) {
		t.Fatalf("complete %v %v %v", done, at, err)
	}
	if _, err = store.Put(ctx, boxid.Key("bad"), []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 2; n++ {
		done, _, _ = repo.Walk(ctx)
		if n == 1 && !done {
			t.Fatal("malformed record blocked every iid")
		}
	}
}

func TestDepartureWalkFailureIsolation(t *testing.T) {
	a, _, _ := departureArmFixture(t)
	store, err := a.OpenStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	repo := &departureIdentities{Registry: a.Registry, Store: store, Verifier: a.Verifier, Region: a.Self.Scope.CloudRegion}
	// The signed fixed identity has no configured binding. It blocks its own iid.
	complete, _, err := repo.Walk(t.Context())
	if err != nil || !complete {
		t.Fatal("unbound fixed ref blocked walk", complete, err)
	}
	w, err := a.Registry.LoadHAIdentityWalk(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !repo.walkBlocks(w.LastBlocked, "i-1123456789abcdef0") || repo.walkBlocks(w.LastBlocked, "i-2123456789abcdef0") {
		t.Fatal("fixed binding failure spilled across iids", w)
	}
	// A malformed record blocks its independently configured iid only.
	repo.Fixed = map[string]string{"broken": "i-3123456789abcdef0"}
	if _, err = store.Put(t.Context(), boxid.Key("broken"), []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	complete, _, err = repo.Walk(t.Context())
	if err != nil || !complete {
		t.Fatal(complete, err)
	}
	w, err = a.Registry.LoadHAIdentityWalk(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !repo.walkBlocks(w.LastBlocked, "i-3123456789abcdef0") || repo.walkBlocks(w.LastBlocked, "i-2123456789abcdef0") {
		t.Fatal("malformed record blocks unrelated iid", w)
	}
}

func TestDepartureUnverifiedIdentityBackoff(t *testing.T) {
	for _, mode := range []string{"unbound", "malformed", "missing"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRig(t, 0)
			signer := boxidtest.NewSigner(t)
			store := &departureIdentityReads{Store: x.store}
			repo := &departureIdentities{Registry: x.r, Store: store, Verifier: boxid.Verifier{Account: x.d.Box.Account, Certs: signer.Certs()}, Fixed: map[string]string{}, Region: x.d.Box.Scope.CloudRegion, Now: func() time.Time { return x.now }}
			_, raw := signer.Record(t, "fixed", x.d.Box.Account, repo.Region, x.d.Box.InstanceID)
			if mode == "malformed" {
				raw = []byte(`{}`)
			}
			if mode != "missing" {
				if _, err := x.store.Put(t.Context(), boxid.Key("fixed"), raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			obs := hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "fixed", Scope: x.d.Box.Scope}, EdgesKey: "control/edges/fixed.json", EdgesETag: "first"}
			start := x.now
			check := func(sec, want int) {
				t.Helper()
				x.now = start.Add(time.Duration(sec) * time.Second)
				if _, err := repo.Observe(t.Context(), obs); err == nil {
					t.Fatal("unverified identity accepted")
				}
				if _, _, err := repo.Walk(t.Context()); err != nil {
					t.Fatal(err)
				}
				if store.gets != want {
					t.Fatalf("second=%d GETs=%d want=%d", sec, store.gets, want)
				}
			}
			for _, step := range []struct{ sec, gets int }{{0, 1}, {29, 1}, {30, 2}, {89, 2}, {90, 3}, {209, 3}, {210, 4}, {509, 4}, {510, 5}} {
				check(step.sec, step.gets)
			}
			for sec := 540; sec <= 4110; sec += 30 {
				check(sec, 5+(sec-510)/300)
			}
			if store.gets-5 != 12 {
				t.Fatalf("saturated hour GETs=%d", store.gets-5)
			}
			obs.EdgesETag = "changed"
			check(4111, 18)
			repo.Fixed["fixed"] = x.d.Box.InstanceID
			x.now = start.Add(4112 * time.Second)
			_, err := repo.Observe(t.Context(), obs)
			if (err == nil) != (mode == "unbound") || store.gets != 19 {
				t.Fatalf("binding reset err=%v GETs=%d", err, store.gets)
			}
		})
	}
}
