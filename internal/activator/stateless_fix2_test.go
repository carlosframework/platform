package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type fallbackUnprovenBackend struct {
	*wakeRelBackend
	proven bool
}

func (b *fallbackUnprovenBackend) StartStaged(ctx context.Context, rt registry.Route, g Gen) (Gen, Proc, error) {
	if err := runExecGate(ctx); err != nil {
		return g, nil, err
	}
	if g.Build == "v2" {
		return g, nil, markStartUncertain(errStartedThenExited)
	}
	return g, nil, fmt.Errorf("good build start: %w", errGenUnproven)
}

func (b *fallbackUnprovenBackend) KillGen(ctx context.Context, rt registry.Route, n uint64) error {
	if !b.proven {
		return errGenUnproven
	}
	return b.wakeRelBackend.KillGen(ctx, rt, n)
}

func TestStatelessStatefulFallbackUnprovenKeepsLease(t *testing.T) {
	for _, releaseFailed := range []bool{false, true} {
		t.Run(fmt.Sprintf("release=%v", releaseFailed), func(t *testing.T) {
			r := newWakeRelRig(t)
			b := &fallbackUnprovenBackend{wakeRelBackend: r.b}
			r.a.backend = b
			t.Cleanup(func() { b.proven = true })
			if !releaseFailed {
				r.b.procs["v2"] = nil
			}
			ch := r.wake(r.a)
			if releaseFailed {
				r.nextUnit(t).done("exited", "1", "exit-code")
			}
			err := waitErr(t, ch)
			if !genStartUnproven(err) {
				t.Fatalf("fallback lost unproven start: %v", err)
			}
			r.a.mu.Lock()
			u := r.a.unprovenWakes[r.rt.Host]
			r.a.mu.Unlock()
			if u == nil || r.b.leaseReleases() != 0 {
				t.Fatalf("unproven wake=%+v releases=%d", u, r.b.leaseReleases())
			}
			if _, err := r.a.beginRequest(context.Background(), r.rt); !errors.Is(err, errWakeUnproven) {
				t.Fatalf("second wake = %v", err)
			}
		})
	}
}

type capturedWakeBackend struct {
	*wakeRelBackend
	capture  func(context.Context, registry.Route) (release.StagedIdentity, error)
	acquire  func()
	captures int
}

func (b *capturedWakeBackend) identityFor(registry.Route) identityBackend { return b }
func (b *capturedWakeBackend) LiveIdentity(ctx context.Context, rt registry.Route) (release.StagedIdentity, error) {
	b.captures++
	return b.capture(ctx, rt)
}
func (b *capturedWakeBackend) Acquire(ctx context.Context, rt registry.Route) (Lease, error) {
	if b.acquire != nil {
		b.acquire()
	}
	return b.wakeRelBackend.Acquire(ctx, rt)
}

func TestStatelessProjectedReplanRequiresDeclarationUnderLease(t *testing.T) {
	for _, cause := range []error{os.ErrNotExist, errors.New("store unavailable")} {
		t.Run(cause.Error(), func(t *testing.T) {
			r := newWakeRelRig(t)
			r.rt.Stateless = true
			r.b.setIdentity("v1")
			r.routes.set(r.rt)
			plans := 0
			r.a.Planner = func(context.Context, registry.Route) WakePlan {
				plans++
				if plans == 1 {
					return WakePlan{Boot: r.next, Mode: ModeOverlap, Check: func(string) error { return errors.New("replan") }}
				}
				return WakePlan{Boot: r.good, Mode: ModeOverlap}
			}
			r.a.StorageDeclaration = func(_ context.Context, rt registry.Route, id release.StagedIdentity) (bool, string, error) {
				if id.Version == r.next.Version {
					return false, "manifest", nil
				}
				return false, "", cause
			}
			err := waitErr(t, r.wake(r.a))
			if !errors.Is(err, errStorageDeclaration) || len(r.b.started()) != 0 || r.b.leaseReleases() != 1 {
				t.Fatalf("replan: err=%v starts=%v releases=%d", err, r.b.started(), r.b.leaseReleases())
			}
		})
	}
}

func TestStatelessUnplannedCaptureSurvivesLiveRepoint(t *testing.T) {
	r := newWakeRelRig(t)
	r.rt.Stateless = true
	r.routes.set(r.rt)
	r.a.Planner = nil
	r.b.setIdentity("v1")
	live := r.good
	b := &capturedWakeBackend{wakeRelBackend: r.b}
	b.capture = func(context.Context, registry.Route) (release.StagedIdentity, error) { return live, nil }
	b.acquire = func() { live = r.next }
	r.a.backend = b
	r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
		if id.Version == r.good.Version {
			return false, "manifest", nil
		}
		return false, "", os.ErrNotExist
	}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	r.b.mu.Lock()
	started := r.b.ident.last
	r.b.mu.Unlock()
	if b.captures != 1 || started != r.good {
		t.Fatalf("captures=%d started=%+v, want original %+v", b.captures, started, r.good)
	}
	sleepEntry(t, r.a, r.rt.Host)
	if err := waitErr(t, r.wake(r.a)); !errors.Is(err, errStorageDeclaration) {
		t.Fatalf("next wake on unreadable declaration: %v", err)
	}
}

