package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestDepartureSameRefRecreation(t *testing.T) {
	for _, mode := range []string{"verified", "unsigned", "forged", "wrong-account", "wrong-region", "unconfigured", "duplicate-iid"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRigRef(t, 1, "dead")
			signer := boxidtest.NewSigner(t)
			repo := &departureIdentities{Registry: x.r, Store: x.store, Verifier: boxid.Verifier{Account: x.d.Box.Account, Certs: signer.Certs()}, Fixed: map[string]string{x.d.Box.Ref: x.d.Box.InstanceID}, Region: x.d.Box.Scope.CloudRegion}
			_, oldRaw := signer.Record(t, x.d.Box.Ref, x.d.Box.Account, repo.Region, x.d.Box.InstanceID)
			if _, err := x.store.Put(t.Context(), boxid.Key(x.d.Box.Ref), oldRaw, ""); err != nil {
				t.Fatal(err)
			}
			obs := hadeparture.BoxObservation{Known: true, Box: x.d.Box, EdgesKey: x.d.EdgesKey, EdgesETag: x.d.EdgesETag}
			old, err := repo.Observe(t.Context(), obs)
			if err != nil {
				t.Fatal(err)
			}
			x.c.cfg.Identities = repo
			x.d.Box = old.Box
			db, err := sql.Open("sqlite", x.r.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			body, _ := json.Marshal(x.d)
			if _, err = db.Exec(`UPDATE ha_departures SET body=? WHERE id=?`, body, x.d.ID); err != nil {
				t.Fatal(err)
			}
			x.pass(t)
			newIID := "i-2123456789abcdef0"
			if mode != "unconfigured" {
				repo.Fixed[x.d.Box.Ref] = newIID
			}
			account, region := x.d.Box.Account, repo.Region
			if mode == "wrong-account" {
				account = "444455556666"
			}
			if mode == "wrong-region" {
				region = "us-east-1"
			}
			rec, raw := signer.Record(t, x.d.Box.Ref, account, region, newIID)
			if mode == "unsigned" {
				rec.IdentitySignature = ""
				raw, _ = json.Marshal(rec)
			}
			if mode == "forged" {
				_, raw = boxidtest.NewSigner(t).Record(t, x.d.Box.Ref, account, region, newIID)
			}
			if mode == "duplicate-iid" {
				repo.Fixed["other"] = newIID
				_, other := signer.Record(t, "other", account, region, newIID)
				if _, err = repo.verify(t.Context(), "other", other); err != nil {
					t.Fatal(err)
				}
			}
			_, oldTag, err := x.store.Get(t.Context(), boxid.Key(x.d.Box.Ref))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = x.store.Put(t.Context(), boxid.Key(x.d.Box.Ref), raw, oldTag); err != nil {
				t.Fatal(err)
			}
			edgeRaw, _ := json.Marshal(edgesfile.PlacementView{V: 1, Box: x.d.Box.Ref, BoxID: x.d.Box.Ref, Region: repo.Region, DataBucket: x.d.Box.Scope.DataBucket, SecretsKeyFP: x.d.Box.Scope.SecretsKeyFP})
			tag, err := x.store.Put(t.Context(), x.d.EdgesKey, edgeRaw, x.d.EdgesETag)
			if err != nil {
				t.Fatal(err)
			}
			obs.EdgesETag = tag
			got, observeErr := repo.Observe(t.Context(), obs)
			if mode == "verified" {
				if observeErr != nil || got.Box.InstanceID != newIID {
					t.Fatalf("replacement did not rebind: iid=%s err=%v", got.Box.InstanceID, observeErr)
				}
				proof, err := repo.Proof(t.Context(), old.Box.Ref, old.Box.InstanceID)
				if err != nil || proof.Evidence().RecordSHA256 != old.Box.RecordSHA256 {
					t.Fatalf("old proof lost: %+v %v", proof, err)
				}
			} else if observeErr != nil || got.Box.InstanceID != old.Box.InstanceID {
				t.Fatalf("%s replacement accepted: %+v", mode, got)
			}
			retained, ok, err := repo.Resolve(t.Context(), old.Box.Ref, old.Box.InstanceID)
			if err != nil || !ok || retained.Box != old.Box || mode == "verified" && retained != old {
				t.Fatalf("old incarnation changed: %+v %v", retained, err)
			}
			latest, ok, err := repo.Resolve(t.Context(), old.Box.Ref, "")
			want := old.Box.InstanceID
			if mode == "verified" {
				want = newIID
			}
			if err != nil || !ok || latest.Box.InstanceID != want {
				t.Fatalf("latest=%+v err=%v", latest, err)
			}
			// Fixed-ref completion retains the file and resolves the verified replacement.
			_, _ = x.c.ScanPass(t.Context())
			x.now = x.now.Add(301 * time.Second)
			_, _ = x.c.ScanPass(t.Context())
			d, err := x.r.Departure(t.Context(), x.d.ID)
			if err != nil {
				t.Fatal(err)
			}
			if (d.Phase == "complete") != (mode == "verified") {
				t.Fatalf("phase=%s mode=%s", d.Phase, mode)
			}
			if _, current, err := x.store.Get(t.Context(), x.d.EdgesKey); err != nil || current != tag {
				t.Fatalf("replacement edges deleted: %s %v", current, err)
			}
		})
	}
}

