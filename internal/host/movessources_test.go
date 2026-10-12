package host

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The moves park providers (Plan 5 Task 9a): the view, the lease set, the
// claim Plan 12 guard, the registration and the arming.

const (
	vwHost = "vw.example"
	vwAcct = "acct"
	vwApp  = "app"
	vwMove = "mv_vwvwvwvwvwvwvwvwvwvwvwvwvw"
	vwRb   = "rb_vwvwvwvwvwvwvwvwvwvwvwvwvw"
)

var vwCreated = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

// vwFixture is one host's claim observation, its record and its data
// bucket, for the view.
type vwFixture struct {
	inc, location string
	rec           *provision.Record
	bucket        *leasetest.VersionedBucket
	reads, lists  int
}

func newVwFixture(t *testing.T) *vwFixture {
	t.Helper()
	inc, err := hostclaim.Incarnation(vwAcct, vwApp, vwHost, vwCreated)
	if err != nil {
		t.Fatal(err)
	}
	f := &vwFixture{inc: inc, location: "instances/" + vwHost + "/" + inc, bucket: leasetest.NewVersionedBucket()}
	f.bucket.AddBucket("data")
	f.rec = &provision.Record{Schema: 1, Host: vwHost, App: vwApp, Account: vwAcct, CreatedAt: vwCreated, Region: "ie"}
	return f
}

func (f *vwFixture) records() MovesRecordReader {
	return func(_ context.Context, acct, app, host string) (*provision.Record, error) {
		f.reads++
		if acct != vwAcct || app != vwApp || host != vwHost || f.rec == nil {
			return nil, errors.New("no such record")
		}
		cp := *f.rec
		return &cp, nil
	}
}

// countingReader counts the view's listings, to show a non-authoritative
// region reads nothing.
type countingReader struct {
	*leasetest.VersionedBucket
	f *vwFixture
}

func (r countingReader) ListVersions(ctx context.Context, bucket, prefix string) ([]lease.ObjectVersion, error) {
	r.f.lists++
	return r.VersionedBucket.ListVersions(ctx, bucket, prefix)
}

func (f *vwFixture) view(region string) func(context.Context, hostclaim.Observed) (park.View, error) {
	return movesParkView(f.records(), countingReader{f.bucket, f}, "data", region)
}

// holder is the fixture's holder at generation gen with admissions, each
// "generation@region".
func (f *vwFixture) holder(gen string, admissions ...string) *hostclaim.Holder {
	h := &hostclaim.Holder{Family: "instance", Key: provision.RecordKey(vwAcct, vwApp, vwHost), Account: vwAcct, App: vwApp,
		Incarnation: f.inc, CreatedAt: vwCreated, Location: f.location, Generation: gen, Stamp: 3, Session: 3}
	for i, a := range admissions {
		g, r, _ := strings.Cut(a, "@")
		h.Admissions = append(h.Admissions, hostclaim.AdmissionRecord{Session: uint64(i + 1), Box: r + "-box", Generation: g, Mode: "cold", Region: r})
	}
	return h
}

func vwObs(c *hostclaim.Claim) hostclaim.Observed {
	c.Host = vwHost
	return hostclaim.Observed{Host: vwHost, ETag: "etag-1", Claim: c}
}

func (f *vwFixture) move(state string) {
	f.rec.Move = &provision.MoveState{ID: vwMove, Incarnation: f.inc, From: "ie", To: "uk", State: state}
}

// marker writes generation.json at the location naming gen, pinning a
// snapshot of it, and returns the marker's version and the snapshot's.
func (f *vwFixture) marker(t *testing.T, gen, inc string) (markerVersion, snapshot string) {
	t.Helper()
	snapKey := f.location + "/g-" + gen + "/0009/0000000000000001-0000000000000005.ltx"
	snapshot = f.bucket.Put("data", snapKey, []byte("snapshot"))
	body, err := json.Marshal(map[string]any{"op": gen, "incarnation": inc, "host": vwHost, "box": "uk-box", "installed_at": vwCreated,
		"manifest_sha256": "x", "snapshot_key": snapKey, "snapshot_version": snapshot, "snapshot_txid": 5, "snapshot_crc64": 1})
	if err != nil {
		t.Fatal(err)
	}
	return f.bucket.Put("data", f.location+"/generation.json", body), snapshot
}