func TestStatelessStatefulChangedCopyKeepsStartClassification(t *testing.T) {
	for _, when := range []string{"before declaration", "under lease", "capture error"} {
		t.Run(when, func(t *testing.T) {
			r := newWakeRelRig(t)
			r.rt.Runtime = ""
			r.routes.set(r.rt)
			r.a.Planner = nil
			r.b.setIdentity("v1")
			change := func() {
				if err := os.WriteFile(r.good.StagedPath, []byte("changed"), 0755); err != nil {
					t.Error(err)
				}
			}
			b := &capturedWakeBackend{wakeRelBackend: r.b}
			b.capture = func(context.Context, registry.Route) (release.StagedIdentity, error) {
				if when == "capture error" {
					return release.StagedIdentity{}, release.ErrStagedCopyChanged
				}
				if when == "before declaration" {
					change()
				}
				return r.good, nil
			}
			if when == "under lease" {
				b.acquire = change
			}
			r.a.backend = b
			r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
				return false, "manifest", nil
			}
			err := waitErr(t, r.wake(r.a))
			acquire, restore, start := r.b.counts()
			if !errors.Is(err, release.ErrStagedCopyChanged) || errors.Is(err, errStorageDeclaration) || acquire != 1 || restore != 1 || start != 0 || b.captures != 1 || r.b.leaseReleases() != 1 {
				t.Fatalf("err=%v acquire=%d restore=%d start=%d captures=%d releases=%d", err, acquire, restore, start, b.captures, r.b.leaseReleases())
			}
		})
	}
}

func TestStatelessStatefulUnplannedCapturesAfterRestore(t *testing.T) {
	r := newWakeRelRig(t)
	r.rt.Runtime = ""
	r.routes.set(r.rt)
	r.a.Planner = nil
	live := r.good
	b := &capturedWakeBackend{wakeRelBackend: r.b}
	b.acquire = func() { live = r.next }
	b.capture = func(context.Context, registry.Route) (release.StagedIdentity, error) {
		acquire, restore, _ := r.b.counts()
		if acquire != 1 || restore != 1 {
			t.Errorf("capture before lease/restore: %d/%d", acquire, restore)
		}
		return live, nil
	}
	r.a.backend = b
	r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
		return false, "manifest", nil
	}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	r.b.mu.Lock()
	started := r.b.ident.last
	r.b.mu.Unlock()
	if b.captures != 1 || started != r.next {
		t.Fatalf("captures=%d started=%+v, want post-acquire %+v", b.captures, started, r.next)
	}
}

func TestStatelessUnplannedSiblingDiscovery(t *testing.T) {
	for _, canonical := range []string{"stateless", "missing", "mismatch"} {
		t.Run(canonical, func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.rt.Runtime, r.rt.GoodVersion, r.rt.GoodDigest = "", "", ""
			r.a.gens = false
			r.routes.set(r.rt)
			r.a.Planner = nil
			b := &capturedWakeBackend{wakeRelBackend: r.b}
			b.capture = func(context.Context, registry.Route) (release.StagedIdentity, error) { return r.next, nil }
			r.a.backend = b
			store := release.NewDirStore(t.TempDir())
			platform := runtime.GOOS + "-" + runtime.GOARCH
			m := release.Manifest{Schema: 1, App: r.rt.App, Version: r.next.Version, Kind: "binary", Stateless: true, Artifacts: map[string]release.Artifact{platform: {File: r.rt.App, SHA256: r.next.Digest}}}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r.next.StagedPath+".manifest.json", raw, 0600); err != nil {
				t.Fatal(err)
			}
			if canonical == "mismatch" {
				m.Artifacts[platform] = release.Artifact{File: r.rt.App, SHA256: r.good.Digest}
				raw, err = json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
			}
			if canonical != "missing" {
				if _, err := store.Put(t.Context(), release.ManifestKey(r.rt.Account, r.rt.App, r.next.Version), raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			reads := 0
			r.a.StorageDeclaration = func(ctx context.Context, rt registry.Route, id release.StagedIdentity) (bool, string, error) {
				reads++
				selection, err := release.CanonicalRuntimeSelection(ctx, store, rt.Account, rt.App, id.Version, id.StagedPath, rt.Stateless)
				return selection.Stateless, selection.ManifestDigest, err
			}
			err = waitErr(t, r.wake(r.a))
			if canonical != "stateless" {
				if !errors.Is(err, errStorageDeclaration) || len(r.b.started()) != 0 {
					t.Fatalf("hint bypassed canonical verification: err=%v starts=%v", err, r.b.started())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			entry := r.a.awakeEntry(r.rt.Host)
			if reads == 0 || entry == nil || !entry.gen.Stateless || entry.rep != nil {
				t.Fatalf("unplanned stateless build not discovered without DB ownership: reads=%d entry=%+v", reads, entry)
			}
			if _, err := os.Stat(r.rt.DBPath); !os.IsNotExist(err) {
				t.Fatalf("stateless discovery created DB: %v", err)
			}
			if len(r.b.started()) != 1 {
				t.Fatalf("starts=%v", r.b.started())
			}
		})
	}
}
