package release

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Witnesses for the console floor on every repoint path in this package
// (store write credential design §12-§13, Paul's option A): PointLive
// itself, adoption forward, adoption's D1 rollback and its group, and the
// held stage and its restore. Each with a floor and a console build from
// before it, and with a floor read that fails. internal/host has the same
// for named-unit recovery and root's rollback resumes.

// floorConsoles is a console build from before store writers, and one that
// knows them (the marker in its bytes).
func floorConsoles(t *testing.T) (old, aware []byte) {
	t.Helper()
	plain := tinyProgram(t, ConsoleProgram)
	return plain, append(plain[:len(plain):len(plain)], ConsoleStoreWritersCapability...)
}

// floorReadFails fails the floor's listing, and only it, while fail is set.
type floorReadFails struct {
	Store
	fail atomic.Bool
}

func (f *floorReadFails) failing(prefix string) bool {
	return f.fail.Load() && prefix == ConsoleStoreWritersFloorKey
}

func (f *floorReadFails) List(ctx context.Context, prefix string) ([]string, error) {
	if f.failing(prefix) {
		return nil, os.ErrDeadlineExceeded
	}
	return f.Store.List(ctx, prefix)
}

func (f *floorReadFails) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	if f.failing(prefix) {
		return nil, os.ErrDeadlineExceeded
	}
	if pl, ok := f.Store.(PageLister); ok {
		return pl.ListPage(ctx, prefix, after, limit)
	}
	return f.Store.List(ctx, prefix)
}

func putFloor(t *testing.T, s Store) {
	t.Helper()
	if err := PutConsoleStoreWritersFloor(context.Background(), s, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// PointLive is the admission: every case a repoint path can meet.
func TestPointLiveIsTheConsoleFloor(t *testing.T) {
	ctx := context.Background()
	old, aware := floorConsoles(t)
	const host = "console.example.com"
	type stores struct {
		name  string
		store func(t *testing.T) Store
	}
	none := func(*testing.T) Store { return NewDirStore(t.TempDir()) }
	floored := func(t *testing.T) Store { s := NewDirStore(t.TempDir()); putFloor(t, s); return s }
	failing := func(t *testing.T) Store {
		f := &floorReadFails{Store: NewDirStore(t.TempDir())}
		f.fail.Store(true)
		return f
	}
	nilStore := func(*testing.T) Store { return nil }
	for _, c := range []struct {
		stores
		body  []byte
		admit bool
	}{
		{stores{"no floor", none}, old, true},
		{stores{"no floor", none}, aware, true},
		{stores{"floor", floored}, old, false},
		{stores{"floor", floored}, aware, true},
		{stores{"floor read fails", failing}, old, false},
		{stores{"floor read fails", failing}, aware, false},
		{stores{"no store", nilStore}, aware, false},
		// Not the console: none of the floor's business, whatever the store.
		{stores{"floor", floored}, []byte("not a Go program"), true},
		{stores{"floor read fails", failing}, tinyProgram(t, "github.com/example/shop"), true},
		{stores{"no store", nilStore}, []byte("not a Go program"), true},
	} {
		opt := t.TempDir()
		if err := StageArtifact(opt, "bab", "running", "console", []byte("running build")); err != nil {
			t.Fatal(err)
		}
		if err := StageArtifact(opt, "bab", "next", "console", c.body); err != nil {
			t.Fatal(err)
		}
		if err := pointLive(opt, host, "bab", "running", "console"); err != nil {
			t.Fatal(err)
		}
		err := PointLive(ctx, c.store(t), opt, host, "bab", "next", "console")
		live, _ := LiveVersion(opt, host)
		label := c.name + "/" + FileProgram(VersionPath(opt, "bab", "next", "console"))
		if c.admit {
			if err != nil || live != "next" {
				t.Errorf("%s: refused: %v, live %q", label, err, live)
			}
			continue
		}
		var fe *ConsoleFloorError
		if !errors.Is(err, ErrConsoleFloor) || !errors.As(err, &fe) || fe.Host != host || fe.Version != "next" {
			t.Errorf("%s: err = %v, want a ConsoleFloorError", label, err)
		}
		if live != "running" {
			t.Errorf("%s: live = %q after a refusal, want running untouched", label, live)
		}
		if _, err := os.Lstat(filepath.Join(opt, "previous", host)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: a refused repoint wrote the previous link: %v", label, err)
		}
	}
}

// Adoption forward, with a floor read that fails: even a writer-aware
// console waits for the next pass, and nothing restarts.
func TestAdoptionForwardFloorReadFailureRefuses(t *testing.T) {
	host := "console.example.com"
	ctx := context.Background()
	_, aware := floorConsoles(t)
	s := &floorReadFails{Store: NewDirStore(t.TempDir())}
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)
	shipRelease(t, s, "bab", "console", "aware1", adoptPlatform, aware)
	aware2 := append(aware[:len(aware):len(aware)], 0)
	shipRelease(t, s, "bab", "console", "aware2", adoptPlatform, aware2)
	if err := StageArtifact(opt, "bab", "aware1", "console", aware); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, host, "console", "canary/x", false)
	if err := pointLive(opt, host, "bab", "aware1", "console"); err != nil {
		t.Fatal(err)
	}
	if err := Promote(ctx, s, priv, "bab", "console", "canary/x", "aware2"); err != nil {
		t.Fatal(err)
	}
	s.fail.Store(true)
	restarted := 0
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(ctx, reg, s, pub, opt, func(string) error { restarted++; return nil }, BakeDir(t.TempDir())); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	if v, _ := LiveVersion(opt, host); v != "aware1" || restarted != 0 {
		t.Fatalf("live = %q, restarted %d; want aware1 and nothing restarted", v, restarted)
	}
	if !strings.Contains(out.String(), "the console floor could not be checked") {
		t.Fatalf("printed %q", out.String())
	}
	s.fail.Store(false)
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { restarted++; return nil }, BakeDir(t.TempDir())); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if v, _ := LiveVersion(opt, host); v != "aware2" {
		t.Fatalf("live = %q once the floor reads, want aware2", v)
	}
}

