//go:build linux

package managedboot

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// holdWire is a signed hold for a's identity carrying holdID.
func (a admissionRoot) holdWire(t *testing.T, holdID string) []byte {
	t.Helper()
	w, err := SignHold(a.priv, HoldRecord{Schema: 1, Kind: HoldKind, Fleet: a.id.Fleet, Label: a.id.Label, Op: a.id.Op,
		HoldID: holdID, DrainStart: 1700000000000000000, IssuedAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// snapshot is every name and byte in the admission directory.
func (a admissionRoot) snapshot(t *testing.T) string {
	t.Helper()
	dir := a.path(RootAdmissionDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out = append(out, e.Name()+"="+string(b))
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func (a admissionRoot) held(t *testing.T) (string, bool, error) {
	t.Helper()
	return RootHoldAs(a.root, a.owner)
}

// failFsync makes the nth fsync from now (1-based) and, when sticky, every
// later one fail; it returns a func that clears the hook.
func failFsync(t *testing.T, n int, sticky bool) func() {
	t.Helper()
	var calls atomic.Int32
	holdFsync = func(fd int) error {
		c := int(calls.Add(1))
		if c == n || (sticky && c > n) {
			return errors.New("injected fsync failure")
		}
		return realFsync(fd)
	}
	clear := func() { holdFsync = realFsync }
	t.Cleanup(clear)
	return clear
}

var (
	holdA = strings.Repeat("a", 64)
	holdB = strings.Repeat("b", 64)
)

// TestCommitHold (managed fleets 2c-lite Task 1, rule 21): root's hold
// commit against a fake root the test owns.
func TestCommitHold(t *testing.T) {
	t.Run("commit, second hold keeps the first", func(t *testing.T) {
		a := newAdmissionRoot(t)
		if id, held, err := a.held(t); id != "" || held || err != nil {
			t.Fatalf("before: %q %v %v", id, held, err)
		}
		id, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner)
		if err != nil || id != holdA {
			t.Fatalf("commit: %q %v", id, err)
		}
		for _, p := range []string{HoldPath, HeldMarker} {
			st, err := os.Lstat(a.path(p))
			if err != nil || st.Mode().Perm() != 0o600 || !st.Mode().IsRegular() {
				t.Fatalf("%s: %v %v", p, st, err)
			}
		}
		if id, held, err := a.held(t); id != holdA || !held || err != nil {
			t.Fatalf("RootHold: %q %v %v", id, held, err)
		}
		before, _ := os.ReadFile(a.path(HoldPath))
		id, err = CommitHoldAs(a.root, a.holdWire(t, holdB), a.owner)
		if err != nil || id != holdA {
			t.Fatalf("second hold: %q %v, want the first id", id, err)
		}
		after, _ := os.ReadFile(a.path(HoldPath))
		if !bytes.Equal(before, after) {
			t.Fatal("a second hold rewrote hold.json")
		}
		if id, _, _ := a.held(t); id != holdA {
			t.Fatalf("RootHold after a second hold: %q", id)
		}
	})
	t.Run("refusals write nothing", func(t *testing.T) {
		a := newAdmissionRoot(t)
		_, foreign, _ := ed25519.GenerateKey(nil)
		rec := HoldRecord{Schema: 1, Kind: HoldKind, Fleet: a.id.Fleet, Label: a.id.Label, Op: a.id.Op, HoldID: holdA,
			DrainStart: 1, IssuedAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
		sign := func(priv ed25519.PrivateKey, f func(r *HoldRecord)) []byte {
			r := rec
			f(&r)
			w, err := SignHold(priv, r)
			if err != nil {
				t.Fatal(err)
			}
			return w
		}
		before := a.snapshot(t)
		for name, w := range map[string][]byte{
			"wrong key":     sign(foreign, func(*HoldRecord) {}),
			"unsigned":      []byte(`{"fleet":"shop","label":"box-1"}`),
			"another label": sign(a.priv, func(r *HoldRecord) { r.Label = "box-9" }),
			"another op":    sign(a.priv, func(r *HoldRecord) { r.Op = strings.Repeat("e", 32) }),
			"another fleet": sign(a.priv, func(r *HoldRecord) { r.Fleet = "other" }),
		} {
			if _, err := CommitHoldAs(a.root, w, a.owner); !errors.Is(err, ErrAdmissionRefused) {
				t.Errorf("%s: %v, want refused", name, err)
			}
			if got := a.snapshot(t); got != before {
				t.Fatalf("%s wrote into the admission directory:\n%s", name, got)
			}
		}
		if id, held, err := a.held(t); id != "" || held || err != nil {
			t.Fatalf("after refusals: %q %v %v", id, held, err)
		}
	})
	t.Run("byo", func(t *testing.T) {
		a := newAdmissionRoot(t)
		byo := t.TempDir()
		if _, err := CommitHoldAs(byo, a.holdWire(t, holdA), a.owner); !errors.Is(err, ErrAdmissionRefused) {
			t.Fatalf("BYO commit: %v", err)
		}
		if id, held, err := RootHoldAs(byo, a.owner); id != "" || held || err != nil {
			t.Fatalf("BYO RootHold: %q %v %v", id, held, err)
		}
		if entries, _ := os.ReadDir(byo); len(entries) != 0 {
			t.Fatalf("BYO commit wrote %v", entries)
		}
	})
	t.Run("not root", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("runs unprivileged only; the root runner covers root")
		}
		a := newAdmissionRoot(t)
		if _, err := CommitHold(a.root, a.holdWire(t, holdA)); !errors.Is(err, ErrAdmissionRefused) {
			t.Fatalf("CommitHold as non-root: %v", err)
		}
	})
	t.Run("cut between record and marker", func(t *testing.T) {
		a := newAdmissionRoot(t)
		clear := failFsync(t, 2, false) // the directory fsync after the rename
		if id, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner); err == nil || id != "" || errors.Is(err, ErrAdmissionRefused) {
			t.Fatalf("cut commit: %q %v, want I/O and no id", id, err)
		}
		clear()
		if _, err := os.Lstat(a.path(HoldPath)); err != nil {
			t.Fatalf("the cut left no record: %v", err)
		}
		if id, held, err := a.held(t); id != "" || held || err != nil {
			t.Fatalf("record without marker: %q %v %v", id, held, err)
		}
		if id, err := CommitHoldAs(a.root, a.holdWire(t, holdB), a.owner); err != nil || id != holdA {
			t.Fatalf("replay: %q %v, want the first id", id, err)
		}
		if id, held, err := a.held(t); id != holdA || !held || err != nil {
			t.Fatalf("after replay: %q %v %v", id, held, err)
		}
	})
	forgeries := map[string]func(t *testing.T, a admissionRoot){
		"held without hold.json": func(t *testing.T, a admissionRoot) {
			if err := os.Remove(a.path(HoldPath)); err != nil {
				t.Fatal(err)
			}
		},
		"symlink at held": func(t *testing.T, a admissionRoot) {
			p := a.path(HeldMarker)
			_ = os.Rename(p, p+".real")
			_ = os.Symlink("held.real", p)
		},
		"dangling symlink at held": func(t *testing.T, a admissionRoot) {
			p := a.path(HeldMarker)
			_ = os.Remove(p)
			_ = os.Symlink("nowhere", p)
		},
		"symlink at hold.json": func(t *testing.T, a admissionRoot) {
			p := a.path(HoldPath)
			_ = os.Rename(p, p+".real")
			_ = os.Symlink("hold.json.real", p)
		},
		"held mode 0644":      func(t *testing.T, a admissionRoot) { _ = os.Chmod(a.path(HeldMarker), 0o644) },
		"hold.json mode 0644": func(t *testing.T, a admissionRoot) { _ = os.Chmod(a.path(HoldPath), 0o644) },
		"held second link": func(t *testing.T, a admissionRoot) {
			_ = os.Link(a.path(HeldMarker), a.path(RootAdmissionDir+"/second"))
		},
		"hold.json altered": func(t *testing.T, a admissionRoot) {
			_ = os.WriteFile(a.path(HoldPath), []byte(`{"payload":"","sig":""}`), 0o600)
		},
	}
	for name, forge := range forgeries {
		t.Run(name, func(t *testing.T) {
			a := newAdmissionRoot(t)
			if _, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner); err != nil {
				t.Fatal(err)
			}
			forge(t, a)
			if id, held, err := a.held(t); id != "" || !held || err == nil {
				t.Fatalf("RootHold over a forgery: %q %v %v", id, held, err)
			}
			if id, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner); id != "" || !errors.Is(err, ErrAdmissionRefused) {
				t.Fatalf("CommitHold over a forgery: %q %v, want refused", id, err)
			}
		})
	}
	t.Run("held without hold.json on a fresh root", func(t *testing.T) {
		a := newAdmissionRoot(t)
		if err := os.WriteFile(a.path(HeldMarker), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if id, held, err := a.held(t); id != "" || !held || err == nil {
			t.Fatalf("marker without record: %q %v %v", id, held, err)
		}
		if _, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner); !errors.Is(err, ErrAdmissionRefused) {
			t.Fatalf("commit over a marker without record: %v", err)
		}
		if _, err := os.Lstat(a.path(HoldPath)); err == nil {
			t.Fatal("commit wrote a record beside an untrusted marker")
		}
	})
	// Durability (Astra r4 P1-3): an fsync failing before each of the four
	// fsyncs of a fresh commit (record file, directory after the rename,
	// marker, directory after the marker) leaves no id anywhere until those
	// fsyncs succeed.
	for n := 1; n <= 4; n++ {
		t.Run("fsync "+string(rune('0'+n)), func(t *testing.T) {
			a := newAdmissionRoot(t)
			clear := failFsync(t, n, true)
			if id, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner); err == nil || id != "" || errors.Is(err, ErrAdmissionRefused) {
				t.Fatalf("commit: %q %v, want I/O and no id", id, err)
			}
			if id, _, _ := a.held(t); id != "" {
				t.Fatalf("RootHold reported %q while fsyncs fail", id)
			}
			if id, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner); err == nil || id != "" {
				t.Fatalf("replay while fsyncs fail: %q %v", id, err)
			}
			clear()
			_, markerErr := os.Lstat(a.path(HeldMarker))
			id, held, err := a.held(t)
			switch {
			case markerErr == nil && (id != holdA || !held || err != nil):
				t.Fatalf("existing marker, fsyncs clear: %q %v %v", id, held, err)
			case markerErr != nil && (id != "" || held || err != nil):
				t.Fatalf("no marker: %q %v %v", id, held, err)
			}
			if id, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner); err != nil || id != holdA {
				t.Fatalf("replay: %q %v", id, err)
			}
			if id, held, err := a.held(t); id != holdA || !held || err != nil {
				t.Fatalf("after replay: %q %v %v", id, held, err)
			}
		})
	}
}