func TestDepartureInventoryWaitPageBound(t *testing.T) {
	for _, mode := range []string{"incomplete", "old-source", "old-walk"} {
		t.Run(mode, func(t *testing.T) {
			x := newScanRig(t, 1)
			start := x.now
			if err := x.r.ReobserveDeparture(t.Context(), x.d.ID, start); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "incomplete":
				x.inv.Complete = false
			case "old-source":
				x.inv.WalkStartedAt = start.Add(time.Second)
			case "old-walk":
				x.inv.SourceReadStartedAt = start.Add(time.Second)
			}
			pages, notices := 0, 0
			x.c.cfg.Page = func(context.Context, registry.HADeparture, []provision.DepartureHost) error { pages++; return nil }
			x.c.cfg.Logf = func(format string, _ ...any) {
				if strings.HasPrefix(format, "Duties from box") {
					notices++
				}
			}
			for _, step := range []struct {
				age  time.Duration
				want int
			}{{0, 0}, {30 * time.Minute, 0}, {33 * time.Minute, 0}, {38 * time.Minute, 1}, {65 * time.Minute, 1}, {98 * time.Minute, 2}} {
				x.now = start.Add(step.age)
				if _, err := x.c.ScanPass(t.Context()); err != nil {
					t.Fatal(err)
				}
				d, err := x.r.Departure(t.Context(), x.d.ID)
				if err != nil {
					t.Fatal(err)
				}
				if pages != step.want || notices != step.want || (step.want == 0 && !d.LastPage.IsZero()) {
					t.Fatalf("age=%s pages=%d notices=%d last_page=%s, want=%d", step.age, pages, notices, d.LastPage, step.want)
				}
				if x.locks.reads != 0 || x.imports != 0 || d.Phase == "complete" {
					t.Fatal("stale inventory made progress")
				}
			}
		})
	}
}

type departureIdentityReads struct {
	release.Store
	gets     int
	omitETag bool
}

func (s *departureIdentityReads) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	raw, tag, err := s.Store.Get(ctx, key)
	if s.omitETag {
		tag = ""
	}
	return raw, tag, err
}

func (s *departureIdentityReads) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	return s.Store.(release.PageLister).ListPage(ctx, prefix, after, limit)
}