// Adoption's D1 rollback: the writer-aware build's restart fails, and the
// rollback onto the build from before writers meets the floor. The link
// stays on the writer-aware build, nothing is started on the old one, and
// the process group is not moved either.
func TestD1RollbackMeetsTheConsoleFloor(t *testing.T) {
	for _, mode := range []string{"no floor", "floor", "floor read fails"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := &floorReadFails{Store: NewDirStore(t.TempDir())}
			old, aware := floorConsoles(t)
			priv, pub := testKeys(t)
			opt := t.TempDir()
			reg := testRegistry(t)
			shipRelease(t, s, "bab", "console", "old", adoptPlatform, old)
			shipRelease(t, s, "bab", "console", "new", adoptPlatform, aware)
			if err := StageArtifact(opt, "bab", "old", "console", old); err != nil {
				t.Fatal(err)
			}
			groupFixtureRoute(t, reg, "platform.example.com", "", "127.0.0.1:8090", "console.service")
			groupFixtureRoute(t, reg, "console.example.com", "", "127.0.0.1:8090", "")
			for _, h := range []string{"platform.example.com", "console.example.com"} {
				if err := pointLive(opt, h, "bab", "old", "console"); err != nil {
					t.Fatal(err)
				}
				if err := reg.SetVersions(h, "old", "older"); err != nil {
					t.Fatal(err)
				}
			}
			if err := Promote(ctx, s, priv, "bab", "console", "canary/x", "new"); err != nil {
				t.Fatal(err)
			}
			if mode == "floor" {
				putFloor(t, s)
			}
			restart := func(h string) error {
				if h == "platform.example.com" {
					// The bound route's forward swap is done; the floor
					// read fails from here on.
					s.fail.Store(mode == "floor read fails")
					return &UnitNotUpError{Unit: "console.service", Reason: "exited: status=2"}
				}
				return nil
			}
			started := 0
			start := func(string) error { started++; return nil }
			var out bytes.Buffer
			withCapturedStdout(t, &out, func() {
				_ = Pass(ctx, reg, s, pub, opt, restart, BakeDir(t.TempDir()), WithStartUnit(start), WithRollbackRestart(start))
			})
			if mode == "no floor" {
				// The control: the same consoles roll back, and the bound
				// unit is started on old.
				for _, h := range []string{"platform.example.com", "console.example.com"} {
					if v, _ := LiveVersion(opt, h); v != "old" {
						t.Errorf("control: %s live = %q, want old", h, v)
					}
				}
				if started != 1 || !strings.Contains(out.String(), "rolled the symlink back") {
					t.Errorf("control: started %d, printed %q", started, out.String())
				}
				return
			}
			for _, h := range []string{"platform.example.com", "console.example.com"} {
				if v, _ := LiveVersion(opt, h); v != "new" {
					t.Errorf("%s live = %q, want new: the rollback onto old is below the floor", h, v)
				}
			}
			if started != 0 {
				t.Errorf("started %d units after a refused rollback", started)
			}
			want := "predates write credentials"
			if mode == "floor read fails" {
				want = "the console floor could not be checked"
			}
			if !strings.Contains(out.String(), "could not roll the symlink back to old") || !strings.Contains(out.String(), want) {
				t.Errorf("printed %q", out.String())
			}
		})
	}
}