// TestCommitHoldLocked: the one hold lock. A RootHoldAs that starts while
// a commit is part way (blocked before each of its fsyncs) waits for the
// commit and never reports an id before it; concurrent commits and reads
// agree on one id.
func TestCommitHoldLocked(t *testing.T) {
	for n := 1; n <= 4; n++ {
		a := newAdmissionRoot(t)
		reached, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		holdFsync = func(fd int) error {
			if int(calls.Add(1)) == n {
				close(reached)
				<-release
			}
			return realFsync(fd)
		}
		committed := make(chan string, 1)
		go func() {
			id, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner)
			if err != nil {
				t.Error(err)
			}
			committed <- id
		}()
		<-reached
		read := make(chan string, 1)
		go func() {
			id, _, _ := RootHoldAs(a.root, a.owner)
			read <- id
		}()
		select {
		case id := <-read:
			t.Fatalf("step %d: RootHold answered %q while a commit held the lock", n, id)
		case <-time.After(100 * time.Millisecond):
		}
		close(release)
		if id := <-committed; id != holdA {
			t.Fatalf("step %d: commit %q", n, id)
		}
		if id := <-read; id != holdA {
			t.Fatalf("step %d: the waiting read answered %q", n, id)
		}
		holdFsync = realFsync
	}
	a := newAdmissionRoot(t)
	var wg sync.WaitGroup
	var commits sync.Map
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			id, err := CommitHoldAs(a.root, a.holdWire(t, strings.Repeat(string(rune('a'+i)), 64)), a.owner)
			if err != nil {
				t.Error(err)
			}
			commits.Store(id, true)
		}(i)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				id, held, err := RootHoldAs(a.root, a.owner)
				if err != nil || (held != (id != "")) {
					t.Errorf("read: %q %v %v", id, held, err)
				}
			}
		}()
	}
	wg.Wait()
	n := 0
	commits.Range(func(any, any) bool { n++; return true })
	if n != 1 {
		t.Fatalf("concurrent commits returned %d different ids", n)
	}
}