func TestDepartureIdentityRebindingGuards(t *testing.T) {
	x := newScanRig(t, 0)
	signer := boxidtest.NewSigner(t)
	store := &departureIdentityReads{Store: x.store}
	repo := &departureIdentities{Registry: x.r, Store: store, Verifier: boxid.Verifier{Account: x.d.Box.Account, Certs: signer.Certs()}, Fixed: map[string]string{"fixed": x.d.Box.InstanceID}, Region: x.d.Box.Scope.CloudRegion}
	_, raw := signer.Record(t, "fixed", x.d.Box.Account, repo.Region, x.d.Box.InstanceID)
	tag, err := x.store.Put(t.Context(), boxid.Key("fixed"), raw, "")
	if err != nil {
		t.Fatal(err)
	}
	obs := hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "fixed", Scope: x.d.Box.Scope}, EdgesKey: "control/edges/fixed.json", EdgesETag: "first"}
	old, err := repo.Observe(t.Context(), obs)
	if err != nil {
		t.Fatal(err)
	}
	delete(repo.Fixed, "fixed")
	if _, err = repo.verify(t.Context(), "fixed", raw); err != nil {
		t.Fatal("cached verified binding lost", err)
	}
	for range 3 {
		if _, err = repo.Observe(t.Context(), obs); err != nil {
			t.Fatal(err)
		}
	}
	if store.gets != 1 {
		t.Fatalf("warm cache performed %d GETs", store.gets)
	}
	var rewritten boxid.Record
	if err = json.Unmarshal(raw, &rewritten); err != nil {
		t.Fatal(err)
	}
	rewritten.WrittenAt = "2026-11-03T00:00:00Z"
	changed, _ := json.Marshal(rewritten)
	if _, err = repo.verify(t.Context(), "fixed", changed); err == nil {
		t.Fatal("same iid gained another record digest")
	}
	nextIID := "i-2123456789abcdef0"
	_, replacement := signer.Record(t, "fixed", x.d.Box.Account, repo.Region, nextIID)
	if _, err = repo.verify(t.Context(), "fixed", replacement); err == nil {
		t.Fatal("signed record selected its own fixed binding")
	}
	repo.Fixed["fixed"] = nextIID
	if _, err = x.store.Put(t.Context(), boxid.Key("fixed"), replacement, tag); err != nil {
		t.Fatal(err)
	}
	// The event-triggered walk must refresh a known ref with a changed independent binding.
	if done, _, err := repo.Walk(t.Context()); err != nil || !done {
		t.Fatalf("walk: %v %v", done, err)
	}
	if store.gets != 2 {
		t.Fatalf("replacement needed %d GETs", store.gets-1)
	}
	obs.EdgesETag = "second"
	latest, err := repo.Observe(t.Context(), obs)
	if err != nil || latest.Box.InstanceID != nextIID {
		t.Fatalf("observe: %+v %v", latest, err)
	}
	if store.gets != 2 {
		t.Fatal("verified incarnation fetched again")
	}
	// A stale configuration and old signed record cannot roll the latest binding back.
	repo.Fixed["fixed"] = old.Box.InstanceID
	if _, err = repo.verify(t.Context(), "fixed", raw); err == nil {
		t.Fatal("historical binding replay accepted")
	}
	retained, ok, err := repo.Resolve(t.Context(), "fixed", old.Box.InstanceID)
	if err != nil || !ok || retained != old {
		t.Fatalf("history lost: %+v %v", retained, err)
	}
	// Group bindings are deterministic even when a supplied map claims otherwise.
	groupIID := "i-3123456789abcdef0"
	ref := groupReferenceOf(x.d.Box.Account, groupIID)
	_, groupRaw := signer.Record(t, ref, x.d.Box.Account, repo.Region, groupIID)
	if _, err = repo.verify(t.Context(), ref, groupRaw); err != nil {
		t.Fatal(err)
	}
	repo.Fixed[ref] = "i-4123456789abcdef0"
	_, badGroup := signer.Record(t, ref, x.d.Box.Account, repo.Region, repo.Fixed[ref])
	if _, err = repo.verify(t.Context(), ref, badGroup); err == nil {
		t.Fatal("group binding overridden by fixed map")
	}
}

