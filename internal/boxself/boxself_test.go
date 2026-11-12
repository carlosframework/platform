package boxself

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

var selfAt = time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)

func sameSelf(a, b Self) bool { return a.Ref == b.Ref && a.Group == b.Group && a.At.Equal(b.At) }

func TestBoxSelfRoundTrip(t *testing.T) {
	for _, s := range []Self{{Ref: "jolly-otter", At: selfAt}, {Ref: "g-0123456789abcdef0123", Group: true, At: selfAt}} {
		dir := t.TempDir()
		if err := Write(dir, s); err != nil {
			t.Fatal(err)
		}
		got, err := Read(dir)
		if err != nil || !sameSelf(got, s) {
			t.Fatalf("read %+v, %v; want %+v", got, err, s)
		}
		fi, err := os.Stat(filepath.Join(dir, "monitor", "self.json"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o644 {
			t.Fatalf("mode %v, want 0644", fi.Mode().Perm())
		}
		body, _ := os.ReadFile(filepath.Join(dir, "monitor", "self.json"))
		if !strings.Contains(string(body), `"v":1`) {
			t.Fatalf("no version: %s", body)
		}
		// A second write replaces the first, leaving no scratch behind.
		s.Ref += "-2"
		if err := Write(dir, s); err != nil {
			t.Fatal(err)
		}
		if got, _ := Read(dir); !sameSelf(got, s) {
			t.Fatalf("rewrite read %+v, want %+v", got, s)
		}
		entries, _ := os.ReadDir(filepath.Join(dir, "monitor"))
		if len(entries) != 1 {
			t.Fatalf("monitor holds %d entries, want 1", len(entries))
		}
	}
}

func TestBoxSelfReadMissing(t *testing.T) {
	if _, err := Read(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v, want os.ErrNotExist", err)
	}
	if _, err := ReadAssignment(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing assignment: %v, want os.ErrNotExist", err)
	}
}

func TestBoxSelfRefusesEmpty(t *testing.T) {
	for _, ref := range []string{"", " ", "a/b", "..", ".", "a b", "a\nb", "a\\b", strings.Repeat("x", 129)} {
		dir := t.TempDir()
		if err := Write(dir, Self{Ref: ref, At: selfAt}); err == nil {
			t.Fatalf("wrote ref %q", ref)
		}
		if _, err := os.Stat(filepath.Join(dir, "monitor", "self.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ref %q left a file: %v", ref, err)
		}
	}
	if err := Write(t.TempDir(), Self{Ref: "jolly-otter"}); err == nil {
		t.Fatal("wrote a record with no time")
	}
	for name, body := range map[string]string{
		"empty ref":   `{"v":1,"ref":""}`,
		"bad ref":     `{"v":1,"ref":"a/b"}`,
		"no ref":      `{"v":1}`,
		"version":     `{"v":2,"ref":"jolly-otter"}`,
		"no version":  `{"ref":"jolly-otter"}`,
		"not json":    `jolly-otter`,
		"trailing":    `{"v":1,"ref":"jolly-otter"}{}`,
		"trailing }":  `{"v":1,"ref":"jolly-otter","at":"2026-11-11T03:00:00Z"}}`,
		"trailing ]":  `{"v":1,"ref":"jolly-otter","at":"2026-11-11T03:00:00Z"}]`,
		"bad suffix":  `{"v":1,"ref":"jolly-otter","at":"2026-11-11T03:00:00Z"}x`,
		"second num":  `{"v":1,"ref":"jolly-otter","at":"2026-11-11T03:00:00Z"} 1`,
		"wrong group": `{"v":1,"ref":"jolly-otter","group":"yes"}`,
		"empty file":  ``,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "monitor"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "monitor", "self.json"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if s, err := Read(dir); err == nil || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("read %+v, %v; want a refusal", s, err)
			}
		})
	}
}