// TestAdmissionDropInHeld (managedboot half): the two-condition body and
// the coverage check root makes before it commits a hold.
func TestAdmissionDropInHeld(t *testing.T) {
	if want := "[Unit]\nConditionPathExists=" + AdmittedMarker + "\nConditionPathExists=!" + HeldMarker + "\n"; AdmissionDropIn != want {
		t.Fatalf("AdmissionDropIn = %q", AdmissionDropIn)
	}
	a := newAdmissionRoot(t)
	unitDir := a.path("etc/systemd/system")
	for _, d := range []string{"etc/systemd", "etc/systemd/system"} {
		if err := os.Mkdir(a.path(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(unit, body string, mode os.FileMode) {
		t.Helper()
		dir := filepath.Join(unitDir, unit+".d")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, AdmissionDropInName)
		_ = os.Remove(p) // a link left by an earlier case
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	required := []string{"carlos-app@.service", "carlos-instance@.service", "shop-api.service"}
	for _, u := range required {
		write(u, AdmissionDropIn, 0o644)
	}
	if err := AdmissionDropInsCurrent(a.root, a.owner, required); err != nil {
		t.Fatalf("all current: %v", err)
	}
	old := "[Unit]\nConditionPathExists=" + AdmittedMarker + "\n"
	cases := map[string]func(){
		"old one-line body": func() { write("carlos-instance@.service", old, 0o644) },
		"template missing":  func() { _ = os.RemoveAll(filepath.Join(unitDir, "carlos-app@.service.d")) },
		"named unit missing": func() {
			_ = os.Remove(filepath.Join(unitDir, "shop-api.service.d", AdmissionDropInName))
		},
		"group writable": func() { write("carlos-app@.service", AdmissionDropIn, 0o664) },
		"mode 0600":      func() { write("carlos-app@.service", AdmissionDropIn, 0o600) },
		"another stale":  func() { write("carlos-demo-build@.service", old, 0o644) },
		"symlinked drop-in": func() {
			p := filepath.Join(unitDir, "carlos-app@.service.d", AdmissionDropInName)
			_ = os.Rename(p, p+".real")
			_ = os.Symlink(AdmissionDropInName+".real", p)
		},
		// Astra r1 P1-1: an instance's drop-in directory linked to a
		// directory holding the old body. systemd follows the link and the
		// instance's same-named drop-in beats the template's.
		"linked instance directory": func() {
			stale := a.path("etc/stale-dropins")
			_ = os.MkdirAll(stale, 0o755)
			_ = os.WriteFile(filepath.Join(stale, AdmissionDropInName), []byte(old), 0o644)
			_ = os.Symlink(stale, filepath.Join(unitDir, "carlos-instance@shop.service.d"))
		},
		"dangling linked directory": func() {
			_ = os.Symlink(a.path("etc/nowhere"), filepath.Join(unitDir, "carlos-instance@shop.service.d"))
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			for _, u := range required {
				write(u, AdmissionDropIn, 0o644)
			}
			_ = os.RemoveAll(filepath.Join(unitDir, "carlos-demo-build@.service.d"))
			_ = os.Remove(filepath.Join(unitDir, "carlos-instance@shop.service.d"))
			breakIt()
			err := AdmissionDropInsCurrent(a.root, a.owner, required)
			if err == nil {
				t.Fatal("passed")
			}
		})
	}
	_ = os.Remove(filepath.Join(unitDir, "carlos-instance@shop.service.d"))
	if err := AdmissionDropInsCurrent(a.root, a.owner, nil); err == nil {
		t.Fatal("an empty required set passed")
	}
	// The error names the unit.
	for _, u := range required {
		write(u, AdmissionDropIn, 0o644)
	}
	write("carlos-instance@.service", old, 0o644)
	if err := AdmissionDropInsCurrent(a.root, a.owner, required); err == nil || !strings.Contains(err.Error(), "carlos-instance@.service") {
		t.Fatalf("error does not name the unit: %v", err)
	}
}

// TestCheckHold (review fix, Astra P2-2 / Fable P2-1): the door's no-write
// check refuses exactly what CommitHoldAs refuses on the merits and writes
// nothing.
func TestCheckHold(t *testing.T) {
	a := newAdmissionRoot(t)
	_, foreign, _ := ed25519.GenerateKey(nil)
	rec := HoldRecord{Schema: 1, Kind: HoldKind, Fleet: a.id.Fleet, Label: a.id.Label, Op: a.id.Op, HoldID: holdA,
		DrainStart: 1, IssuedAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	sign := func(priv ed25519.PrivateKey, f func(r *HoldRecord)) []byte {
		r := rec
		f(&r)
		w, err := SignHold(priv, r)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	before := a.snapshot(t)
	if err := CheckHoldAs(a.root, a.holdWire(t, holdA), a.owner); err != nil {
		t.Fatalf("a good hold: %v", err)
	}
	for name, w := range map[string][]byte{
		"bad signature": sign(foreign, func(*HoldRecord) {}),
		"wrong op":      sign(a.priv, func(r *HoldRecord) { r.Op = strings.Repeat("e", 32) }),
		"wrong label":   sign(a.priv, func(r *HoldRecord) { r.Label = "box-9" }),
		"unsigned":      []byte(`{}`),
	} {
		if err := CheckHoldAs(a.root, w, a.owner); !errors.Is(err, ErrAdmissionRefused) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}
	if err := CheckHoldAs(t.TempDir(), a.holdWire(t, holdA), a.owner); !errors.Is(err, ErrAdmissionRefused) {
		t.Errorf("BYO: %v, want refused", err)
	}
	if a.snapshot(t) != before {
		t.Fatal("CheckHold wrote into the admission directory")
	}
}

// TestRootHeldMarker: the cheap held answer every root door answer
// carries. BYO is not held; a managed box is held exactly when the marker
// is there, a doubtful marker is held with an error, and it makes no fsync.
func TestRootHeldMarker(t *testing.T) {
	a := newAdmissionRoot(t)
	if held, err := RootHeldMarkerAs(t.TempDir(), a.owner); held || err != nil {
		t.Fatalf("BYO: %v %v", held, err)
	}
	if held, err := RootHeldMarkerAs(a.root, a.owner); held || err != nil {
		t.Fatalf("unheld: %v %v", held, err)
	}
	if _, err := CommitHoldAs(a.root, a.holdWire(t, holdA), a.owner); err != nil {
		t.Fatal(err)
	}
	failFsync(t, 1, true)
	if held, err := RootHeldMarkerAs(a.root, a.owner); !held || err != nil {
		t.Fatalf("held (with every fsync failing): %v %v", held, err)
	}
	p := a.path(HeldMarker)
	_ = os.Rename(p, p+".real")
	_ = os.Symlink("held.real", p)
	if held, err := RootHeldMarkerAs(a.root, a.owner); !held || err == nil {
		t.Fatalf("a link at held: %v %v", held, err)
	}
}
