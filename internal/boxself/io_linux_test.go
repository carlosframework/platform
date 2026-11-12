//go:build linux

package boxself

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/safefile"
)

// The monitor files' I/O follows no symlink and touches nothing but a
// regular file, so a process running as root (or as carlos) cannot be
// pointed at another file by whoever can write <data>/monitor.

const victimBody = "root-owned secret\n"

// victim is a file outside the data dir that a planted link points at.
func victim(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(p, []byte(victimBody), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func untouched(t *testing.T, p string) {
	t.Helper()
	body, err := os.ReadFile(p)
	if err != nil || string(body) != victimBody {
		t.Fatalf("the link target was touched: %q, %v", body, err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the link target's mode changed: %v, %v", fi.Mode(), err)
	}
}

// monitorWriters are the three files written through WriteFile.
func monitorWriters(dir string) map[string]struct {
	path  string
	write func() error
} {
	at := time.Now()
	return map[string]struct {
		path  string
		write func() error
	}{
		"self.json": {SelfPath(dir), func() error { return Write(dir, Self{Ref: "jolly-otter", At: at}) }},
		"verify-assign.json": {AssignmentPath(dir), func() error {
			return WriteAssignment(dir, Assignment{At: at, Hosts: map[string]string{"shop.example.com": "jolly-otter"}})
		}},
		"verify.json": {filepath.Join(dir, "monitor", "verify.json"), func() error {
			return WriteFile(filepath.Join(dir, "monitor", "verify.json"), []byte(`{"v":2}`), 1<<20)
		}},
	}
}

// TestMonitorWriteRefusesSymlinkTarget: a symlink planted at the target
// is not written through; the write is refused and the target untouched.
func TestMonitorWriteRefusesSymlinkTarget(t *testing.T) {
	for name := range monitorWriters("") {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			w := monitorWriters(dir)[name]
			v := victim(t)
			if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(v, w.path); err != nil {
				t.Fatal(err)
			}
			if err := w.write(); err == nil {
				t.Fatal("a write through a symlinked target succeeded")
			}
			untouched(t, v)
		})
	}
}

// TestMonitorWriteIgnoresOldScratchLink: the scratch name is random in a
// fresh private directory, so a symlink at the old fixed scratch name
// (<file>.tmp) is never opened: the write lands and the target is
// untouched.
func TestMonitorWriteIgnoresOldScratchLink(t *testing.T) {
	for name := range monitorWriters("") {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			w := monitorWriters(dir)[name]
			v := victim(t)
			if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(v, w.path+".tmp"); err != nil {
				t.Fatal(err)
			}
			if err := w.write(); err != nil {
				t.Fatal(err)
			}
			untouched(t, v)
			if fi, err := os.Lstat(w.path); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o644 {
				t.Fatalf("target after the write: %v, %v; want a 0644 regular file", fi, err)
			}
		})
	}
}

// TestMonitorWriteRefusesSymlinkedDir: a symlink at the monitor directory
// (or above it) is not followed; nothing is created where it points.
func TestMonitorWriteRefusesSymlinkedDir(t *testing.T) {
	for name := range monitorWriters("") {
		t.Run(name, func(t *testing.T) {
			dir, elsewhere := t.TempDir(), t.TempDir()
			if err := os.Symlink(elsewhere, filepath.Join(dir, "monitor")); err != nil {
				t.Fatal(err)
			}
			err := monitorWriters(dir)[name].write()
			if !errors.Is(err, ErrUnsafe) {
				t.Fatalf("write through a symlinked monitor dir: %v, want ErrUnsafe", err)
			}
			if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
				t.Fatalf("the write created %d entries where the link points", len(entries))
			}
		})
	}
}

// TestMonitorWriteRefusesNonRegularTarget: a directory or a FIFO at the
// target is refused, not replaced.
func TestMonitorWriteRefusesNonRegularTarget(t *testing.T) {
	for _, kind := range []string{"dir", "fifo"} {
		for name := range monitorWriters("") {
			t.Run(kind+"/"+name, func(t *testing.T) {
				dir := t.TempDir()
				w := monitorWriters(dir)[name]
				plantNonRegular(t, kind, w.path)
				if err := w.write(); err == nil {
					t.Fatal("a write over a non-regular file succeeded")
				}
				// Never replaced by a record. A refused self write then
				// withdraws what is at the name, so a FIFO there is
				// unlinked (a directory is not); nothing is followed.
				fi, err := os.Lstat(w.path)
				if err == nil && fi.Mode().IsRegular() || err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the %s at the target was replaced: %v, %v", kind, fi, err)
				}
			})
		}
	}
}

