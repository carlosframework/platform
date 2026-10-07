package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const (
	hsHost  = "held.example.com"
	hsOp    = "mv_abcdefghijklmnopqrstuvwxyz"
	hsOther = "mv_bcdefghijklmnopqrstuvwxyza"
	hsBox   = "uk-box"
)

// hsClaim writes host's claim: held by bab/titogo, op as given.
func hsClaim(t *testing.T, s release.Store, op hostclaim.Op) {
	t.Helper()
	created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	inc, err := hostclaim.Incarnation("bab", "titogo", hsHost, created)
	if err != nil {
		t.Fatal(err)
	}
	_, err = hostclaim.Update(context.Background(), s, hostclaim.Observed{Host: hsHost, Absent: true}, func(c *hostclaim.Claim) error {
		c.Holder = &hostclaim.Holder{Family: "instance", Key: provision.RecordKey("bab", "titogo", hsHost), Account: "bab", App: "titogo",
			Incarnation: inc, CreatedAt: created, Location: "instances/" + hsHost + "/" + inc, Stamp: 1}
		c.Op = op
		c.Touched = hostclaim.Touched{Complete: true, Regions: []string{"ie"}, Boxes: []string{"ie-box"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func movingOp() hostclaim.Op {
	return hostclaim.Op{Kind: hostclaim.KindMoving, ID: hsOp, Exec: "ie-box", Participants: []string{"ie-box", hsBox},
		Intent: map[string]string{"to": "uk", "source": "ie-box", "target": hsBox}}
}

func hsReport(t *testing.T, s release.Store, op, rel string) {
	t.Helper()
	raw, err := json.Marshal(moves.SourceReport{V: 1, Box: "ie-box", MoveID: op, At: time.Now(), Release: rel})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), moves.SourceReportKey(moves.ReportPrefix("bab", "titogo", hsHost, op)), raw, ""); err != nil {
		t.Fatal(err)
	}
}

// hsReportFor is hsReport under another app of the same account.
func hsReportFor(t *testing.T, s release.Store, app, op, rel string) {
	t.Helper()
	raw, err := json.Marshal(moves.SourceReport{V: 1, Box: "ie-box", MoveID: op, At: time.Now(), Release: rel})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), moves.SourceReportKey(moves.ReportPrefix("bab", app, hsHost, op)), raw, ""); err != nil {
		t.Fatal(err)
	}
}

func hsRequest() release.HeldStageRequest {
	return release.HeldStageRequest{Account: "bab", App: "titogo", Host: hsHost, Version: "v7", Op: hsOp, Box: hsBox}
}

// TestHeldStageAuthority covers each refused field of heldStageAuthority:
// the request's op, box and version, the registry row (absent is accepted,
// held by another op or naming another app is not), the claim (absent,
// another op, a kind that is not moving or landing, another target,
// another holder), and the source's report (absent, empty, another
// release).
func TestHeldStageAuthority(t *testing.T) {
	type fixture struct {
		reg *registry.Registry
		s   release.Store
	}
	good := func(t *testing.T) fixture {
		s := release.NewDirStore(t.TempDir())
		hsClaim(t, s, movingOp())
		hsReport(t, s, hsOp, "v7")
		return fixture{testRegistry(t), s}
	}
	t.Run("a malformed op is refused before any bucket read", func(t *testing.T) {
		f := good(t)
		cs := &hsCountingStore{Store: f.s}
		req := hsRequest()
		req.Op = "../" + hsOp
		if err := heldStageAuthority(f.reg, cs, hsBox, t.TempDir())(req, nil); !errors.Is(err, release.ErrStaleHeldStage) {
			t.Fatalf("authorize: %v, want ErrStaleHeldStage", err)
		}
		if cs.n != 0 {
			t.Fatalf("a malformed op reached the bucket (%d calls)", cs.n)
		}
	})
	t.Run("absent row, moving claim, matching report", func(t *testing.T) {
		f := good(t)
		if err := heldStageAuthority(f.reg, f.s, hsBox, t.TempDir())(hsRequest(), nil); err != nil {
			t.Fatalf("authorize: %v", err)
		}
	})
	t.Run("a row held by the op, and a landing claim", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		op := movingOp()
		op.Kind = hostclaim.KindLanding
		hsClaim(t, s, op)
		hsReport(t, s, hsOp, "v7")
		reg := testRegistry(t)
		if err := reg.Upsert(registry.Route{Host: hsHost, Kind: "instance", App: "titogo", Account: "bab", Status: "landing", HoldOp: hsOp}); err != nil {
			t.Fatal(err)
		}
		if err := heldStageAuthority(reg, s, hsBox, t.TempDir())(hsRequest(), nil); err != nil {
			t.Fatalf("authorize: %v", err)
		}
	})

	for name, tc := range map[string]struct {
		box   string
		setup func(*testing.T, fixture, *release.HeldStageRequest)
	}{
		"malformed op": {hsBox, func(_ *testing.T, _ fixture, r *release.HeldStageRequest) { r.Op = "../x" }},
		"another box":  {hsBox, func(_ *testing.T, _ fixture, r *release.HeldStageRequest) { r.Box = "ie-box" }},
		"the claim's target, not this box": {hsBox, func(t *testing.T, f fixture, r *release.HeldStageRequest) {
			r.Box = "fr-box"
			rewriteClaim(t, f.s, func(op *hostclaim.Op) { op.Intent["target"] = "fr-box" })
		}},
		"claim held by another app": {hsBox, func(t *testing.T, f fixture, r *release.HeldStageRequest) {
			r.App = "other"
			hsReportFor(t, f.s, "other", hsOp, "v7")
		}},
		"this box is unnamed":   {"", func(*testing.T, fixture, *release.HeldStageRequest) {}},
		"another version":       {hsBox, func(_ *testing.T, _ fixture, r *release.HeldStageRequest) { r.Version = "v8" }},
		"another account":       {hsBox, func(_ *testing.T, _ fixture, r *release.HeldStageRequest) { r.Account = "xyz" }},
		"another app":           {hsBox, func(_ *testing.T, _ fixture, r *release.HeldStageRequest) { r.App = "other" }},
		"an op the claim drops": {hsBox, func(_ *testing.T, _ fixture, r *release.HeldStageRequest) { r.Op = hsOther }},
		"row held by another op": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			if err := f.reg.Upsert(registry.Route{Host: hsHost, Kind: "instance", App: "titogo", Account: "bab", Status: "landing", HoldOp: hsOther}); err != nil {
				t.Fatal(err)
			}
		}},
		"row not held": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			if err := f.reg.Upsert(registry.Route{Host: hsHost, Kind: "instance", App: "titogo", Account: "bab", Status: "ready"}); err != nil {
				t.Fatal(err)
			}
		}},
		"row of another app": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			if err := f.reg.Upsert(registry.Route{Host: hsHost, Kind: "instance", App: "other", Account: "bab", Status: "landing", HoldOp: hsOp}); err != nil {
				t.Fatal(err)
			}
		}},
		"no claim": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			if err := f.s.Delete(context.Background(), "control/hosts/"+hsHost+".json"); err != nil {
				t.Fatal(err)
			}
		}},
		"claim names another op": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			rewriteClaim(t, f.s, func(op *hostclaim.Op) { op.ID = hsOther })
		}},
		"claim is deleting": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			rewriteClaim(t, f.s, func(op *hostclaim.Op) { op.Kind = hostclaim.KindDeleting })
		}},
		"claim targets another box": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			rewriteClaim(t, f.s, func(op *hostclaim.Op) { op.Intent["target"] = "fr-box" })
		}},
		"no source report": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			if err := f.s.Delete(context.Background(), moves.SourceReportKey(moves.ReportPrefix("bab", "titogo", hsHost, hsOp))); err != nil {
				t.Fatal(err)
			}
		}},
		"report without a release": {hsBox, func(t *testing.T, f fixture, _ *release.HeldStageRequest) {
			if err := f.s.Delete(context.Background(), moves.SourceReportKey(moves.ReportPrefix("bab", "titogo", hsHost, hsOp))); err != nil {
				t.Fatal(err)
			}
			hsReport(t, f.s, hsOp, "")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := good(t)
			req := hsRequest()
			tc.setup(t, f, &req)
			if err := heldStageAuthority(f.reg, f.s, tc.box, t.TempDir())(req, nil); !errors.Is(err, release.ErrStaleHeldStage) {
				t.Fatalf("authorize: %v, want ErrStaleHeldStage", err)
			}
		})
	}
}

