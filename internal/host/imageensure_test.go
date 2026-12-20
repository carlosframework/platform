package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/imagehelper"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/safefile"
)

// ensureBox is image-ensure over a temp directory, a directory store and a
// systemctl that records its calls and answers is-active with active.
type ensureBox struct {
	e      imageEnsure
	calls  [][]string
	opened int
	bucket *release.DirStore
	active string
	// checks is every wanted current was asked about; stale, from its
	// staleFrom-th question on (counting from 1), it answers that the run's
	// inputs changed. 0 never does.
	checks    []bool
	staleFrom int
	// reaped is each directory a run reaped staging directories in.
	reaped []string
}

func newEnsureBox(t *testing.T, body []byte) (*ensureBox, imagehelper.Pin) {
	t.Helper()
	sum := sha256.Sum256(body)
	pin := imagehelper.Pin{Version: "1.0.0", Platform: "linux-arm64", SHA256: hex.EncodeToString(sum[:])}
	b := &ensureBox{bucket: release.NewDirStore(t.TempDir()), active: "inactive"}
	if _, err := b.bucket.Put(t.Context(), pin.ObjectKey(), body, ""); err != nil {
		t.Fatal(err)
	}
	b.e = imageEnsure{
		dir:      t.TempDir(),
		platform: pin.Platform,
		pin: func(platform string) (imagehelper.Pin, bool) {
			return pin, platform == pin.Platform
		},
		store: func(context.Context) (release.Store, error) {
			b.opened++
			return b.bucket, nil
		},
		systemctl: func(_ context.Context, args ...string) (string, error) {
			b.calls = append(b.calls, args)
			if args[0] == "is-active" {
				return b.active + "\n", nil
			}
			return "", nil
		},
		checkDir: func(string) error { return nil },
		open:     openOwnFile,
		lock:     lockImageDir,
		reap: func(dir string) error {
			b.reaped = append(b.reaped, dir)
			return safefile.ReapStages(dir, 0)
		},
		current: func(wanted bool) error {
			b.checks = append(b.checks, wanted)
			if b.staleFrom > 0 && len(b.checks) >= b.staleFrom {
				return errImageEnsureStale
			}
			return nil
		},
		group: func() bool { return false },
	}
	return b, pin
}