// TestMoveParkViewFollowsTheAuthoritativeRegionTable: one row per claim
// state of the spec's table (§5.1), seen from a region that is neither, so
// only the authoritative region is asked of the view, plus the refusals.
func TestMoveParkViewFollowsTheAuthoritativeRegionTable(t *testing.T) {
	type row struct {
		name  string
		claim func(f *vwFixture) *hostclaim.Claim
		rec   func(f *vwFixture)
		want  string // "" wants a refusal
	}
	op := func(kind, phase string) hostclaim.Op {
		return hostclaim.Op{Kind: kind, ID: vwMove, Phase: phase, Exec: "box"}
	}
	rows := []row{
		{"free", func(f *vwFixture) *hostclaim.Claim { return &hostclaim.Claim{} }, nil, movesNoLiveRegion},
		{"creating", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder(""), Op: hostclaim.Op{Kind: hostclaim.KindCreating, ID: "op"}}
		}, nil, movesNoLiveRegion},
		{"deleting", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: hostclaim.Op{Kind: hostclaim.KindDeleting, ID: "op"}}
		}, nil, movesNoLiveRegion},
		{"parking", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: hostclaim.Op{Kind: hostclaim.KindParking, ID: "op"}}
		}, nil, movesNoLiveRegion},
		{"purging", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: hostclaim.Op{Kind: hostclaim.KindPurging, ID: "op"}}
		}, nil, movesNoLiveRegion},
		{"serving: the admission's region", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "old@ie", "cur@uk"), Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: "uk-box"}}
		}, nil, "uk"},
		{"serving: a legacy holder takes the record's region", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder(""), Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: "box"}}
		}, nil, "ie"},
		{"serving: no admission and no record region", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder(""), Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: "box"}}
		}, func(f *vwFixture) { f.rec.Region = "" }, ""},
		{"pushing", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@uk"), Op: hostclaim.Op{Kind: hostclaim.KindPushing, ID: "push"}}
		}, nil, "uk"},
		{"moving before the flip", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: op(hostclaim.KindMoving, hostclaim.PhaseMoving)}
		}, func(f *vwFixture) { f.move(provision.MoveCutting) }, "ie"},
		{"reverting", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: op(hostclaim.KindReverting, "")}
		}, func(f *vwFixture) { f.move(provision.MoveReverting) }, "ie"},
		{"landing before the target's probe is admitted", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: op(hostclaim.KindLanding, provision.LandBuilding)}
		}, func(f *vwFixture) { f.move(provision.MoveLanding) }, "ie"},
		{"landing from the target's probe's admission", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder(vwMove, "cur@ie", vwMove+"@uk"), Op: op(hostclaim.KindLanding, provision.LandProbing)}
		}, func(f *vwFixture) { f.move(provision.MoveLanding) }, "uk"},
		{"landing committed", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("fresh2", "cur@ie", vwMove+"@uk", "fresh2@uk"), Op: op(hostclaim.KindLanding, hostclaim.PhaseCommitted)}
		}, func(f *vwFixture) { f.move(provision.MoveCommitted) }, "uk"},
		{"landing committed with no admission in the target", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: op(hostclaim.KindLanding, hostclaim.PhaseCommitted)}
		}, func(f *vwFixture) { f.move(provision.MoveCommitted) }, ""},
		{"landing closed record first (M4)", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder(vwMove, "cur@ie", vwMove+"@uk"), Op: op(hostclaim.KindLanding, hostclaim.PhaseCommitted)}
		}, func(f *vwFixture) {
			f.rec.LastMove = &provision.MoveOutcome{ID: vwMove, Outcome: "done", At: vwCreated}
		}, "uk"},
		{"restoring, clean, from the return CAS", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie", vwMove+"@uk"), Op: op(hostclaim.KindRestoring, hostclaim.PhaseClaimed)}
		}, func(f *vwFixture) { f.move(provision.MoveRollingBack) }, "ie"},
		{"restoring, dirty, before the source's probe", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder(vwMove, "cur@ie", vwMove+"@uk"), Op: op(hostclaim.KindRestoring, hostclaim.PhaseClaimed)}
		}, func(f *vwFixture) { f.move(provision.MoveRollingBack) }, "uk"},
		{"restoring, dirty, from the source's probe's admission", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder(vwRb, "cur@ie", vwMove+"@uk", vwRb+"@ie"), Op: op(hostclaim.KindRestoring, hostclaim.PhaseProbing)}
		}, func(f *vwFixture) { f.move(provision.MoveRollingBack) }, "ie"},
		{"restoring before any admission of the generation", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder(""), Op: op(hostclaim.KindRestoring, hostclaim.PhaseReleasing)}
		}, func(f *vwFixture) { f.move(provision.MoveRollingBack) }, "ie"},
		{"moving with the generation admitted in the target", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@uk"), Op: op(hostclaim.KindMoving, hostclaim.PhaseMoving)}
		}, func(f *vwFixture) { f.move(provision.MoveCutting) }, ""},
		{"a move op the record does not carry", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: op(hostclaim.KindLanding, provision.LandBuilding)}
		}, nil, ""},
		{"placing", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: hostclaim.Op{Kind: hostclaim.KindPlacing, ID: "op"}}
		}, nil, ""},
		{"relocating", func(f *vwFixture) *hostclaim.Claim {
			return &hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: hostclaim.Op{Kind: "relocating", ID: "op"}}
		}, nil, ""},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f := newVwFixture(t)
			if r.rec != nil {
				r.rec(f)
			}
			obs := vwObs(r.claim(f))
			v, err := f.view("us")(t.Context(), obs)
			if r.want == "" {
				if err == nil || !errors.Is(err, park.ErrUnsafe) {
					t.Fatalf("view %+v, %v; want a refusal", v, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if v.AuthoritativeRegion != r.want || v.Region != "us" || v.ClaimETag != obs.ETag {
				t.Fatalf("view %+v; want %s authoritative, seen from us", v, r.want)
			}
			if v.MarkerKnown || f.lists != 0 {
				t.Fatalf("a non-authoritative region read the marker (%d listings)", f.lists)
			}
			if obs.Claim.Holder != nil && v.GenerationOf == nil {
				t.Fatal("no classifier for the holder's location")
			}
		})
	}
}