// rewriteClaim CASes the host's claim with its op changed by edit.
func rewriteClaim(t *testing.T, s release.Store, edit func(*hostclaim.Op)) {
	t.Helper()
	obs, err := hostclaim.Read(context.Background(), s, hsHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hostclaim.Update(context.Background(), s, obs, func(c *hostclaim.Claim) error { edit(&c.Op); return nil }); err != nil {
		t.Fatal(err)
	}
}

// hsCountingStore counts every call that reaches the store.
type hsCountingStore struct {
	release.Store
	mu sync.Mutex
	n  int
}

func (c *hsCountingStore) bump() { c.mu.Lock(); c.n++; c.mu.Unlock() }
func (c *hsCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.bump()
	return c.Store.Get(ctx, key)
}
func (c *hsCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.bump()
	return c.Store.List(ctx, prefix)
}
func (c *hsCountingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.bump()
	return c.Store.Put(ctx, key, body, ifMatch)
}

// TestHeldStagePassIsANoOpWithoutRequests is the switch-off guarantee for
// `carlos adopt`: with no held-stage request on the box (none exist while
// CARLOS_MOVES_PHASE1 is off, since only a move's target writes one) the
// pass reads nothing from the bucket and creates nothing on disk.
func TestHeldStagePassIsANoOpWithoutRequests(t *testing.T) {
	dd, opt := t.TempDir(), t.TempDir()
	s := &hsCountingStore{Store: release.NewDirStore(t.TempDir())}
	heldStagePass(context.Background(), dd, opt, testRegistry(t), s, hsBox)
	if s.n != 0 {
		t.Fatalf("the pass made %d store calls", s.n)
	}
	for _, dir := range []string{dd, opt} {
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Fatalf("%s gained %v", dir, ents)
		}
	}
}