// TestMonitorWriteModeIgnoresUmask: the written file is 0644 whatever the
// umask, so the drill and the agent can read each other's files.
func TestMonitorWriteModeIgnoresUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir := t.TempDir()
	if err := Write(dir, Self{Ref: "jolly-otter", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(SelfPath(dir)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("self.json mode: %v, %v; want 0644", fi, err)
	}
}

// TestMonitorReadRefusesUnsafe: a read follows no symlink and reads only
// a regular file with one link, within its cap.
func TestMonitorReadRefusesUnsafe(t *testing.T) {
	good := `{"v":1,"ref":"jolly-otter","group":false,"at":"2026-11-11T03:00:00Z"}`
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, path string)
	}{
		{"symlink to a good record", func(t *testing.T, path string) {
			src := filepath.Join(t.TempDir(), "self.json")
			if err := os.WriteFile(src, []byte(good), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(src, path); err != nil {
				t.Fatal(err)
			}
		}},
		{"hard link", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(good), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(path, path+".second"); err != nil {
				t.Fatal(err)
			}
		}},
		{"fifo", func(t *testing.T, path string) { plantNonRegular(t, "fifo", path) }},
		{"dir", func(t *testing.T, path string) { plantNonRegular(t, "dir", path) }},
		{"over the cap", func(t *testing.T, path string) {
			big := good[:len(good)-1] + `,"pad":"` + strings.Repeat("x", maxSelf) + `"}`
			if err := os.WriteFile(path, []byte(big), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "monitor"), 0o755); err != nil {
				t.Fatal(err)
			}
			tc.plant(t, SelfPath(dir))
			done := make(chan error, 1)
			go func() { _, err := Read(dir); done <- err }()
			select {
			case err := <-done:
				if !errors.Is(err, ErrUnsafe) {
					t.Fatalf("Read = %v, want ErrUnsafe", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Read blocked (opened a FIFO?)")
			}
		})
	}
	// A symlinked monitor directory is refused too.
	dir, elsewhere := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "self.json"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, "monitor")); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Read through a symlinked monitor dir = %v, want a refusal", err)
	}
}

// TestMonitorAssignmentCap: an assignment over its cap is refused on
// write, and one planted over it is refused on read.
func TestMonitorAssignmentCap(t *testing.T) {
	dir := t.TempDir()
	hosts := map[string]string{}
	// Each entry is about 41 bytes: "shop-0000001.example.com":"jolly-otter",
	for i := 0; i < maxAssign/40+100; i++ {
		hosts[fmt.Sprintf("shop-%07d.example.com", i)] = "jolly-otter"
	}
	if err := WriteAssignment(dir, Assignment{At: time.Now(), Hosts: hosts}); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("oversized WriteAssignment = %v, want ErrUnsafe", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "monitor"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := append([]byte(`{"v":1,"at":"2026-11-11T03:00:00Z","hosts":{},"unknown":[],"pad":"`), bytes.Repeat([]byte("x"), maxAssign)...)
	if err := os.WriteFile(AssignmentPath(dir), append(body, `"}`...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAssignment(dir); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("oversized ReadAssignment = %v, want ErrUnsafe", err)
	}
}

// TestFailedWriteRemovesPlantedLinkNotTarget: a refused self write
// withdraws what is at self.json; for a planted symlink that is the link,
// never the file it points at.
func TestFailedWriteRemovesPlantedLinkNotTarget(t *testing.T) {
	dir := t.TempDir()
	v := victim(t)
	if err := os.MkdirAll(filepath.Join(dir, "monitor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(v, SelfPath(dir)); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, Self{Ref: "jolly-otter", At: time.Now()}); err == nil {
		t.Fatal("write through a symlinked self.json succeeded")
	}
	untouched(t, v)
	if _, err := os.Lstat(SelfPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the planted link is still there: %v", err)
	}
}

func plantNonRegular(t *testing.T, kind, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	switch kind {
	case "dir":
		err = os.Mkdir(path, 0o755)
	case "fifo":
		err = syscall.Mkfifo(path, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// crashedStage leaves what a write that crashed between staging and rename
// leaves in <data>/monitor: safefile's staging directory with its data
// file, aged by age.
func crashedStage(t *testing.T, dataDir string, age time.Duration) string {
	t.Helper()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(dataDir, "monitor", fmt.Sprintf("%s%x", safefile.StagePrefix, nonce))
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "data"), []byte(`{"v":1`), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	for _, p := range []string{filepath.Join(stage, "data"), stage} {
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return stage
}

// TestCrashedWriteIsCleanedOnTheNextWrite: a stage a crashed write left is
// removed by the next write of any monitor file once it is older than
// staleStage, and by ReapStaging at the agent's start; a younger one (a
// write in progress, perhaps another process's) is left alone.
func TestCrashedWriteIsCleanedOnTheNextWrite(t *testing.T) {
	dir := t.TempDir()
	stale := crashedStage(t, dir, staleStage+time.Minute)
	young := crashedStage(t, dir, time.Minute)
	if err := Write(dir, Self{Ref: "jolly-otter", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the crashed write's stage survived the next write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(young, "data")); err != nil {
		t.Fatalf("a young stage was removed: %v", err)
	}
	if s, err := Read(dir); err != nil || s.Ref != "jolly-otter" {
		t.Fatalf("Read after the write: %+v, %v", s, err)
	}

	// At the agent's start, before any write.
	dir = t.TempDir()
	stale = crashedStage(t, dir, staleStage+time.Minute)
	if err := ReapStaging(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReapStaging left the crashed write's stage: %v", err)
	}
	if err := ReapStaging(t.TempDir()); err != nil {
		t.Fatalf("ReapStaging with no monitor dir: %v", err)
	}
}