// The D1 group directly: a sibling whose bound route's rollback was
// admitted is still asked again, so a floor written (or a read failing) in
// between keeps it off the old build.
func TestRollbackGroupMeetsTheConsoleFloor(t *testing.T) {
	old, aware := floorConsoles(t)
	for _, mode := range []string{"no floor", "floor", "floor read fails"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := &floorReadFails{Store: NewDirStore(t.TempDir())}
			opt := t.TempDir()
			reg := testRegistry(t)
			for v, body := range map[string][]byte{"old": old, "new": aware} {
				if err := StageArtifact(opt, "bab", v, "console", body); err != nil {
					t.Fatal(err)
				}
			}
			groupFixtureRoute(t, reg, "platform.example.com", "", "127.0.0.1:8090", "console.service")
			groupFixtureRoute(t, reg, "console.example.com", "", "127.0.0.1:8090", "")
			if err := pointLive(opt, "console.example.com", "bab", "new", "console"); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "floor":
				putFloor(t, s)
			case "floor read fails":
				s.fail.Store(true)
			}
			bound, _ := reg.Get("platform.example.com")
			with := func(string) (func(func() error) error, error) {
				return func(fn func() error) error { return fn() }, nil
			}
			withCapturedStdout(t, &bytes.Buffer{}, func() {
				rollbackGroup(ctx, reg, s, opt, *bound, "new", "old", with)
			})
			want := "new"
			if mode == "no floor" {
				want = "old"
			}
			if v, _ := LiveVersion(opt, "console.example.com"); v != want {
				t.Fatalf("sibling live = %q, want %s", v, want)
			}
		})
	}
}