// TestMoveParkViewReadsTheMarkerByVersion: in the authoritative region the
// view reads generation.json by the version the listing names and pins the
// snapshot it names (the installed root); absent is the origin; a marker of
// another incarnation refuses.
func TestMoveParkViewReadsTheMarkerByVersion(t *testing.T) {
	serving := func(f *vwFixture) hostclaim.Observed {
		return vwObs(&hostclaim.Claim{Holder: f.holder("cur", "cur@uk"), Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: "uk-box"}})
	}
	t.Run("present", func(t *testing.T) {
		f := newVwFixture(t)
		mv, snap := f.marker(t, "cur", f.inc)
		v, err := f.view("uk")(t.Context(), serving(f))
		if err != nil {
			t.Fatal(err)
		}
		root := park.Ref{Key: f.location + "/g-cur/0009/0000000000000001-0000000000000005.ltx", VersionID: snap}
		if !v.MarkerKnown || v.MarkerGeneration != "cur" || v.Marker != (park.Ref{Key: f.location + "/generation.json", VersionID: mv}) || !v.Pinned[root] || len(v.Pinned) != 1 {
			t.Fatalf("view %+v", v)
		}
		if g, ok := v.GenerationOf(root); !ok || g != "cur" {
			t.Fatalf("the root classifies as %q %v", g, ok)
		}
	})
	t.Run("absent is the origin", func(t *testing.T) {
		f := newVwFixture(t)
		v, err := f.view("uk")(t.Context(), serving(f))
		if err != nil || !v.MarkerKnown || v.MarkerGeneration != "" || v.Marker != (park.Ref{}) || len(v.Pinned) != 0 {
			t.Fatalf("view %+v, %v", v, err)
		}
	})
	t.Run("another incarnation's marker", func(t *testing.T) {
		f := newVwFixture(t)
		f.marker(t, "cur", strings.Repeat("e", 64))
		if v, err := f.view("uk")(t.Context(), serving(f)); !errors.Is(err, park.ErrUnsafe) {
			t.Fatalf("view %+v, %v", v, err)
		}
	})
	t.Run("a deleted marker", func(t *testing.T) {
		f := newVwFixture(t)
		f.marker(t, "cur", f.inc)
		f.bucket.BareDelete("data", f.location+"/generation.json")
		if v, err := f.view("uk")(t.Context(), serving(f)); !errors.Is(err, park.ErrUnsafe) {
			t.Fatalf("view %+v, %v", v, err)
		}
	})
}