// openOwnFile is execsandbox.OpenRootFile for a test's own files: a regular
// file with one link, opened without following one.
func openOwnFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && (!st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1) {
		err = errors.New("not root's alone")
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (b *ensureBox) helper() string { return filepath.Join(b.e.dir, imageHelperFile) }

func (b *ensureBox) did(verb string) bool {
	return slices.ContainsFunc(b.calls, func(c []string) bool {
		return len(c) == 2 && c[0] == verb && c[1] == imageSocketUnit
	})
}

func asksForImages(k string) string {
	return map[string]string{"CARLOS_IMAGE_RESIZE": "1", "CARLOS_ASSET_CACHE": "1"}[k]
}

// A box that does not ask has nothing listening and no image program: the
// socket stops, the file goes, and the bucket is never asked.
func TestImageEnsureStopsTheSocketUnasked(t *testing.T) {
	t.Parallel()
	for name, getenv := range map[string]func(string) string{
		"no switch":      func(string) string { return "" },
		"no asset cache": func(k string) string { return map[string]string{"CARLOS_IMAGE_RESIZE": "1"}[k] },
		"no resize":      func(k string) string { return map[string]string{"CARLOS_ASSET_CACHE": "1"}[k] },
		"not exactly one": func(k string) string {
			return map[string]string{"CARLOS_IMAGE_RESIZE": "true", "CARLOS_ASSET_CACHE": "1"}[k]
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, _ := newEnsureBox(t, []byte("helper"))
			b.active = "active"
			// The helper, the stage a power cut left beside it, and a file
			// that is neither.
			for _, f := range []string{b.helper(), b.helper() + ".next", filepath.Join(b.e.dir, "other")} {
				if err := os.WriteFile(f, []byte("an old helper"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.e.run(t.Context(), getenv); err != nil {
				t.Fatal(err)
			}
			if !b.did("stop") || b.did("start") || b.opened != 0 {
				t.Fatalf("calls %v, bucket opened %d time(s)", b.calls, b.opened)
			}
			for _, f := range []string{b.helper(), b.helper() + ".next"} {
				if _, err := os.Lstat(f); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s is still there: %v", filepath.Base(f), err)
				}
			}
			if _, err := os.Lstat(filepath.Join(b.e.dir, "other")); err != nil {
				t.Fatalf("a file that is not the helper's was touched: %v", err)
			}
		})
	}
}

// A socket already stopped is not stopped again, and an empty directory is
// no error.
func TestImageEnsureUnaskedIsQuietWhenAlreadyOff(t *testing.T) {
	t.Parallel()
	b, _ := newEnsureBox(t, []byte("helper"))
	if err := b.e.run(t.Context(), func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if b.did("stop") || b.did("start") {
		t.Fatalf("calls %v", b.calls)
	}
}

// A box that asks, on a build that pins no helper, is a box that does not
// ask.
func TestImageEnsureWithoutAPinIsOff(t *testing.T) {
	t.Parallel()
	b, _ := newEnsureBox(t, []byte("helper"))
	b.active = "active"
	b.e.pin = func(string) (imagehelper.Pin, bool) { return imagehelper.Pin{}, false }
	if err := b.e.run(t.Context(), asksForImages); err != nil {
		t.Fatal(err)
	}
	if !b.did("stop") || b.did("start") || b.opened != 0 {
		t.Fatalf("calls %v, bucket opened %d time(s)", b.calls, b.opened)
	}
}

// The pinned file is fetched, made executable and the socket started.
func TestImageEnsureInstallsThePinnedFile(t *testing.T) {
	t.Parallel()
	body := []byte("the pinned helper")
	b, _ := newEnsureBox(t, body)
	if err := b.e.run(t.Context(), asksForImages); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(b.helper())
	if err != nil || string(got) != string(body) {
		t.Fatalf("helper %q, %v", got, err)
	}
	st, err := os.Stat(b.helper())
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("helper mode %v, %v", st.Mode(), err)
	}
	if !b.did("start") || b.did("stop") {
		t.Fatalf("calls %v", b.calls)
	}
	entries, _ := os.ReadDir(b.e.dir)
	if len(entries) != 1 {
		t.Fatalf("left beside the helper: %v", entries)
	}
}

// Bytes that are not the pinned ones never replace the file there, and the
// socket is not started over them.
func TestImageEnsureInstallsOnlyThePinnedFile(t *testing.T) {
	t.Parallel()
	b, pin := newEnsureBox(t, []byte("the pinned helper"))
	b.bucket = release.NewDirStore(t.TempDir()) // the key holds other bytes
	if _, err := b.bucket.Put(t.Context(), pin.ObjectKey(), []byte("someone else's program"), ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.helper(), []byte("the old helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := b.e.run(t.Context(), asksForImages)
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("run: %v, want a sha256 refusal", err)
	}
	if got, _ := os.ReadFile(b.helper()); string(got) != "the old helper" {
		t.Fatalf("helper is now %q", got)
	}
	if b.did("start") {
		t.Fatalf("started the socket over a refused file: %v", b.calls)
	}
	entries, _ := os.ReadDir(b.e.dir)
	if len(entries) != 1 {
		t.Fatalf("left beside the helper: %v", entries)
	}
}

// A file that is already the pinned one is kept as it is, and the bucket is
// not asked.
func TestImageEnsureLeavesAGoodFile(t *testing.T) {
	t.Parallel()
	body := []byte("the pinned helper")
	b, _ := newEnsureBox(t, body)
	if err := os.WriteFile(b.helper(), body, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.helper()+".next", []byte("a stage a power cut left"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := b.e.run(t.Context(), asksForImages); err != nil {
		t.Fatal(err)
	}
	if b.opened != 0 || !b.did("start") {
		t.Fatalf("bucket opened %d time(s), calls %v", b.opened, b.calls)
	}
	if st, _ := os.Stat(b.helper()); st.Mode().Perm() != 0o755 {
		t.Fatalf("helper mode %v", st.Mode())
	}
	if _, err := os.Lstat(b.helper() + ".next"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stale stage is still there: %v", err)
	}
}

// A link where the helper should be is not the helper, whatever it points at:
// it is replaced by the pinned file.
func TestImageEnsureReplacesALink(t *testing.T) {
	t.Parallel()
	body := []byte("the pinned helper")
	b, _ := newEnsureBox(t, body)
	elsewhere := filepath.Join(t.TempDir(), "same bytes")
	if err := os.WriteFile(elsewhere, body, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, b.helper()); err != nil {
		t.Fatal(err)
	}
	if err := b.e.run(t.Context(), asksForImages); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(b.helper()); err != nil || !st.Mode().IsRegular() || b.opened != 1 {
		t.Fatalf("helper %v (%v), bucket opened %d time(s)", st, err, b.opened)
	}
}

// A directory root would not trust is not written to.
func TestImageEnsureRefusesAnUntrustedDirectory(t *testing.T) {
	t.Parallel()
	b, _ := newEnsureBox(t, []byte("helper"))
	b.e.checkDir = func(string) error { return errors.New("writable by others") }
	if err := b.e.run(t.Context(), asksForImages); err == nil {
		t.Fatal("installed into an untrusted directory")
	}
	if b.opened != 0 || b.did("start") {
		t.Fatalf("bucket opened %d time(s), calls %v", b.opened, b.calls)
	}
}

// A hard link with the pinned bytes is not root's alone: whoever holds the
// other name could change them. It is replaced, and the other name keeps
// its own file.
func TestImageEnsureReplacesAHardLink(t *testing.T) {
	t.Parallel()
	body := []byte("the pinned helper")
	b, _ := newEnsureBox(t, body)
	other := filepath.Join(b.e.dir, "other name")
	if err := os.WriteFile(other, body, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, b.helper()); err != nil {
		t.Fatal(err)
	}
	if err := b.e.run(t.Context(), asksForImages); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(b.helper())
	if err != nil || st.Sys().(*syscall.Stat_t).Nlink != 1 || b.opened != 1 {
		t.Fatalf("helper %v (%v), bucket opened %d time(s)", st, err, b.opened)
	}
	if got, _ := os.ReadFile(other); string(got) != string(body) {
		t.Fatalf("the other name now holds %q", got)
	}
}

// A box that does not ask removes the helper only from a directory root
// alone writes. A directory that is not there is nothing to clean.
func TestImageEnsureCleansOnlyATrustedDirectory(t *testing.T) {
	t.Parallel()
	b, _ := newEnsureBox(t, []byte("helper"))
	if err := os.WriteFile(b.helper(), []byte("an old helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.e.checkDir = func(string) error { return errors.New("a link") }
	if err := b.e.run(t.Context(), func(string) string { return "" }); err == nil {
		t.Fatal("cleaned through an untrusted directory")
	}
	if _, err := os.Lstat(b.helper()); err != nil {
		t.Fatalf("removed through an untrusted directory: %v", err)
	}
	b.e.checkDir = func(path string) error { return &os.PathError{Op: "open", Path: path, Err: syscall.ENOENT} }
	if err := b.e.run(t.Context(), func(string) string { return "" }); err != nil {
		t.Fatalf("no directory: %v", err)
	}
}

// A run joined by an edge start (an update, a rollback, a changed host.env)
// checks that its inputs still hold before it replaces the file and once it
// is done; if they do not, it fails, so that systemd runs the new ones. It
// asks about what host.env wanted when the run began.
func TestImageEnsureFailsWhenItsInputsChange(t *testing.T) {
	t.Parallel()
	body := []byte("the pinned helper")
	t.Run("during the fetch", func(t *testing.T) {
		t.Parallel()
		b, _ := newEnsureBox(t, body)
		b.staleFrom = 1
		if err := os.WriteFile(b.helper(), []byte("the old helper"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := b.e.run(t.Context(), asksForImages); !errors.Is(err, errImageEnsureStale) {
			t.Fatalf("run: %v", err)
		}
		if got, _ := os.ReadFile(b.helper()); string(got) != "the old helper" || b.did("start") {
			t.Fatalf("helper %q, calls %v", got, b.calls)
		}
		if entries, _ := os.ReadDir(b.e.dir); len(entries) != 1 {
			t.Fatalf("left beside the helper: %v", entries)
		}
	})
	t.Run("after the start", func(t *testing.T) {
		t.Parallel()
		b, _ := newEnsureBox(t, body)
		b.staleFrom = 2
		if err := b.e.run(t.Context(), asksForImages); !errors.Is(err, errImageEnsureStale) || !b.did("start") {
			t.Fatalf("run: %v, calls %v", err, b.calls)
		}
		if !slices.Equal(b.checks, []bool{true, true}) {
			t.Fatalf("checked %v", b.checks)
		}
	})
	t.Run("while turning off", func(t *testing.T) {
		t.Parallel()
		b, _ := newEnsureBox(t, body)
		b.active, b.staleFrom = "active", 1
		if err := b.e.run(t.Context(), func(string) string { return "" }); !errors.Is(err, errImageEnsureStale) || !b.did("stop") {
			t.Fatalf("run: %v, calls %v", err, b.calls)
		}
		if !slices.Equal(b.checks, []bool{false}) {
			t.Fatalf("checked %v", b.checks)
		}
	})
}

// A group box changes nothing outside a maintenance permit: run by hand
// there, image-ensure neither installs nor cleans, and asks nobody.
func TestImageEnsureChangesNothingOnAGroupBox(t *testing.T) {
	t.Parallel()
	for name, getenv := range map[string]func(string) string{"asked": asksForImages, "unasked": func(string) string { return "" }} {
		b, _ := newEnsureBox(t, []byte("helper"))
		b.active = "active"
		b.e.group = func() bool { return true }
		if err := os.WriteFile(b.helper(), []byte("an old helper"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := b.e.run(t.Context(), getenv); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(b.calls) != 0 || b.opened != 0 || len(b.checks) != 0 {
			t.Fatalf("%s: calls %v, bucket opened %d time(s)", name, b.calls, b.opened)
		}
		if got, _ := os.ReadFile(b.helper()); string(got) != "an old helper" {
			t.Fatalf("%s: helper is now %q", name, got)
		}
	}
}

// image-ensure makes the helper's directory itself, and only when it
// installs: a box that does not ask, or a group box, gets none.
func TestImageEnsureMakesItsDirectoryOnlyToInstall(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		getenv func(string) string
		group  bool
		made   bool
	}{
		"asked":        {asksForImages, false, true},
		"unasked":      {func(string) string { return "" }, false, false},
		"asked, group": {asksForImages, true, false},
	} {
		b, _ := newEnsureBox(t, []byte("helper"))
		b.e.dir = filepath.Join(b.e.dir, "carlos-image")
		b.e.group = func() bool { return c.group }
		if err := b.e.run(t.Context(), c.getenv); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		fi, err := os.Stat(b.e.dir)
		if !c.made {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: made %s (%v)", name, b.e.dir, err)
			}
			continue
		}
		if err != nil || fi.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %s is %v, %v", name, b.e.dir, fi, err)
		}
		if got, _ := os.ReadFile(b.helper()); string(got) != "helper" {
			t.Fatalf("%s: helper is %q", name, got)
		}
	}
}

// The group decision is root's verified one, not the marker alone: a
// managed box with a stray group.json still cleans up a helper it was told
// to drop, while a marker with no identity, or one that fails its checks,
// is a group box and nothing changes. Not parallel: it swaps the live /etc
// and root's identity loader.
func TestImageEnsureGroupDecisionIsRoots(t *testing.T) {
	for _, c := range []struct {
		identity string // "valid", "invalid" or "none"
		cleaned  bool
	}{{"valid", true}, {"invalid", false}, {"none", false}} {
		t.Run(c.identity, func(t *testing.T) {
			root := t.TempDir()
			switch c.identity {
			case "valid":
				writeRootIdentityT(t, root, nil)
			case "invalid":
				writeRootIdentityT(t, root, []byte("{\n"))
			}
			writeFileT(t, filepath.Join(root, "etc", "carlos", "group.json"), "{}")
			rootManagedLoaderAt(t, root)
			prevEtc, prevArmed := liveEtc, armedAgentStartup.Load()
			liveEtc = filepath.Join(root, "etc")
			armedAgentStartup.Store(nil)
			t.Cleanup(func() { liveEtc = prevEtc; armedAgentStartup.Store(prevArmed) })

			b, _ := newEnsureBox(t, []byte("helper"))
			b.active = "active"
			b.e.group = func() bool { return groupMarkerPresent(liveEtc) }
			if err := os.WriteFile(b.helper(), []byte("an old helper"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := b.e.run(t.Context(), func(string) string { return "" }); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(b.helper())
			if cleaned := errors.Is(err, os.ErrNotExist); cleaned != c.cleaned || b.did("stop") != c.cleaned {
				t.Fatalf("helper removed %v, socket stopped %v; want %v (calls %v)", cleaned, b.did("stop"), c.cleaned, b.calls)
			}
		})
	}
}

// On a group box the installer unit is masked like the box's other
// automatic units, so nothing starts it outside maintenance.
func TestImageEnsureIsMaskedOnAGroupBox(t *testing.T) {
	t.Parallel()
	etc := t.TempDir()
	if err := preserveGroupUnits(etc); err != nil {
		t.Fatal(err)
	}
	if to, err := os.Readlink(filepath.Join(etc, "systemd", "system", imageEnsureUnit)); err != nil || to != "/dev/null" {
		t.Fatalf("%s -> %q, %v", imageEnsureUnit, to, err)
	}
	if !groupAutomaticUnit(imageEnsureUnit) || groupAutomaticUnit(imageSocketUnit) {
		t.Fatal("the installer is the group-masked unit, not the socket")
	}
}

// TestImageEnsureReapsAnAbandonedFetch (branch review R2 P2-3, R3 P2-1): a
// fetch cut short leaves the writer's staging directory, which the next run
// removes whatever its age, as it holds the directory alone, whether it
// turns the helper off or keeps a good one. A directory that only looks like
// a stage is left.
func TestImageEnsureReapsAnAbandonedFetch(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the writer stages only on Linux (safefile)")
	}
	for name, getenv := range map[string]func(string) string{
		"turned off":       func(string) string { return "" },
		"a good file kept": asksForImages,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := []byte("helper")
			b, _ := newEnsureBox(t, body)
			if err := os.WriteFile(b.helper(), body, 0o755); err != nil {
				t.Fatal(err)
			}
			// A stage from a run killed a moment ago, as a quick restart finds it.
			fresh := imageStage(t, b.e.dir, safefile.StagePrefix+strings.Repeat("a", 32))
			lookalike := imageStage(t, b.e.dir, "not-a-stage")
			if err := b.e.run(t.Context(), getenv); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(fresh); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the abandoned stage is still there: %v", err)
			}
			if _, err := os.Lstat(lookalike); err != nil {
				t.Errorf("a directory that is no stage was removed: %v", err)
			}
			if len(b.reaped) != 1 || b.reaped[0] != b.e.dir || b.opened != 0 {
				t.Errorf("reaped %v, bucket opened %d time(s)", b.reaped, b.opened)
			}
		})
	}
}

// TestImageEnsureWaitsForAnotherRun: a run that finds the directory held by
// another (an operator's by hand beside the unit's) fails before it reaps,
// removes or fetches anything; Restart=on-failure runs it again.
func TestImageEnsureWaitsForAnotherRun(t *testing.T) {
	t.Parallel()
	for name, getenv := range map[string]func(string) string{
		"turned off": func(string) string { return "" },
		"asked":      asksForImages,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, _ := newEnsureBox(t, []byte("helper"))
			if err := os.WriteFile(b.helper(), []byte("an old helper"), 0o755); err != nil {
				t.Fatal(err)
			}
			unlock, err := lockImageDir(b.e.dir)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if err := b.e.run(t.Context(), getenv); err == nil || !strings.Contains(err.Error(), "another image-ensure") {
				t.Fatalf("run: %v, want refused while another holds the directory", err)
			}
			if _, err := os.Lstat(b.helper()); err != nil || len(b.reaped) != 0 || b.opened != 0 {
				t.Fatalf("helper %v, reaped %v, bucket opened %d time(s)", err, b.reaped, b.opened)
			}
		})
	}
}

// imageStage makes dir/name as the writer stages: 0700, one 0600 data file.
func imageStage(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "data"), []byte("half a helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