func TestAssignmentRoundTrip(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)
	a := Assignment{At: at, Hosts: map[string]string{"shop.example.com": "g-0123456789abcdef0123", "blog.example.com": "g-fedcba9876543210fedc"}, Unknown: []string{"cold.example.com"}}
	if err := WriteAssignment(dir, a); err != nil {
		t.Fatal(err)
	}
	got, err := ReadAssignment(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.At.Equal(at) || !reflect.DeepEqual(got.Hosts, a.Hosts) || !reflect.DeepEqual(got.Unknown, a.Unknown) {
		t.Fatalf("read %+v, want %+v", got, a)
	}
	fi, err := os.Stat(filepath.Join(dir, "monitor", "verify-assign.json"))
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("assignment file: %v %v", fi, err)
	}
	// An empty assignment round-trips as empty, not as a refusal.
	empty := Assignment{At: at}
	if err := WriteAssignment(dir, empty); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadAssignment(dir); err != nil || len(got.Hosts) != 0 || len(got.Unknown) != 0 || !got.At.Equal(at) {
		t.Fatalf("empty assignment: %+v %v", got, err)
	}
	// A winner that is no reference is refused both ways.
	if err := WriteAssignment(dir, Assignment{At: at, Hosts: map[string]string{"shop.example.com": ""}}); err == nil {
		t.Fatal("wrote an empty winner")
	}
	if err := WriteAssignment(dir, Assignment{Hosts: map[string]string{}}); err == nil {
		t.Fatal("wrote an assignment with no time")
	}
	for name, body := range map[string]string{
		"version":    `{"v":2,"at":"2026-11-11T03:00:00Z","hosts":{}}`,
		"no time":    `{"v":1,"hosts":{}}`,
		"bad winner": `{"v":1,"at":"2026-11-11T03:00:00Z","hosts":{"shop.example.com":"a/b"}}`,
		"empty host": `{"v":1,"at":"2026-11-11T03:00:00Z","hosts":{"":"jolly-otter"}}`,
		"not json":   `[`,
		"trailing }": `{"v":1,"at":"2026-11-11T03:00:00Z","hosts":{},"unknown":[]}}`,
		"trailing ]": `{"v":1,"at":"2026-11-11T03:00:00Z","hosts":{},"unknown":[]}]`,
		"bad suffix": `{"v":1,"at":"2026-11-11T03:00:00Z","hosts":{},"unknown":[]}x`,
		"two values": `{"v":1,"at":"2026-11-11T03:00:00Z","hosts":{},"unknown":[]}{}`,
	} {
		t.Run(name, func(t *testing.T) {
			d := t.TempDir()
			_ = os.MkdirAll(filepath.Join(d, "monitor"), 0o755)
			if err := os.WriteFile(filepath.Join(d, "monitor", "verify-assign.json"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if a, err := ReadAssignment(d); err == nil {
				t.Fatalf("read %+v; want a refusal", a)
			}
		})
	}
}

// TestBoxSelfFailedWriteWithdrawsTheOldSelf: a write that fails leaves no
// self to read, never the previous one, so the drill refuses rather than
// publish under an old reference or the old group mode.
func TestBoxSelfFailedWriteWithdrawsTheOldSelf(t *testing.T) {
	old := Self{Ref: "g-0123456789abcdef0123", Group: true, At: selfAt}
	// A fixed order, and each case's hook restored on its own subtest's t,
	// so no injected failure outlives its case.
	for _, tc := range []struct {
		name string
		fail func(t *testing.T) Self
	}{
		// The new reference is refused before anything is written.
		{"refused ref", func(*testing.T) Self { return Self{Ref: "", At: selfAt} }},
		// The write itself fails (a full disk, say).
		{"write fails", func(t *testing.T) Self {
			was := write
			write = func(string, []byte) error { return errors.New("no space left on device") }
			t.Cleanup(func() { write = was })
			return Self{Ref: "jolly-otter", At: selfAt}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := Write(dir, old); err != nil {
				t.Fatal(err)
			}
			if err := Write(dir, tc.fail(t)); err == nil {
				t.Fatal("the replacement write succeeded")
			}
			if s, err := Read(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("after a failed write Read = %+v, %v; want os.ErrNotExist", s, err)
			}
		})
	}
}

func TestBoxSelfReadFresh(t *testing.T) {
	now := time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		at    time.Time
		fresh bool
	}{
		{"a minute old", now.Add(-time.Minute), true},
		{"at the limit", now.Add(-15 * time.Minute), true},
		{"past the limit", now.Add(-15*time.Minute - time.Second), false},
		{"twenty minutes old", now.Add(-20 * time.Minute), false},
		{"a minute ahead", now.Add(time.Minute), true},
		{"more than a minute ahead", now.Add(time.Minute + time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			want := Self{Ref: "jolly-otter", At: tc.at}
			if err := Write(dir, want); err != nil {
				t.Fatal(err)
			}
			got, err := ReadFresh(dir, now, 15*time.Minute)
			if tc.fresh && (err != nil || !sameSelf(got, want)) {
				t.Fatalf("ReadFresh = %+v, %v; want %+v", got, err, want)
			}
			if !tc.fresh && (!errors.Is(err, ErrStale) || got != (Self{})) {
				t.Fatalf("ReadFresh = %+v, %v; want ErrStale", got, err)
			}
		})
	}
	// A record with no time is stale; a missing one is still missing.
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "monitor"), 0o755)
	if err := os.WriteFile(SelfPath(dir), []byte(`{"v":1,"ref":"jolly-otter"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFresh(dir, now, 15*time.Minute); !errors.Is(err, ErrStale) {
		t.Fatalf("no time: %v, want ErrStale", err)
	}
	if _, err := ReadFresh(t.TempDir(), now, 15*time.Minute); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing: %v, want os.ErrNotExist", err)
	}
}

// TestBoxSelfStaleWhenWriteAndRemovalFail: when the monitor directory
// takes no write, neither the new record nor the old one's removal
// lands, and the old record stays readable. It is stale by then, so the
// drill (ReadFresh) refuses it.
func TestBoxSelfStaleWhenWriteAndRemovalFail(t *testing.T) {
	now := time.Now()
	old := Self{Ref: "g-0123456789abcdef0123", Group: true, At: now.Add(-20 * time.Minute)}
	check := func(t *testing.T, dir string, writeErr error) {
		t.Helper()
		if writeErr == nil {
			t.Fatal("the replacement write succeeded")
		}
		if s, err := ReadFresh(dir, now, 15*time.Minute); !errors.Is(err, ErrStale) {
			t.Fatalf("ReadFresh = %+v, %v; want ErrStale", s, err)
		}
	}
	t.Run("unwritable directory", func(t *testing.T) {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			t.Skip("root, or Windows, writes through a 0555 directory; the seam case covers it")
		}
		dir := t.TempDir()
		if err := Write(dir, old); err != nil {
			t.Fatal(err)
		}
		mon := filepath.Join(dir, "monitor")
		if err := os.Chmod(mon, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(mon, 0o755) })
		err := Write(dir, Self{Ref: "jolly-otter", At: now})
		if !strings.Contains(fmt.Sprint(err), "could not be removed") {
			t.Fatalf("write error %v does not report the failed removal", err)
		}
		if s, rerr := Read(dir); rerr != nil || !sameSelf(s, old) {
			t.Fatalf("the old record should still be there for this case to mean anything: %+v %v", s, rerr)
		}
		check(t, dir, err)
	})
	t.Run("removal fails through the seam", func(t *testing.T) {
		dir := t.TempDir()
		if err := Write(dir, old); err != nil {
			t.Fatal(err)
		}
		was, wasWrite := remove, write
		remove = func(string) error { return errors.New("read-only file system") }
		write = func(string, []byte) error { return errors.New("read-only file system") }
		t.Cleanup(func() { remove, write = was, wasWrite })
		check(t, dir, Write(dir, Self{Ref: "jolly-otter", At: now}))
	})
}

// TestReadStrictTakesExactlyOneValue: one JSON value and white space is
// read; anything after the value is refused (see the refusal cases above).
func TestReadStrictTakesExactlyOneValue(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "monitor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SelfPath(dir), []byte(" {\"v\":1,\"ref\":\"jolly-otter\",\"at\":\"2026-11-11T03:00:00Z\"}\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, err := Read(dir); err != nil || s.Ref != "jolly-otter" {
		t.Fatalf("one value with white space: %+v, %v", s, err)
	}
	if err := os.WriteFile(AssignmentPath(dir), []byte(`{"v":1,"at":"2026-11-11T03:00:00Z","hosts":{},"unknown":[]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAssignment(dir); err != nil {
		t.Fatalf("one assignment value: %v", err)
	}
}