// TestMovesLeaseSetCoversTheScope (M6): the scope's own lock, for the four
// scope shapes moves parks, in this box's own bucket only; acquired through
// the real AggregateLeases it takes exactly that lock.
func TestMovesLeaseSetCoversTheScope(t *testing.T) {
	inc := strings.Repeat("a", 64)
	set := movesLeaseSet("data-ie")
	for _, scope := range []string{"instances/" + vwHost, "instances/" + vwHost + "/" + inc, "moves/" + vwHost, "moves/" + vwHost + "/" + vwMove} {
		names, err := set(t.Context(), "data-ie", scope)
		if err != nil || len(names) != 1 || names[0] != scope {
			t.Fatalf("%s: %v %v", scope, names, err)
		}
		leases := &fakeParkLeases{}
		held, err := hostbox.AggregateLeases{Leases: leases, Resolve: set}.Acquire(t.Context(), "data-ie", scope)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		if got := leases.holding(); len(got) != 1 || got[0] != "data-ie/"+scope {
			t.Fatalf("%s holds %v", scope, got)
		}
		held.Close()
	}
	if _, err := set(t.Context(), "data-uk", "instances/"+vwHost); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("another bucket: %v", err)
	}
	for _, scope := range []string{"", "instances", "instances/" + vwHost + "/g-cur", "instances/" + vwHost + "/" + strings.ToUpper(inc), "moves/" + vwHost + "/x/y",
		"moves/" + vwHost + "/not an op", "parked/" + vwHost, "instances/../" + vwHost} {
		if names, err := set(t.Context(), "data-ie", scope); !errors.Is(err, park.ErrUnsafe) {
			t.Fatalf("%q answered %v %v", scope, names, err)
		}
	}
}

// fakePlan12 stands in for claim Plan 12's pieces in the arming tests.
type fakePlan12 struct{ runs, locals int }

func (p *fakePlan12) RunHeld(ctx context.Context, e park.Engine, w park.Work, held park.HeldLease) error {
	p.runs++
	return testRunHeld(ctx, e, w, held)
}
func (p *fakePlan12) AuthorizeLocal(context.Context, *hostclaim.Claim, hostclaim.Obligation) error {
	p.locals++
	return nil
}

// TestArmMovesPassRefusesAMismatchedBucketOrRegion (M17): the arms take the
// claim's engine only when its bucket and region are this box's own, and
// only with claim Plan 12's pieces; any refusal sets none of the hooks.
func TestArmMovesPassRefusesAMismatchedBucketOrRegion(t *testing.T) {
	view := func(context.Context, hostclaim.Observed) (park.View, error) { return park.View{}, nil }
	auth := func(context.Context, hostclaim.Observed, hostclaim.Obligation) error { return nil }
	locals := 0
	providers := func(bucket, region string) ClaimProviders {
		return ClaimProviders{moveParks: &claimMoveParks{
			local: func(context.Context, *hostclaim.Claim, hostclaim.Obligation) error {
				locals++
				return nil
			},
			engine: park.Engine{Bucket: bucket, Region: region, Leases: &fakeParkLeases{}, View: view, Authorize: auth},
			leases: movesLeaseSet(bucket), check: func(context.Context) error { return nil }}}
	}
	plan12 := &fakePlan12{}
	ok := func() (movesClaimPlan12, error) { return plan12, nil }
	unarmed := func(t *testing.T, c moveCfg) {
		t.Helper()
		if c.ParkLeases != nil || c.ParkView != nil || c.ParkAuthorize != nil || c.ParkRunHeld != nil || c.ParkLocalAuthorize != nil {
			t.Fatal("a refused arming set a hook")
		}
	}
	for name, p := range map[string]ClaimProviders{"another bucket": providers("data-uk", "ie"), "another region": providers("data-ie", "uk")} {
		t.Run(name, func(t *testing.T) {
			c := moveCfg{OwnBucket: "data-ie", Region: "ie"}
			if err := armMovesParks(t.Context(), &c, p, ok); !errors.Is(err, hostbox.ErrChanged) {
				t.Fatalf("armed: %v", err)
			}
			unarmed(t, c)
		})
	}
	t.Run("no MoveParks", func(t *testing.T) {
		c := moveCfg{OwnBucket: "data-ie", Region: "ie"}
		if err := armMovesParks(t.Context(), &c, ClaimProviders{}, ok); !errors.Is(err, hostwrite.ErrUnavailable) {
			t.Fatalf("armed: %v", err)
		}
		unarmed(t, c)
	})
	t.Run("without claim Plan 12", func(t *testing.T) {
		c := moveCfg{OwnBucket: "data-ie", Region: "ie"}
		err := armMovesParks(t.Context(), &c, providers("data-ie", "ie"), movesPlan12Parks)
		var dep *ClaimDependencyError
		if !errors.As(err, &dep) {
			t.Fatalf("armed: %v", err)
		}
		for _, piece := range []string{"RunHeld", "lease-set contract", "local authorizer"} {
			if !strings.Contains(err.Error(), piece) || !strings.Contains(err.Error(), "claim Plan 12") {
				t.Fatalf("the refusal does not name %s: %v", piece, err)
			}
		}
		unarmed(t, c)
	})
	t.Run("this box's own engine", func(t *testing.T) {
		c := moveCfg{OwnBucket: "data-ie", Region: "ie"}
		if err := armMovesParks(t.Context(), &c, providers("data-ie", "ie"), ok); err != nil {
			t.Fatal(err)
		}
		if c.ParkLeases == nil || c.ParkView == nil || c.ParkAuthorize == nil || c.ParkRunHeld == nil || c.ParkLocalAuthorize == nil {
			t.Fatalf("hooks unset: %+v", c)
		}
		if err := c.ParkLocalAuthorize(t.Context(), nil, hostclaim.Obligation{}); err != nil || locals != 1 || plan12.locals != 0 {
			t.Fatal("the local authorizer is not claim Plan 12's")
		}
	})
}