// TestHeldStagePassServesAnAuthorizedRequest: end to end through the real
// authority, a request for this box's move stages the source's release.
func TestHeldStagePassServesAnAuthorizedRequest(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	hsClaim(t, s, movingOp())
	hsReport(t, s, hsOp, "v7")
	m := release.Manifest{App: "titogo", Version: "v7", Kind: "binary", Artifacts: map[string]release.Artifact{runtime.GOOS + "-" + runtime.GOARCH: {}}}
	if err := release.Ship(ctx, s, "bab", m, map[string][]byte{runtime.GOOS + "-" + runtime.GOARCH: []byte("pinned")}); err != nil {
		t.Fatal(err)
	}
	dd, opt := t.TempDir(), t.TempDir()
	reqDir := release.HeldStageDir(dd)
	if err := os.MkdirAll(reqDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(hsRequest())
	if err := os.WriteFile(filepath.Join(reqDir, hsHost+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// A stale sibling: its op is not the claim's.
	stale := hsRequest()
	stale.Host, stale.Op = "other.example.com", hsOther
	raw, _ = json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(reqDir, stale.Host+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	heldStagePass(ctx, dd, opt, testRegistry(t), s, hsBox)
	if got, err := release.LiveVersion(opt, hsHost); err != nil || got != "v7" {
		t.Fatalf("LiveVersion = %q, %v", got, err)
	}
	if got, _ := release.LiveVersion(opt, stale.Host); got != "" {
		t.Fatalf("the stale request was served: %q", got)
	}
	if ents, _ := os.ReadDir(reqDir); len(ents) != 0 {
		names := []string{}
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("requests left behind: %s", strings.Join(names, ", "))
	}
}

// shipV7 ships bab/titogo v7 for this platform.
func shipV7(t *testing.T, s release.Store) {
	t.Helper()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	m := release.Manifest{App: "titogo", Version: "v7", Kind: "binary", Artifacts: map[string]release.Artifact{plat: {}}}
	if err := release.Ship(context.Background(), s, "bab", m, map[string][]byte{plat: []byte("pinned")}); err != nil {
		t.Fatal(err)
	}
}

// TestHeldPublicationIsGuardedByTheAuthority: the authority that admitted a
// request before staging is re-run around the publication. If the claim
// moved to another op, or the registry hold was released, while the release
// was staging, publication returns ErrStaleHeldStage and live/<host> is
// never written. Unchanged, the publication happens inside the guard.
func TestHeldPublicationIsGuardedByTheAuthority(t *testing.T) {
	heldRow := registry.Route{Host: hsHost, Kind: "instance", App: "titogo", Account: "bab", Status: "landing", HoldOp: hsOp}
	for name, tc := range map[string]struct {
		row    bool
		during func(*testing.T, *registry.Registry, release.Store)
		stale  bool
	}{
		"unchanged, no row yet": {false, func(*testing.T, *registry.Registry, release.Store) {}, false},
		"unchanged, held row":   {true, func(*testing.T, *registry.Registry, release.Store) {}, false},
		"the claim moves to another op": {false, func(t *testing.T, _ *registry.Registry, s release.Store) {
			rewriteClaim(t, s, func(op *hostclaim.Op) { op.ID = hsOther })
		}, true},
		"the claim leaves the move": {true, func(t *testing.T, _ *registry.Registry, s release.Store) {
			rewriteClaim(t, s, func(op *hostclaim.Op) { op.Kind = hostclaim.KindDeleting })
		}, true},
		"the hold is released": {true, func(t *testing.T, reg *registry.Registry, _ release.Store) {
			if ok, err := reg.ReleaseHold(hsHost, hsOp); err != nil || !ok {
				t.Fatalf("ReleaseHold: %v %v", ok, err)
			}
		}, true},
		"the hold passes to another op": {true, func(t *testing.T, reg *registry.Registry, _ release.Store) {
			if ok, err := reg.ReleaseHold(hsHost, hsOp); err != nil || !ok {
				t.Fatalf("ReleaseHold: %v %v", ok, err)
			}
			if err := reg.SetHold(hsHost, "landing", hsOther); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := release.NewDirStore(t.TempDir())
			hsClaim(t, s, movingOp())
			hsReport(t, s, hsOp, "v7")
			shipV7(t, s)
			reg := testRegistry(t)
			if tc.row {
				if err := reg.Upsert(heldRow); err != nil {
					t.Fatal(err)
				}
			}
			opt := t.TempDir()
			auth := heldStageAuthority(reg, s, hsBox, t.TempDir())
			req := hsRequest()
			if err := auth(req, nil); err != nil {
				t.Fatalf("authority before staging: %v", err)
			}
			rt := registry.Route{Host: req.Host, Account: req.Account, App: req.App, HoldOp: req.Op}
			if _, err := release.StageHeld(ctx, s, opt, rt, req.Version); err != nil {
				t.Fatalf("StageHeld: %v", err)
			}
			tc.during(t, reg, s)
			err := release.PublishHeld(ctx, s, opt, rt, req.Version, offProofGate(t), func(publish func() error) error { return auth(req, publish) })
			got, _ := release.LiveVersion(opt, hsHost)
			if tc.stale {
				if !errors.Is(err, release.ErrStaleHeldStage) || got != "" {
					t.Fatalf("PublishHeld: %v, live %q; want ErrStaleHeldStage and no live link", err, got)
				}
				return
			}
			if err != nil || got != "v7" {
				t.Fatalf("PublishHeld: %v, live %q; want v7", err, got)
			}
		})
	}
}

// TestHeldPublicationRechecksInsideTheFreeze: a change that lands after the
// full check and before the freeze is caught by the re-check made with the
// holds frozen, and the publication itself runs while they are frozen: a
// ReleaseHold issued during it waits until it returns.
func TestHeldPublicationRechecksInsideTheFreeze(t *testing.T) {
	heldRow := registry.Route{Host: hsHost, Kind: "instance", App: "titogo", Account: "bab", Status: "landing", HoldOp: hsOp}
	for name, tc := range map[string]struct {
		row    bool
		window func(*testing.T, *registry.Registry, release.Store)
	}{
		"the hold is released": {true, func(t *testing.T, reg *registry.Registry, _ release.Store) {
			if ok, err := reg.ReleaseHold(hsHost, hsOp); err != nil || !ok {
				t.Fatalf("ReleaseHold: %v %v", ok, err)
			}
		}},
		"a row appears held by another op": {false, func(t *testing.T, reg *registry.Registry, _ release.Store) {
			r := heldRow
			r.HoldOp = hsOther
			if err := reg.Upsert(r); err != nil {
				t.Fatal(err)
			}
		}},
		"the claim moves to another op": {false, func(t *testing.T, _ *registry.Registry, s release.Store) {
			rewriteClaim(t, s, func(op *hostclaim.Op) { op.ID = hsOther })
		}},
		"the claim retargets": {true, func(t *testing.T, _ *registry.Registry, s release.Store) {
			rewriteClaim(t, s, func(op *hostclaim.Op) { op.Intent["target"] = "fr-box" })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			hsClaim(t, s, movingOp())
			hsReport(t, s, hsOp, "v7")
			reg := testRegistry(t)
			if tc.row {
				if err := reg.Upsert(heldRow); err != nil {
					t.Fatal(err)
				}
			}
			orig := heldStageBeforeFreeze
			t.Cleanup(func() { heldStageBeforeFreeze = orig })
			heldStageBeforeFreeze = func() { tc.window(t, reg, s) }
			published := false
			err := heldStageAuthority(reg, s, hsBox, t.TempDir())(hsRequest(), func() error { published = true; return nil })
			if !errors.Is(err, release.ErrStaleHeldStage) || published {
				t.Fatalf("authority: %v (published %v), want ErrStaleHeldStage before publishing", err, published)
			}
		})
	}

	t.Run("publication runs with the holds frozen", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		hsClaim(t, s, movingOp())
		hsReport(t, s, hsOp, "v7")
		reg := testRegistry(t)
		if err := reg.Upsert(heldRow); err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		err := heldStageAuthority(reg, s, hsBox, t.TempDir())(hsRequest(), func() error {
			go func() { _, _ = reg.ReleaseHold(hsHost, hsOp); close(released) }()
			select {
			case <-released:
				return errors.New("a ReleaseHold landed during the publication")
			case <-time.After(300 * time.Millisecond):
				return nil
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-released:
		case <-time.After(5 * time.Second):
			t.Fatal("the ReleaseHold never ran after the freeze")
		}
	})
}