// The held stage: a pinned console build from before writers is never
// published while the floor stands or cannot be read, and restoreLive, its
// way back after a failed second bind, meets the floor too.
func TestHeldStageMeetsTheConsoleFloor(t *testing.T) {
	old, aware := floorConsoles(t)
	for _, mode := range []string{"no floor", "floor", "floor read fails"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := &floorReadFails{Store: NewDirStore(t.TempDir())}
			shipRelease(t, s, "bab", "console", "v1", adoptPlatform, old)
			if err := Promote(ctx, s, heldPriv, "bab", "console", "canary/x", "v1"); err != nil {
				t.Fatal(err)
			}
			opt := t.TempDir()
			switch mode {
			case "floor":
				putFloor(t, s)
			case "floor read fails":
				s.fail.Store(true)
			}
			published := false
			_, err := MaterializeHeld(ctx, s, heldPub, nr(t), opt, heldRoute(), "v1", offGate(t), func(publish func() error) error {
				published = true
				return publish()
			})
			if mode == "no floor" {
				// The control: the same pinned console is published, and
				// put back after another build.
				if err != nil || !published {
					t.Fatalf("control: MaterializeHeld: %v (published %v)", err, published)
				}
				if v, _ := LiveVersion(opt, heldTestHost); v != "v1" {
					t.Fatalf("control: live = %q, want v1", v)
				}
				if err := StageArtifact(opt, "bab", "aware", "console", aware); err != nil {
					t.Fatal(err)
				}
				if err := pointLive(opt, heldTestHost, "bab", "aware", "console"); err != nil {
					t.Fatal(err)
				}
				if err := restoreLive(ctx, s, opt, heldRoute(), "v1"); err != nil {
					t.Fatalf("control: restoreLive: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrConsoleFloor) || !published {
				t.Fatalf("MaterializeHeld: %v (published %v), want the floor's refusal at the swap", err, published)
			}
			if _, err := os.Lstat(LiveLink(opt, heldTestHost)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a refused held stage left a live link: %v", err)
			}

			// restoreLive: live on a writer-aware build, cur the old one.
			if err := StageArtifact(opt, "bab", "aware", "console", aware); err != nil {
				t.Fatal(err)
			}
			if err := pointLive(opt, heldTestHost, "bab", "aware", "console"); err != nil {
				t.Fatal(err)
			}
			if err := restoreLive(ctx, s, opt, heldRoute(), "v1"); !errors.Is(err, ErrConsoleFloor) {
				t.Fatalf("restoreLive onto a pre-floor console: %v", err)
			}
			if v, _ := LiveVersion(opt, heldTestHost); v != "aware" {
				t.Fatalf("live = %q after a refused restore, want aware", v)
			}
		})
	}
}

// The held stage's way back, reached as production reaches it: the pinned
// writer-aware build is published, its bytes change before the second
// bind, and publishHeld puts the link back on what it named before, here
// a console from before writers. With the floor (or a floor read that
// fails) that restore is refused and the link stays where it is; with no
// floor, the control, it goes back.
func TestHeldRestoreThroughPublishMeetsTheConsoleFloor(t *testing.T) {
	old, aware := floorConsoles(t)
	for _, mode := range []string{"no floor", "floor", "floor read fails"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := &floorReadFails{Store: NewDirStore(t.TempDir())}
			shipRelease(t, s, "bab", "console", "v1", adoptPlatform, aware)
			if err := Promote(ctx, s, heldPriv, "bab", "console", "canary/x", "v1"); err != nil {
				t.Fatal(err)
			}
			opt := t.TempDir()
			if err := StageArtifact(opt, "bab", "v0", "console", old); err != nil {
				t.Fatal(err)
			}
			if err := pointLive(opt, heldTestHost, "bab", "v0", "console"); err != nil {
				t.Fatal(err)
			}
			prover, _, pubB64 := proverKey(t)
			e := &heldProofEnv{ctx: ctx, store: s, opt: opt, bake: t.TempDir(),
				policy: filepath.Join(t.TempDir(), "proof-policy.json"), proverPub: pubB64, prover: prover,
				pinnedSHA: etagOf(aware)}
			e.gate = NewProofGate(e.policy, e.bake)
			e.require(t, "console")
			e.prove(t, e.pinnedSHA)
			if mode == "floor" {
				putFloor(t, s)
			}
			prev := heldAfterSwap
			t.Cleanup(func() { heldAfterSwap = prev })
			swapped := false
			heldAfterSwap = func() {
				swapped = true
				s.fail.Store(mode == "floor read fails")
				if err := StageArtifact(opt, "bab", "v1", "console", append(aware[:len(aware):len(aware)], 1)); err != nil {
					t.Fatal(err)
				}
			}
			err, guarded, _ := e.materialize(t, s)
			if !swapped || !guarded || !errors.Is(err, ErrHeldNotProven) {
				t.Fatalf("MaterializeHeld: %v (swapped %v, guarded %v), want the second bind's refusal", err, swapped, guarded)
			}
			if mode == "no floor" {
				if errors.Is(err, ErrConsoleFloor) || e.live() != "v0" {
					t.Fatalf("control: %v, live %q; want the link back on v0", err, e.live())
				}
				return
			}
			if !errors.Is(err, ErrConsoleFloor) || e.live() != "v1" {
				t.Fatalf("restore below the floor: %v, live %q; want the floor's refusal and the link left on v1", err, e.live())
			}
		})
	}
}
