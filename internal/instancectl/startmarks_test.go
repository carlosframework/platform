package instancectl

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// markWitness wraps a fake systemctl: at each start verb it notes, per unit
// named, whether that unit's mark existed when systemd was asked.
type markWitness struct {
	dir  string
	next func(context.Context, ...string) (string, error)
	mu   sync.Mutex
	seen map[string][]bool
}

func (m *markWitness) run(ctx context.Context, args ...string) (string, error) {
	if len(args) > 0 && startVerbs[args[0]] {
		m.mu.Lock()
		if m.seen == nil {
			m.seen = map[string][]bool{}
		}
		for _, u := range args[1:] {
			_, err := os.Stat(filepath.Join(m.dir, u))
			m.seen[u] = append(m.seen[u], err == nil)
		}
		m.mu.Unlock()
	}
	return m.next(ctx, args...)
}

func (m *markWitness) marked(t *testing.T, unit string, want ...bool) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	got := m.seen[unit]
	if len(got) != len(want) {
		t.Fatalf("%s: started %d times %v, want %v", unit, len(got), got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: marked at each start %v, want %v", unit, got, want)
		}
	}
}

// marksBox is a control service whose systemctl is wrapped as production
// wraps it (guardStarts), with a marks directory as control's start-up
// leaves it.
func marksDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "started")
	if err := EnsureStartMarks(dir); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("marks dir: %v %v", fi, err)
	}
	return dir
}

// Every start verb marks the instance units it names, before systemd is
// asked; nothing else is marked, and a stop marks nothing.
func TestGuardStartsMarksInstanceStarts(t *testing.T) {
	dir := marksDir(t)
	ctl := &fakeCtl{}
	w := &markWitness{dir: dir, next: ctl.run}
	s := &Server{StartMarks: dir, Logf: t.Logf}
	s.Systemctl = s.guardStarts(w.run)
	ctx := context.Background()
	unit := `carlos-instance@bill\x2d2.example.com.service`
	seed := `carlos-instance-seed@bill\x2d2.example.com.service`
	for _, args := range [][]string{
		{"stop", unit},
		{"start", "carlos-instances.slice"},
		{"start", unit},
		{"try-restart", seed},
		{"start", "--no-block", "--", unit},
	} {
		if _, err := s.Systemctl(ctx, args...); err != nil {
			t.Fatal(args, err)
		}
	}
	w.marked(t, unit, true, true)
	w.marked(t, seed, true)
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, " ") != seed+" "+unit {
		t.Fatalf("marks %v", names)
	}
}

// A mark that cannot be written refuses the start: systemctl would report
// the skipped start as a success.
func TestUnwritableMarkRefusesTheStart(t *testing.T) {
	dir := marksDir(t)
	ctl := &fakeCtl{}
	s := &Server{StartMarks: dir, Logf: t.Logf}
	s.Systemctl = s.guardStarts(ctl.run)
	unit := "carlos-instance@a.example.com.service"
	// A directory where the mark goes: the open fails as a full or
	// read-only /run would.
	if err := os.Mkdir(filepath.Join(dir, unit), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Systemctl(context.Background(), "start", unit); err == nil || !strings.Contains(err.Error(), "start marks") {
		t.Fatalf("start with an unwritable mark: %v", err)
	}
	if ctl.count(unit) != 0 {
		t.Fatal("systemd was asked")
	}
}

// (b) After a boot, or before this service first runs, there is no marks
// directory: every start passes the units' second condition, and nothing
// is marked (a start must not create the directory, or it would switch
// the check on for every unit started before).
func TestNoMarksDirMarksNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "started")
	ctl := &fakeCtl{}
	s := &Server{StartMarks: dir, Logf: t.Logf}
	s.Systemctl = s.guardStarts(ctl.run)
	if _, err := s.Systemctl(context.Background(), "start", "carlos-instance@a.example.com.service"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("marks dir: %v", err)
	}
}

// Every unit template bound to the edge, but the drain, starts only when
// marked, with the directory as the switch; and the edge's start forgets
// the marks, as root, before anything bound to it can start.
func TestEdgeBoundTemplatesStartOnlyWhenMarked(t *testing.T) {
	units := filepath.Join("..", "host", "units")
	entries, err := os.ReadDir(units)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"ConditionPathExists=|" + StartMarksDir + "/%n",
		"ConditionPathExists=|!" + StartMarksDir,
	}
	n := 0
	for _, e := range entries {
		lines := unitLines(t, filepath.Join(units, e.Name()))
		if !lines["BindsTo=carlos-edge.service"] || e.Name() == "carlos-edge-drain.service" {
			continue
		}
		n++
		if !strings.HasPrefix(e.Name(), startMarkPrefix) {
			t.Errorf("%s is bound to the edge but is not marked by this service (%s*)", e.Name(), startMarkPrefix)
		}
		for _, l := range want {
			if !lines[l] {
				t.Errorf("%s lacks %s", e.Name(), l)
			}
		}
	}
	if n < 12 {
		t.Fatalf("found %d edge-bound templates", n)
	}
	if !unitLines(t, filepath.Join(units, "carlos-edge.service"))["ExecStartPre=-+/usr/bin/find "+StartMarksDir+" -mindepth 1 -maxdepth 1 -delete"] {
		t.Error("carlos-edge.service does not reset the marks at its start")
	}
}

func unitLines(t *testing.T, path string) map[string]bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines[strings.TrimSpace(sc.Text())] = true
	}
	return lines
}

// edgeStartForgets is carlos-edge.service's ExecStartPre= (the unit line
// TestEdgeBoundTemplatesStartOnlyWhenMarked pins): every entry goes, the
// directory stays.
func edgeStartForgets(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

// The egress asserter's try-restarts start instance units with a systemctl
// of its own; bindEgressFence marks them as guardStarts marks control's.
func TestEgressRestartsAreMarked(t *testing.T) {
	dir := marksDir(t)
	w := &markWitness{dir: dir, next: func(context.Context, ...string) (string, error) { return "", nil }}
	s := &Server{StartMarks: dir, Egress: &EgressAsserter{Systemctl: w.run}}
	s.bindEgressFence()
	unit := "carlos-instance@a.service"
	if _, err := s.Egress.Systemctl(context.Background(), "try-restart", unit); err != nil {
		t.Fatal(err)
	}
	w.marked(t, unit, true)
}

// A generation's mark goes with its files: generation numbers are never
// reused, so a box that deploys all day does not pile marks up. A host
// unit's mark, which its next start reuses, stays.
func TestGenerationMarksGoWithTheirFiles(t *testing.T) {
	dir := marksDir(t)
	s := &Server{StartMarks: dir}
	host := "shop.example.com"
	keep := RootfsUnitName(RoleRun, host)
	if err := markStarts(dir, []string{"start", keep}); err != nil {
		t.Fatal(err)
	}
	for n := uint64(1); n <= 50; n++ {
		gen, rootfs := GenUnitName(host, n), RootfsGenUnitName(host, n)
		if err := markStarts(dir, []string{"start", gen, rootfs}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.removeGenFiles(gen); err != nil {
			t.Fatal(err)
		}
		if _, err := s.removeRootfsGenFiles(rootfs); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != keep {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("marks left after 50 generations: %v, want only %s", names, keep)
	}
}