func TestDepartureReplacementRefusalBackoff(t *testing.T) {
	x := newScanRig(t, 0)
	signer := boxidtest.NewSigner(t)
	store := &departureIdentityReads{Store: x.store}
	repo := &departureIdentities{Registry: x.r, Store: store, Verifier: boxid.Verifier{Account: x.d.Box.Account, Certs: signer.Certs()}, Fixed: map[string]string{"fixed": x.d.Box.InstanceID}, Region: x.d.Box.Scope.CloudRegion, Now: func() time.Time { return x.now }}
	_, raw := signer.Record(t, "fixed", x.d.Box.Account, repo.Region, x.d.Box.InstanceID)
	tag, err := x.store.Put(t.Context(), boxid.Key("fixed"), raw, "")
	if err != nil {
		t.Fatal(err)
	}
	obs := hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "fixed", Scope: x.d.Box.Scope}, EdgesKey: "control/edges/fixed.json", EdgesETag: "first"}
	old, err := repo.Observe(t.Context(), obs)
	if err != nil {
		t.Fatal(err)
	}
	repo.Fixed["fixed"] = "i-2123456789abcdef0"
	start := x.now
	base := store.gets
	check := func(age time.Duration, want int) {
		t.Helper()
		x.now = start.Add(age)
		got, e := repo.Observe(t.Context(), obs)
		if e != nil || got.Box != old.Box {
			t.Errorf("age=%s lost verified observation: %+v err=%v", age, got, e)
		}
		// The event walk shares the refusal cache with edge observations.
		if done, _, e := repo.Walk(t.Context()); e != nil || !done {
			t.Fatalf("walk: done=%v err=%v", done, e)
		}
		w, e := x.r.LoadHAIdentityWalk(t.Context())
		if e != nil || !repo.walkBlocks(w.LastBlocked, repo.Fixed["fixed"]) {
			t.Fatalf("missing replacement considered unrelated: %+v %v", w, e)
		}
		if store.gets-base != want {
			t.Fatalf("age=%s GETs=%d want=%d", age, store.gets-base, want)
		}
	}
	for _, step := range []struct{ seconds, gets int }{{0, 1}, {29, 1}, {30, 2}, {89, 2}, {90, 3}, {209, 3}, {210, 4}, {509, 4}, {510, 5}} {
		check(time.Duration(step.seconds)*time.Second, step.gets)
	}
	base = store.gets
	for sec := 540; sec <= 4110; sec += 30 {
		// Simulate ordinary callbacks for a full hour at the saturated delay.
		x.now = start.Add(time.Duration(sec) * time.Second)
		if _, err = repo.Observe(t.Context(), obs); err != nil {
			t.Fatal(err)
		}
		want := (sec - 510) / 300
		if store.gets-base != want {
			t.Fatalf("saturated second=%d GETs=%d want=%d", sec, store.gets-base, want)
		}
	}
	if store.gets-base != 12 {
		t.Fatalf("saturated hour GETs=%d", store.gets-base)
	}
	_, replacement := signer.Record(t, "fixed", x.d.Box.Account, repo.Region, repo.Fixed["fixed"])
	if _, err = x.store.Put(t.Context(), boxid.Key("fixed"), replacement, tag); err != nil {
		t.Fatal(err)
	}
	x.now = x.now.Add(300 * time.Second)
	got, err := repo.Observe(t.Context(), obs)
	if err != nil || got.Box.InstanceID != repo.Fixed["fixed"] {
		t.Fatalf("replacement not recovered: %+v %v", got, err)
	}
	if _, _, count := repo.pendingReplacement(); count != 0 {
		t.Fatal("successful replacement retained a refusal")
	}
	retained, ok, err := repo.Resolve(t.Context(), old.Box.Ref, old.Box.InstanceID)
	if err != nil || !ok || retained.Box != old.Box {
		t.Fatalf("old binding lost: %+v %v", retained, err)
	}
}

func TestDepartureReplacementSummaryPage(t *testing.T) {
	for _, withHint := range []bool{false, true} {
		t.Run(fmt.Sprint(withHint), func(t *testing.T) {
			testDepartureReplacementSummaryPage(t, withHint)
		})
	}
}

func testDepartureReplacementSummaryPage(t *testing.T, withHint bool) {
	x := newScanRig(t, 0)
	repo := bindScanIdentity(t, x, "fixed", x.d.Box.InstanceID)
	repo.Now = func() time.Time { return x.now }
	repo.Fixed["fixed"] = "i-2123456789abcdef0"
	x.c.cfg.Identities = repo
	x.c.cfg.NewReader = nil
	obs, ok, err := repo.Resolve(t.Context(), "fixed", "")
	if err != nil || !ok {
		t.Fatal(err)
	}
	obs.PublishedAt = time.Time{}
	x.c.view.Peers = []hadeparture.BoxObservation{obs}
	pages := 0
	x.c.cfg.PageIdentity = func(_ context.Context, h registry.HAPendingTermination, code string) error {
		pages++
		if h.IID != repo.Fixed["fixed"] || !strings.Contains(code, "identity_replacement") {
			t.Errorf("page=%+v code=%s", h, code)
		}
		return nil
	}
	if withHint {
		h := registry.HAPendingTermination{Account: x.d.Box.Account, Region: repo.Region, IID: repo.Fixed["fixed"], ReceivedAt: x.now}
		if err = x.r.ParkTermination(t.Context(), h, ""); err != nil {
			t.Fatal(err)
		}
	}
	start := x.now
	for tick := 0; tick <= 240; tick++ {
		x.now = start.Add(time.Duration(tick) * 30 * time.Second)
		if err = x.c.step(t.Context()); err != nil {
			t.Fatal(err)
		}
		if want := tick/120 + 1; pages != want {
			t.Fatalf("tick=%d pages=%d want=%d", tick, pages, want)
		}
	}
	hint := registry.HAPendingTermination{Account: x.d.Box.Account, Region: repo.Region, IID: repo.Fixed["fixed"], ReceivedAt: x.now}
	if err = x.r.ParkTermination(t.Context(), hint, ""); err != nil {
		t.Fatal(err)
	}
	if page, e := x.r.RetryPendingTermination(t.Context(), hint, x.now, "identity_unbound"); e != nil || page {
		t.Fatalf("replacement page bypassed receiver summary cap: page=%v err=%v", page, e)
	}
}

