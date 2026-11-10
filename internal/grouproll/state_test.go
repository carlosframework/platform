//go:build linux || darwin

package grouproll

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// stateRoot returns a private state directory whose ancestors are checked
// only up to the test's own temporary directory: the machine's TMPDIR
// ancestry is not this package's to judge.
func stateRoot(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	// t.TempDir honours the umask, which may leave it group-writable.
	must(t, os.Chmod(base, 0o700))
	old := ancestorStop
	ancestorStop = base
	t.Cleanup(func() { ancestorStop = old })
	root := filepath.Join(base, "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func testConfig(t *testing.T) Config {
	t.Helper()
	c, err := ValidateConfig(baseConfig())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func groupDir(root string, c Config) string {
	sum := sha256.Sum256([]byte(c.GroupARN))
	return filepath.Join(root, hex.EncodeToString(sum[:])[:32])
}

func TestStateRefusesUnsafe(t *testing.T) {
	c := testConfig(t)
	cases := map[string]struct {
		setup func(t *testing.T, root string) string
		want  string
	}{
		"state dir 0755": {func(t *testing.T, root string) string {
			must(t, os.Chmod(root, 0o755))
			return root
		}, "state_dir"},
		"state dir missing": {func(t *testing.T, root string) string {
			return filepath.Join(root, "absent")
		}, "state_dir"},
		"state dir owned by another uid": {func(t *testing.T, root string) string {
			old := currentOwner
			currentOwner = func() int { return old() + 1 }
			t.Cleanup(func() { currentOwner = old })
			return root
		}, "state_dir"},
		"state dir is a symlink": {func(t *testing.T, root string) string {
			link := filepath.Join(filepath.Dir(root), "link")
			must(t, os.Symlink(root, link))
			return link
		}, "unsafe_state"},
		"symlinked ancestor": {func(t *testing.T, root string) string {
			link := filepath.Join(filepath.Dir(root), "link")
			must(t, os.Symlink(root, link))
			inner := filepath.Join(root, "inner")
			must(t, os.Mkdir(inner, 0o700))
			return filepath.Join(link, "inner")
		}, "unsafe_state"},
		"group-writable ancestor": {func(t *testing.T, root string) string {
			must(t, os.Chmod(root, 0o770))
			inner := filepath.Join(root, "inner")
			must(t, os.Mkdir(inner, 0o700))
			return inner
		}, "unsafe_state"},
		"world-writable sticky ancestor": {func(t *testing.T, root string) string {
			must(t, os.Chmod(root, 0o1777))
			inner := filepath.Join(root, "inner")
			must(t, os.Mkdir(inner, 0o700))
			return inner
		}, "unsafe_state"},
		"group directory 0755": {func(t *testing.T, root string) string {
			must(t, os.Mkdir(groupDir(root, c), 0o700))
			must(t, os.Chmod(groupDir(root, c), 0o755))
			return root
		}, "unsafe_state"},
		"group directory is a symlink": {func(t *testing.T, root string) string {
			other := filepath.Join(root, "other")
			must(t, os.Mkdir(other, 0o700))
			must(t, os.Symlink(other, groupDir(root, c)))
			return root
		}, "unsafe_state"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := tc.setup(t, stateRoot(t))
			s, err := OpenState(dir, c, false)
			if got := refusalKey(err); got != tc.want {
				t.Fatalf("OpenState = %v, %q; want %q", s, got, tc.want)
			}
		})
	}
}

func TestStateRefusesUnsafeFiles(t *testing.T) {
	c := testConfig(t)
	root := stateRoot(t)
	s, err := OpenState(root, c, false)
	if err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(s.Directory(), "active-v2.json")
	must(t, os.WriteFile(active, []byte(`{"transaction":"t"}`), 0o644))
	if _, err := s.ActiveID(); refusalKey(err) != "unsafe_state" {
		t.Fatalf("0644 active-v2.json: %v", err)
	}
	must(t, os.Remove(active))
	must(t, os.Symlink(filepath.Join(root, "elsewhere"), active))
	if _, err := s.ActiveID(); refusalKey(err) != "unsafe_state" {
		t.Fatalf("symlinked active-v2.json: %v", err)
	}
	must(t, os.Remove(active))
	must(t, os.WriteFile(filepath.Join(root, "x"), []byte(`{"transaction":"t"}`), 0o600))
	must(t, os.Link(filepath.Join(root, "x"), active))
	if _, err := s.ActiveID(); refusalKey(err) != "unsafe_state" {
		t.Fatalf("hard-linked active-v2.json: %v", err)
	}
	must(t, os.Remove(active))
	big := `{"transaction":"t","pad":"` + strings.Repeat("x", 65536) + `"}`
	must(t, os.WriteFile(active, []byte(big), 0o600))
	if _, err := s.ActiveID(); refusalKey(err) != "record" {
		t.Fatalf("oversized active-v2.json: %v", err)
	}
}

// TestStateIgnoresScriptFiles: V4. The script's files are invisible, and a
// .v2.jsonl without "format":2 is refused.
func TestStateIgnoresScriptFiles(t *testing.T) {
	c := testConfig(t)
	root := stateRoot(t)
	s, err := OpenState(root, c, false)
	if err != nil {
		t.Fatal(err)
	}
	script := chained(t, []map[string]any{{"kind": "begin", "transaction": "abc", "config": c.Map()}})
	must(t, os.WriteFile(filepath.Join(s.Directory(), "abc.jsonl"), script, 0o600))
	must(t, os.WriteFile(filepath.Join(s.Directory(), "active.json"), []byte(`{"transaction":"abc"}`), 0o600))
	if id, err := s.ActiveID(); err != nil || id != "" {
		t.Fatalf("ActiveID = %q, %v; want none", id, err)
	}
	if _, err := s.Load("abc", true); refusalKey(err) != "record" {
		t.Fatalf("Load of a script-only transaction: %v", err)
	}
	must(t, os.WriteFile(filepath.Join(s.Directory(), "abc.v2.jsonl"), script, 0o600))
	for _, readonly := range []bool{true, false} {
		if _, err := s.Load("abc", readonly); refusalKey(err) != "record" {
			t.Fatalf("Load of a header without format 2 (readonly=%v): %v", readonly, err)
		}
	}
	if _, err := s.ActiveID(); refusalKey(err) != "record" {
		t.Fatalf("ActiveID with a format-less .v2.jsonl: %v", err)
	}
}

func TestStateLifecycle(t *testing.T) {
	c := testConfig(t)
	root := stateRoot(t)
	s, err := OpenState(root, c, false)
	if err != nil {
		t.Fatal(err)
	}
	if s.Directory() != groupDir(root, c) {
		t.Fatalf("Directory = %s", s.Directory())
	}
	header := Header{Transaction: "tx-1", IID: "i-0123456789abcdef0", New: strings.Repeat("b", 64), AttendedBy: "op"}
	if _, err := s.Create(header); refusalKey(err) != "active" {
		t.Fatalf("Create without the lock: %v", err)
	}
	if err := s.Finish(); refusalKey(err) != "busy" {
		t.Fatalf("Finish without the lock: %v", err)
	}
	unlock, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	j, err := s.Create(header)
	if err != nil {
		t.Fatal(err)
	}
	begin := j.Rows()[0]
	if begin["kind"] != "begin" || begin["format"] != int64(2) || begin["transaction"] != "tx-1" ||
		begin["new"] != header.New || begin["attended_by"] != "op" || begin["iid"] != header.IID {
		t.Fatalf("begin = %#v", begin)
	}
	if _, ok := begin["header"]; ok {
		t.Fatal("roll header carries a kind")
	}
	if _, err := j.Add("intent", map[string]any{"at_ms": int64(5), "op": "describe"}); err != nil {
		t.Fatal(err)
	}
	j.Close()
	if id, err := s.ActiveID(); err != nil || id != "tx-1" {
		t.Fatalf("ActiveID = %q, %v", id, err)
	}
	if _, err := s.Create(Header{Transaction: "tx-2"}); refusalKey(err) != "active" {
		t.Fatalf("second Create: %v", err)
	}
	for _, readonly := range []bool{true, false} {
		l, err := s.Load("tx-1", readonly)
		if err != nil {
			t.Fatalf("Load(readonly=%v): %v", readonly, err)
		}
		if len(l.Rows()) != 2 {
			t.Fatalf("rows = %d", len(l.Rows()))
		}
		l.Close()
	}
	if _, err := s.Load("../tx-1", true); refusalKey(err) != "record" {
		t.Fatalf("Load of a bad id: %v", err)
	}
	other := testConfig(t)
	other.Bucket = "other-bucket"
	so, err := OpenState(root, other, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := so.Load("tx-1", true); refusalKey(err) != "scope" {
		t.Fatalf("Load under another config: %v", err)
	}

	// A depart header's kind moves under "header", as the script does.
	l, err := s.Load("tx-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Add("done", map[string]any{"outcome": "ok"}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if err := s.Finish(); err != nil {
		t.Fatal(err)
	}
	if id, err := s.ActiveID(); err != nil || id != "" {
		t.Fatalf("ActiveID after Finish = %q, %v", id, err)
	}
	d, err := s.Create(Header{Kind: "replace", Transaction: "tx-2", IID: "i-0123456789abcdef0", AttendedBy: "op"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	h := d.Rows()[0]
	if hk, _ := h["header"].(map[string]any); hk["kind"] != "replace" {
		t.Fatalf("depart begin = %#v", h)
	}
	if _, ok := h["new"]; ok {
		t.Fatalf("depart begin carries new: %#v", h)
	}

	// The small state files.
	if err := s.Write(s.DivergencePath(), map[string]any{"transaction": "tx-2", "phase": "Pending:Wait"}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Read(s.DivergencePath())
	if err != nil || v.(map[string]any)["phase"] != "Pending:Wait" {
		t.Fatalf("Read = %#v, %v", v, err)
	}
	if filepath.Base(s.ObservationPath()) != "provider-observation.json" || filepath.Base(s.DivergencePath()) != "provider-divergence.json" {
		t.Fatal("state file names")
	}
	p, err := s.CreatePlanLog()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if base := filepath.Base(p.Path()); !strings.HasPrefix(base, "plan-") || !strings.HasSuffix(base, ".log") || len(base) != len("plan-")+32+len(".log") {
		t.Fatalf("plan log %s", base)
	}
	unlock()
	if err := s.Write(s.DivergencePath(), map[string]any{}); refusalKey(err) != "busy" {
		t.Fatalf("Write without the lock: %v", err)
	}
}

func TestStateReadonlyCreatesNothing(t *testing.T) {
	c := testConfig(t)
	root := stateRoot(t)
	if _, err := OpenState(root, c, true); refusalKey(err) != "record" {
		t.Fatalf("readonly OpenState without a group directory: %v", err)
	}
	if _, err := os.Lstat(groupDir(root, c)); !os.IsNotExist(err) {
		t.Fatalf("readonly OpenState created the group directory: %v", err)
	}
}

func TestResolveStateDir(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"xdg", map[string]string{"XDG_STATE_HOME": "/x/state", "HOME": "/home/op"}, "/x/state/carlos/group"},
		{"home", map[string]string{"HOME": "/home/op"}, "/home/op/.local/state/carlos/group"},
		{"empty xdg", map[string]string{"XDG_STATE_HOME": "", "HOME": "/home/op"}, "/home/op/.local/state/carlos/group"},
		{"relative xdg is ignored", map[string]string{"XDG_STATE_HOME": "rel", "HOME": "/home/op"}, "/home/op/.local/state/carlos/group"},
	}
	for _, tc := range cases {
		got, err := ResolveStateDir(env(tc.env))
		if err != nil || got != tc.want {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	for name, e := range map[string]map[string]string{
		"empty home":            {"HOME": ""},
		"unset home":            {},
		"relative home":         {"HOME": "home/op"},
		"relative xdg, no home": {"XDG_STATE_HOME": "rel"},
	} {
		if _, err := ResolveStateDir(env(e)); refusalKey(err) != "unsafe_state" {
			t.Errorf("%s: %v, want unsafe_state", name, err)
		}
	}
}

// TestLockRefusesSecondWriter: a second Lock in another process is busy.
func TestLockRefusesSecondWriter(t *testing.T) {
	if dir := os.Getenv("GROUPROLL_LOCK_HELPER"); dir != "" {
		ancestorStop = os.Getenv("GROUPROLL_LOCK_STOP")
		s, err := OpenState(dir, testConfig(t), false)
		if err != nil {
			os.Stdout.WriteString("open:" + refusalKey(err))
			return
		}
		unlock, err := s.Lock()
		if err != nil {
			os.Stdout.WriteString("lock:" + refusalKey(err))
			return
		}
		unlock()
		os.Stdout.WriteString("lock:acquired")
		return
	}
	c := testConfig(t)
	root := stateRoot(t)
	s, err := OpenState(root, c, false)
	if err != nil {
		t.Fatal(err)
	}
	second := func() string {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLockRefusesSecondWriter$")
		cmd.Env = append(os.Environ(), "GROUPROLL_LOCK_HELPER="+root, "GROUPROLL_LOCK_STOP="+ancestorStop)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("helper: %v: %s", err, out)
		}
		s := string(out)
		if i := strings.Index(s, "lock:"); i >= 0 {
			s = s[i:]
		}
		if i := strings.IndexAny(s, "\n"); i >= 0 {
			s = s[:i]
		}
		return strings.TrimSuffix(s, "PASS")
	}
	unlock, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if got := second(); got != "lock:busy" {
		t.Fatalf("second writer while held: %q", got)
	}
	unlock()
	if got := second(); got != "lock:acquired" {
		t.Fatalf("second writer after release: %q", got)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