// TestMovesParksRefuseUntilClaimPlan12: the registered view and lease set
// refuse by name while claim Plan 12 is missing, so the claim's regional
// worker queues and runs nothing through them; Task 5's evidence is
// registered as it is, reachable as the sweep verifier.
func TestMovesParksRefuseUntilClaimPlan12(t *testing.T) {
	f := newVwFixture(t)
	evidence := movesRetirementEvidence{Records: f.records(), Now: time.Now}
	src, err := newMovesParkSources(f.records(), f.bucket, "data", fixedRegion("ie"), evidence, movesPlan12Parks)
	if err != nil {
		t.Fatal(err)
	}
	obs := vwObs(&hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: "box"}})
	var dep *ClaimDependencyError
	if _, err := src.View(t.Context(), obs); !errors.As(err, &dep) || !strings.Contains(err.Error(), "claim Plan 12") {
		t.Fatalf("the view answered without claim Plan 12: %v", err)
	}
	if _, err := src.Leases(t.Context(), "data", "instances/"+vwHost); !errors.As(err, &dep) || !strings.Contains(err.Error(), "claim Plan 12") {
		t.Fatalf("the lease set answered without claim Plan 12: %v", err)
	}
	if f.reads != 0 || f.lists != 0 {
		t.Fatal("a refused view read the record or the bucket")
	}
	if _, ok := src.Evidence.(park.MoveSweepVerifier); !ok {
		t.Fatal("the registered evidence is not the sweep verifier")
	}
	// With claim Plan 12 the same sources answer.
	src, err = newMovesParkSources(f.records(), f.bucket, "data", fixedRegion("ie"), evidence, func() (movesClaimPlan12, error) { return &fakePlan12{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if v, err := src.View(t.Context(), obs); err != nil || v.AuthoritativeRegion != "ie" {
		t.Fatalf("view %+v, %v", v, err)
	}
	if names, err := src.Leases(t.Context(), "data", "instances/"+vwHost); err != nil || len(names) != 1 {
		t.Fatalf("leases %v, %v", names, err)
	}
	// Registration is the claim's one-shot slot.
	claimMoveSources.Lock()
	oldSource, oldParks := claimMoveSources.Source, claimMoveSources.Parks
	claimMoveSources.Source, claimMoveSources.Parks = nil, nil
	claimMoveSources.Unlock()
	t.Cleanup(func() {
		claimMoveSources.Lock()
		claimMoveSources.Source, claimMoveSources.Parks = oldSource, oldParks
		claimMoveSources.Unlock()
	})
	if err := registerMovesParks(src); err != nil {
		t.Fatal(err)
	}
	if p := claimMoveSources.Parks; p == nil || p.View == nil || p.Evidence == nil {
		t.Fatalf("registered %+v", p)
	}
	if err := registerMovesParks(src); !errors.Is(err, hostwrite.ErrUnavailable) {
		t.Fatalf("a second registration: %v", err)
	}
}

// testRunHeld is the agreed shape of claim Plan 12's Engine.RunHeld (M5):
// the chore runs under the lease the caller holds, which must be the
// scope's own lock (the lease set, M6); it is neither acquired again, nor
// released, nor closed by the run.
func testRunHeld(ctx context.Context, e park.Engine, w park.Work, held park.HeldLease) error {
	if held == nil {
		return park.ErrUnsafe
	}
	e.Leases = borrowedLeases{held}
	return e.Run(ctx, w)
}

type borrowedLeases struct{ held park.HeldLease }

func (b borrowedLeases) Acquire(_ context.Context, bucket, scope string) (park.HeldLease, error) {
	if f, ok := b.held.(*fakeHeldLease); ok && f.key != bucket+"/"+scope {
		return nil, errors.New("the held lease is " + f.key + ", not " + bucket + "/" + scope)
	}
	return borrowedLease{b.held}, nil
}

type borrowedLease struct{ park.HeldLease }

func (borrowedLease) Release(context.Context) error { return nil }
func (borrowedLease) Close()                        {}

// TestCommittedLaneViewNamesTheTargetWithItsMarker (the Task 3 carry): after
// the commit the target's lane park runs under the real view, which names
// the target's region authoritative and supplies the marker the target's
// probe published, read by its exact version; the lane is parked.
func TestCommittedLaneViewNamesTheTargetWithItsMarker(t *testing.T) {
	h := newCloseHarness(t)
	ctx := context.Background()
	location := strings.TrimSuffix(h.claim(t).Holder.Location, "/") // the cut's holder, at the bare location
	body, err := json.Marshal(map[string]any{"op": p1ID, "incarnation": h.inc, "host": p1Host, "box": "uk-box", "installed_at": h.clock.Now(),
		"manifest_sha256": "x", "snapshot_txid": 1})
	if err != nil {
		t.Fatal(err)
	}
	markerVersion, err := h.vs.PutIfAbsent(ctx, "data-uk", location+"/generation.json", body)
	if err != nil {
		t.Fatal(err)
	}
	real := movesParkView(MovesRecordsFrom(h.s), h.vs, "data-uk", "uk")
	var committed []park.View
	h.parkView = func(ctx context.Context, obs hostclaim.Observed) (park.View, error) {
		v, err := real(ctx, obs)
		if err == nil && obs.Claim.Op.Kind == hostclaim.KindLanding && obs.Claim.Op.Phase == hostclaim.PhaseCommitted {
			committed = append(committed, v)
		}
		return v, err
	}
	h.land(t)
	h.committedAndOpen(t)
	if len(committed) == 0 {
		t.Fatal("the committed lane park never asked the view")
	}
	for _, v := range committed {
		if v.Region != "uk" || v.AuthoritativeRegion != "uk" || !v.MarkerKnown || v.MarkerGeneration != p1ID ||
			v.Marker != (park.Ref{Key: location + "/generation.json", VersionID: markerVersion}) {
			t.Fatalf("the committed view %+v; want uk authoritative with the marker at %s", v, markerVersion)
		}
	}
	lane := moves.ScopeLocation(p1Host, p1ID) + "/"
	for k := range h.f.buckets["data-uk"] {
		if strings.HasPrefix(k, lane) {
			t.Fatalf("the lane still holds %s after the committed park", k)
		}
	}
}

// TestRegisterProductionMovesParksNeedsBothSwitches (ruling H1): with either
// switch off the agent registers nothing. With both on it registers without
// CARLOS_REGION: the view's region is the claim's verified roster row's
// (fix round 1, region source), resolved when the view is first asked.
func TestRegisterProductionMovesParksNeedsBothSwitches(t *testing.T) {
	claimMoveSources.Lock()
	oldSource, oldParks := claimMoveSources.Source, claimMoveSources.Parks
	claimMoveSources.Source, claimMoveSources.Parks = nil, nil
	claimMoveSources.Unlock()
	t.Cleanup(func() {
		claimMoveSources.Lock()
		claimMoveSources.Source, claimMoveSources.Parks = oldSource, oldParks
		claimMoveSources.Unlock()
	})
	env := func(vals map[string]string) func(string) string { return func(k string) string { return vals[k] } }
	hib := activator.Config{Bucket: "data-ie", Region: "eu-west-1"}
	store := release.NewDirStore(t.TempDir())
	asked := 0
	roster := func(context.Context) (string, error) { asked++; return "ie", nil }
	for name, vals := range map[string]map[string]string{
		"claims off": {moves.SwitchEnv: "on"},
		"moves off":  {"CARLOS_HOST_CLAIM": "1", moves.SwitchEnv: "off"},
	} {
		if err := registerProductionMovesParks(t.Context(), env(vals), store, hib, roster, newMovesRefusals("ie-box", nil, t.Logf, time.Now)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if claimMoveSources.Parks != nil {
			t.Fatalf("%s: registered", name)
		}
	}
	if err := registerProductionMovesParks(t.Context(), env(map[string]string{"CARLOS_HOST_CLAIM": "1", moves.SwitchEnv: "on"}), store, hib, roster, newMovesRefusals("ie-box", nil, t.Logf, time.Now)); err != nil {
		t.Fatalf("both switches on, no CARLOS_REGION: %v", err)
	}
	if claimMoveSources.Parks == nil || asked != 0 {
		t.Fatalf("registered %v, roster asked %d times at registration", claimMoveSources.Parks != nil, asked)
	}
}

// TestHomeBoxArms (fix round 1, region source; home-region parks, part 1):
// a home box, whose placement code is "", is seen from park.HomeRegion and
// its arms take an engine whose region is park.HomeRegion. An engine region
// of "" (unset) never arms, and neither does a box whose code is no
// placement, even when the engine's region spells the same string.
func TestHomeBoxArms(t *testing.T) {
	f := newVwFixture(t)
	f.rec.Region = ""
	view := movesParkViewAt(f.records(), f.bucket, "data", fixedRegion(park.HomeRegion))
	obs := vwObs(&hostclaim.Claim{Holder: f.holder(""), Op: hostclaim.Op{Kind: hostclaim.KindMoving, ID: vwMove, Phase: hostclaim.PhaseMoving, Exec: "box"}})
	f.rec.Move = &provision.MoveState{ID: vwMove, Incarnation: f.inc, From: "", To: "uk", State: provision.MoveCutting}
	v, err := view(t.Context(), obs)
	if err != nil || v.Region != park.HomeRegion || v.AuthoritativeRegion != park.HomeRegion || !v.MarkerKnown {
		t.Fatalf("the home view %+v, %v", v, err)
	}
	auth := func(context.Context, hostclaim.Observed, hostclaim.Obligation) error { return nil }
	arm := func(engineRegion, placement string) (moveCfg, error) {
		providers := ClaimProviders{moveParks: &claimMoveParks{
			local:  func(context.Context, *hostclaim.Claim, hostclaim.Obligation) error { return nil },
			engine: park.Engine{Bucket: "data-home", Region: engineRegion, Leases: &fakeParkLeases{}, View: view, Authorize: auth},
			leases: movesLeaseSet("data-home"), check: func(context.Context) error { return nil }}}
		c := moveCfg{OwnBucket: "data-home", Region: placement}
		err := armMovesParks(t.Context(), &c, providers, func() (movesClaimPlan12, error) { return &fakePlan12{}, nil })
		return c, err
	}
	c, err := arm(park.HomeRegion, "")
	if err != nil {
		t.Fatalf("a home box did not arm: %v", err)
	}
	if !parkHooksArmed(c) {
		t.Fatal("hooks unset")
	}
	if c, err := arm("uk", "uk"); err != nil || !parkHooksArmed(c) {
		t.Fatalf("a named box did not arm: %v", err)
	}
	for _, tc := range [][2]string{{"", ""}, {"ie", ""}, {"home", ""}, {park.HomeRegion, "home"}, {park.HomeRegion, park.HomeRegion}, {"IE", "IE"}, {"", "uk"}} {
		if c, err := arm(tc[0], tc[1]); !errors.Is(err, hostbox.ErrChanged) || parkHooksArmed(c) {
			t.Fatalf("engine in %q, placement %q: armed (%v)", tc[0], tc[1], err)
		}
	}
	if provision.ValidRegion(movesNoLiveRegion) || movesNoLiveRegion == park.HomeRegion {
		t.Fatalf("the no-live sentinel %q can be a box's region", movesNoLiveRegion)
	}
}

// TestParkViewRegionIsTheRosters (fix round 1, region source): the view
// asks the roster resolver once, caches a success, and a failure refuses
// that call and asks again on the next.
func TestParkViewRegionIsTheRosters(t *testing.T) {
	f := newVwFixture(t)
	calls, fail := 0, true
	resolve := cachedRegion(func(context.Context) (string, error) {
		calls++
		if fail {
			return "", hostbox.ErrChanged
		}
		return "uk", nil
	})
	view := movesParkViewAt(f.records(), f.bucket, "data", resolve)
	obs := vwObs(&hostclaim.Claim{Holder: f.holder("cur", "cur@ie"), Op: hostclaim.Op{Kind: hostclaim.KindServing, Exec: "box"}})
	if _, err := view(t.Context(), obs); !errors.Is(err, hostbox.ErrChanged) {
		t.Fatalf("a roster failure: %v", err)
	}
	fail = false
	for i := 0; i < 3; i++ {
		if v, err := view(t.Context(), obs); err != nil || v.Region != "uk" {
			t.Fatalf("view %+v, %v", v, err)
		}
	}
	if calls != 2 {
		t.Fatalf("the roster was asked %d times, want 2", calls)
	}
}

// TestLandingResidueParkUnderItsOwnLease (M5): the landing takes its lease on
// the location at checking and holds it through published (spec §7.6). Over
// the real AggregateLeases and the moves lease set, the residue park's
// scope resolves to that same lock, so Engine.Run would wait on the landing
// itself; claim Plan 12's RunHeld runs the chores under the held lease and
// the landing goes on to restored.
func TestLandingResidueParkUnderItsOwnLease(t *testing.T) {
	location := "data-uk/" + cutRoot
	t.Run("under RunHeld", func(t *testing.T) {
		h := newLandingHarness(t)
		h.flip(t)
		keys := h.residue(t)
		h.parkLeases = hostbox.AggregateLeases{Leases: h.leases, Resolve: movesLeaseSet("data-uk")}
		runs := 0
		h.runHeld = func(ctx context.Context, e park.Engine, w park.Work, held park.HeldLease) error {
			runs++
			if got := h.leases.holding(); len(got) != 1 || got[0] != location {
				t.Errorf("a residue park ran while the landing held %v, want %s", got, location)
			}
			return testRunHeld(ctx, e, w, held)
		}
		h.land(t)
		h.installed(t)
		if runs == 0 {
			t.Fatal("no residue park ran")
		}
		for _, k := range keys {
			if _, ok := h.f.buckets["data-uk"][k]; ok && !strings.HasSuffix(k, "/generation.json") {
				t.Fatalf("%s is still at the location", k)
			}
		}
	})
	t.Run("Engine.Run waits on the landing's own lease", func(t *testing.T) {
		h := newLandingHarness(t)
		h.flip(t)
		keys := h.residue(t)
		h.parkLeases = hostbox.AggregateLeases{Leases: h.leases, Resolve: movesLeaseSet("data-uk")}
		h.runHeld = func(ctx context.Context, e park.Engine, w park.Work, _ park.HeldLease) error { return e.Run(ctx, w) }
		for i := 0; i < 3; i++ {
			h.land(t)
		}
		if m := h.read(t, p1Host).Move; m.LandingPhase != provision.LandParking {
			t.Fatalf("the landing went past parking without RunHeld: %+v", m)
		}
		if got := h.leases.holding(); len(got) != 1 || got[0] != location {
			t.Fatalf("the landing holds %v", got)
		}
		for _, k := range keys {
			if _, ok := h.f.buckets["data-uk"][k]; !ok {
				t.Fatalf("%s was parked under a lease nobody held", k)
			}
		}
	})
}

// TestNoArmRunsWithoutTheThreeParkHooks (M17): every moves arm requires the
// claim's park leases, view and authorizer, the landing (and the recovery's
// install) claim Plan 12's RunHeld too, the finalization its local
// authorizer; production's own wiring sets none of them.
func TestNoArmRunsWithoutTheThreeParkHooks(t *testing.T) {
	three := map[string]func(*moveCfg){
		"no park leases":     func(c *moveCfg) { c.ParkLeases = nil },
		"no park view":       func(c *moveCfg) { c.ParkView = nil },
		"no park authorizer": func(c *moveCfg) { c.ParkAuthorize = nil },
	}
	runHeld := func(c *moveCfg) { c.ParkRunHeld = nil }
	local := func(c *moveCfg) { c.ParkLocalAuthorize = nil }
	arms := []struct {
		name  string
		cfg   func(t *testing.T) moveCfg
		armed func(moveCfg) bool
		extra map[string]func(*moveCfg)
	}{
		{"landing", func(t *testing.T) moveCfg { return newLandingHarness(t).lcfg }, landingArmed, map[string]func(*moveCfg){"no claim Plan 12 RunHeld": runHeld}},
		{"rollback target", func(t *testing.T) moveCfg { h := newRollbackHarness(t); return h.rollbackCfg(t) }, rollbackTargetArmed, nil},
		{"lane park (revert, abort, committed)", func(t *testing.T) moveCfg { return newRevertHarness(t).laneCfg() }, revertLaneArmed, nil},
		{"recovery", func(t *testing.T) moveCfg { h := newRecoverHarness(t, true); return h.sourceCfg(t) }, recoverySourceArmed, map[string]func(*moveCfg){"no claim Plan 12 RunHeld": runHeld}},
		{"source finalization", func(t *testing.T) moveCfg { return newFinalHarness(t).cfg }, sourceFinalArmed, map[string]func(*moveCfg){"no claim Plan 12 local authorizer": local}},
	}
	for _, a := range arms {
		t.Run(a.name, func(t *testing.T) {
			c := a.cfg(t)
			if !a.armed(c) {
				t.Fatal("fixture: the arm is not armed with every hook")
			}
			for name, unarm := range three {
				u := c
				unarm(&u)
				if a.armed(u) {
					t.Fatalf("%s: armed", name)
				}
			}
			for name, unarm := range a.extra {
				u := c
				unarm(&u)
				if a.armed(u) {
					t.Fatalf("%s: armed", name)
				}
			}
		})
	}
}