func TestDepartureInventoryWaitCadence(t *testing.T) {
	x := newScanRig(t, 1)
	x.inv.Complete = false
	for range 8 {
		if _, err := x.c.ScanPass(t.Context()); err != nil {
			t.Fatal(err)
		}
		d, err := x.r.Departure(t.Context(), x.d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if d.RetryCount != 0 || d.NextAttempt.Sub(x.now) != 30*time.Second {
			t.Fatalf("inventory escalated retry: count=%d wait=%s", d.RetryCount, d.NextAttempt.Sub(x.now))
		}
		x.now = x.now.Add(30 * time.Second)
	}
	x.inv.Complete = true
	x.inv.SourceReadStartedAt, x.inv.WalkStartedAt = x.now, x.now
	if progress, err := x.c.ScanPass(t.Context()); err != nil || !progress || x.imports != 1 {
		t.Fatalf("fresh walk missed next tick: progress=%v imports=%d err=%v", progress, x.imports, err)
	}
}

func TestDepartureReplacementRevisionBackoff(t *testing.T) {
	for _, omitETag := range []bool{false, true} {
		t.Run(fmt.Sprint(omitETag), func(t *testing.T) {
			x := newScanRig(t, 0)
			repo := bindScanIdentity(t, x, "fixed", x.d.Box.InstanceID)
			repo.Now = func() time.Time { return x.now }
			store := &departureIdentityReads{Store: x.store, omitETag: omitETag}
			repo.Store = store
			obs, _, err := repo.Resolve(t.Context(), "fixed", "")
			if err != nil {
				t.Fatal(err)
			}
			repo.Fixed["fixed"] = "i-2123456789abcdef0"
			start := x.now
			for _, seconds := range []int{0, 30, 90, 210} {
				x.now = start.Add(time.Duration(seconds) * time.Second)
				if _, err = repo.Observe(t.Context(), obs); err != nil {
					t.Fatal(err)
				}
			}
			_, tag, err := x.store.Get(t.Context(), boxid.Key("fixed"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = x.store.Put(t.Context(), boxid.Key("fixed"), []byte(`{"v":1}`), tag); err != nil {
				t.Fatal(err)
			}
			for _, step := range []struct{ seconds, gets int }{{510, 5}, {539, 5}, {540, 6}, {599, 6}, {600, 7}} {
				x.now = start.Add(time.Duration(step.seconds) * time.Second)
				got, err := repo.Observe(t.Context(), obs)
				if err != nil || got.Box != obs.Box || store.gets != step.gets {
					t.Fatalf("changed revision: second=%d GETs=%d want=%d observation=%+v err=%v", step.seconds, store.gets, step.gets, got, err)
				}
			}
		})
	}
}

func TestDepartureReplacementConcurrentCallbacks(t *testing.T) {
	x := newScanRig(t, 0)
	repo := bindScanIdentity(t, x, "fixed", x.d.Box.InstanceID)
	repo.Now = func() time.Time { return x.now }
	store := &departureIdentityReads{Store: x.store}
	repo.Store = store
	obs, _, err := repo.Resolve(t.Context(), "fixed", "")
	if err != nil {
		t.Fatal(err)
	}
	repo.Fixed["fixed"] = "i-2123456789abcdef0"
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			got, err := repo.Observe(t.Context(), obs)
			if err != nil || got.Box != obs.Box {
				t.Errorf("observation lost: %+v %v", got, err)
			}
		})
	}
	wg.Wait()
	if store.gets != 1 {
		t.Fatalf("concurrent replacement GETs=%d want=1", store.gets)
	}
}
