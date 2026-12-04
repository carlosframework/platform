//go:build linux

package release

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// admitWithin runs Admit and fails the test if it does not return within
// a few seconds: a FIFO opened for reading without O_NONBLOCK would block
// for ever, and that hang is the failure being looked for.
func admitWithin(t *testing.T, r *DigestRatchet, acct string, p *ChannelPointer) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- r.Admit(acct, p) }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Admit blocked reading the channel watermark")
		return nil
	}
}

// writeFloor puts a valid floor file at path, creating its directories.
func writeFloor(t *testing.T, path string, at time.Time, version string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"promoted_at":"` + at.UTC().Format(time.RFC3339) + `","version":"` + version + `"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Root reads a channel's floor from its own directory only (the census
// finding on DigestRatchet.readWatermark): the other directory is the
// agent's data dir, where the agent, and any flat workload running as its
// uid, creates and names entries. So nothing there is opened by root: not a
// floor, and not a FIFO that would hang the read. A process that is not
// root still reads both, its own and root's.
func TestWatermarkRootReadsOnlyItsOwnDirectory(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	own, agent := t.TempDir(), t.TempDir()
	writeFloor(t, watermarkPath(agent, "bab", "km", "stable"), t0.Add(time.Hour), "v9")
	if err := os.MkdirAll(filepath.Dir(watermarkPath(agent, "bab", "km", "beta")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(watermarkPath(agent, "bab", "km", "beta"), 0o644); err != nil {
		t.Fatal(err)
	}

	old := ratchetIsRoot
	t.Cleanup(func() { ratchetIsRoot = old })

	ratchetIsRoot = func() bool { return false }
	if err := admitWithin(t, NewDigestRatchet(own, []string{agent}, false), "bab", stamped("stable", "v1", t0)); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("not root: the other directory's floor was not read: %v", err)
	}

	ratchetIsRoot = func() bool { return true }
	if err := admitWithin(t, NewDigestRatchet(own, []string{agent}, false), "bab", stamped("stable", "v1", t0)); err != nil {
		t.Fatalf("root read the agent's directory: %v", err)
	}
	if err := admitWithin(t, NewDigestRatchet(own, []string{agent}, false), "bab", stamped("beta", "v1", t0)); err != nil {
		t.Fatalf("root opened the agent's FIFO: %v", err)
	}
	// Root's own floor still holds.
	if err := admitWithin(t, NewDigestRatchet(own, []string{agent}, false), "bab", stamped("stable", "v0", t0.Add(-time.Minute))); !errors.Is(err, ErrPointerReplayed) {
		t.Fatalf("root's own floor was not read: %v", err)
	}
}

// The floor is opened beneath its directory with no symlink at any
// component, never a FIFO or anything but a regular file, and never more
// than a small cap: each of these refuses (retryably, as any unreadable
// floor does), and none is followed, waited on or read whole.
func TestWatermarkReadIsDescriptorSafe(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	elsewhere := filepath.Join(t.TempDir(), "floor.watermark")
	// A floor that would refuse v1 as a replay, were it followed.
	writeFloor(t, elsewhere, t0.Add(time.Hour), "v9")

	cases := map[string]func(t *testing.T, dir string){
		"symlinked floor": func(t *testing.T, dir string) {
			p := watermarkPath(dir, "bab", "km", "stable")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, p); err != nil {
				t.Fatal(err)
			}
		},
		"symlinked account directory": func(t *testing.T, dir string) {
			target := t.TempDir()
			writeFloor(t, filepath.Join(target, "km", "stable.watermark"), t0.Add(time.Hour), "v9")
			if err := os.Symlink(target, filepath.Join(dir, "bab")); err != nil {
				t.Fatal(err)
			}
		},
		"FIFO": func(t *testing.T, dir string) {
			p := watermarkPath(dir, "bab", "km", "stable")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"oversized floor": func(t *testing.T, dir string) {
			p := watermarkPath(dir, "bab", "km", "stable")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			body := `{"promoted_at":"2026-10-01T13:00:00Z","version":"v9","pad":"` + strings.Repeat("x", watermarkReadLimit) + `"}`
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			plant(t, dir)
			err := admitWithin(t, NewDigestRatchet(dir, nil, false), "bab", stamped("stable", "v1", t0))
			if err == nil || errors.Is(err, ErrPointerReplayed) || !errors.Is(err, errRatchetMarkUnreadable) {
				t.Fatalf("Admit = %v, want an unreadable (retryable) refusal, never a floor read through it", err)
			}
		})
	}
}

// A ratchet directory not made yet (a fresh box) is no floor, as a missing
// floor file is; a symlink where the directory belongs is not.
func TestWatermarkDirectoryAbsentIsNoFloorButASymlinkedOneRefuses(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	missing := filepath.Join(t.TempDir(), "pointer-digests")
	ratchet := NewDigestRatchet(missing, nil, false)
	if err := admitWithin(t, ratchet, "bab", stamped("stable", "v1", t0)); err != nil {
		t.Fatalf("a fresh box with no ratchet directory: %v", err)
	}

	real := t.TempDir()
	writeFloor(t, watermarkPath(real, "bab", "km", "stable"), t0.Add(time.Hour), "v9")
	link := filepath.Join(t.TempDir(), "pointer-digests")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	err := admitWithin(t, NewDigestRatchet(link, nil, false), "bab", stamped("stable", "v1", t0))
	if err == nil || errors.Is(err, ErrPointerReplayed) || !errors.Is(err, errRatchetMarkUnreadable) {
		t.Fatalf("Admit = %v, want an unreadable refusal for a symlinked ratchet directory", err)
	}
}
