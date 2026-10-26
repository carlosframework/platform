//go:build linux

package activator

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
)

// filesTree makes a files directory holding files (name to content), and
// returns its path.
func filesTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "shop.example.com")
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func mustDigest(t *testing.T, filesDir, envFile string) string {
	t.Helper()
	d, err := treeDigest(filesDir, envFile)
	if err != nil || d == "" {
		t.Fatalf("treeDigest(%s, %s) = %q, %v", filesDir, envFile, d, err)
	}
	return d
}

// nextTick waits out the kernel's coarse timestamp granularity, so a
// change made next gets a ctime different from the last one.
func nextTick() { time.Sleep(20 * time.Millisecond) }

func TestTreeDigestStableAndSeesChmod(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent")
	a, _ := treeDigest(absent, "")
	b, _ := treeDigest(absent, "")
	if a != b {
		t.Fatal("absent dir unstable")
	}
	dir := filesTree(t, map[string]string{"report.token": "x"})
	before, _ := treeDigest(dir, "")
	if err := os.Chmod(filepath.Join(dir, "report.token"), 0o640); err != nil {
		t.Fatal(err)
	}
	if after, _ := treeDigest(dir, ""); after == before {
		t.Fatal("chmod not seen")
	}
}

func TestTreeDigestAbsentDirStable(t *testing.T) {
	root := t.TempDir()
	absent := filepath.Join(root, "shop.example.com")
	env := filepath.Join(root, "shop.example.com.env")
	a, b := mustDigest(t, absent, env), mustDigest(t, absent, env)
	if a != b {
		t.Fatalf("absent dir unstable: %s, %s", a, b)
	}
	// Absent is its own state: not the same as an empty directory, and
	// the env file still counts beside it.
	if err := os.WriteFile(env, []byte("K=v\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withEnv := mustDigest(t, absent, env)
	if withEnv == a {
		t.Fatal("env file not seen beside an absent files dir")
	}
	if mustDigest(t, absent, env) != withEnv {
		t.Fatal("absent dir with an env file unstable")
	}
	if err := os.Mkdir(absent, 0o755); err != nil {
		t.Fatal(err)
	}
	if mustDigest(t, absent, env) == withEnv {
		t.Fatal("an empty dir hashes as an absent one")
	}
}

func TestTreeDigestSeesEveryChange(t *testing.T) {
	// Each change gets a fresh tree, so no change depends on another.
	for name, change := range map[string]func(dir, env string){
		"write, same size": func(dir, env string) { os.WriteFile(filepath.Join(dir, "uploads/a.txt"), []byte("bbb"), 0o600) },
		"new file":         func(dir, env string) { os.WriteFile(filepath.Join(dir, "uploads/b.txt"), nil, 0o600) },
		"removed file":     func(dir, env string) { os.Remove(filepath.Join(dir, "instance.key")) },
		"rename and back": func(dir, env string) {
			p := filepath.Join(dir, "report.token")
			os.Rename(p, p+".x")
			os.Rename(p+".x", p)
		},
		"chmod and back": func(dir, env string) {
			p := filepath.Join(dir, "uploads/a.txt")
			os.Chmod(p, 0o640)
			os.Chmod(p, 0o600)
		},
		"chmod of a dir": func(dir, env string) { os.Chmod(filepath.Join(dir, "uploads"), 0o700) },
		"chmod of root":  func(dir, env string) { os.Chmod(dir, 0o700) },
		"env chmod":      func(dir, env string) { os.Chmod(env, 0o640) },
		"env removed":    func(dir, env string) { os.Remove(env) },
		"a link":         func(dir, env string) { os.Symlink("/etc/passwd", filepath.Join(dir, "link")) },
	} {
		dir := filesTree(t, map[string]string{"report.token": "x", "uploads/a.txt": "aaa", "instance.key": "k"})
		env := filepath.Join(filepath.Dir(dir), "shop.example.com.env")
		if err := os.WriteFile(env, []byte("K=v\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		before := mustDigest(t, dir, env)
		if again := mustDigest(t, dir, env); again != before {
			t.Fatalf("%s: unstable before the change", name)
		}
		nextTick()
		change(dir, env)
		if mustDigest(t, dir, env) == before {
			t.Errorf("%s: not seen", name)
		}
	}
}

func TestTreeDigestNeverFollowsLinks(t *testing.T) {
	outside := filesTree(t, map[string]string{"secret": "s"})
	dir := filesTree(t, nil)
	for name, target := range map[string]string{"dir": outside, "file": filepath.Join(outside, "secret")} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range []func(){
		func() { os.Chmod(filepath.Join(outside, "secret"), 0o644) },
		func() { os.Chmod(outside, 0o700) },
		func() { os.WriteFile(filepath.Join(outside, "secret"), []byte("longer"), 0o644) },
	} {
		before := mustDigest(t, dir, "")
		nextTick()
		change()
		if mustDigest(t, dir, "") != before {
			t.Fatal("the digest followed a link out of the tree")
		}
	}
}

func TestTreeDigestUnreadableIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory")
	}
	dir := filesTree(t, map[string]string{"sub/a": "a"})
	if err := os.Chmod(filepath.Join(dir, "sub"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "sub"), 0o755) })
	if d, err := treeDigest(dir, ""); err == nil {
		t.Fatalf("a tree read partly gave a digest: %s", d)
	}
}

// recordFixture is a host's paths on the flat layout, with a database and
// a files tree.
func recordFixture(t *testing.T) (instancePaths, string) {
	t.Helper()
	const host = "shop.example.com"
	files := filesTree(t, map[string]string{"report.token": "x", "uploads/a.txt": "a"})
	dataDir := filepath.Dir(files)
	p := instancePaths{dataDir: dataDir, dbPath: filepath.Join(dataDir, host+".db"), envFile: filepath.Join(dataDir, host+".env")}
	for path, body := range map[string]string{p.dbPath: "sqlite", p.envFile: "K=v\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p, host
}

func TestReleaseRecordKeepsOnlyUnchangedState(t *testing.T) {
	self := hafresh.Self{Ref: "a", IID: "i-a"}
	m := hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: 9, FilesGen: "3:ab", Clean: true}
	view := hafresh.View{Lock: hafresh.Lock{Release: &m}}
	decide := func(p instancePaths, host string) string {
		t.Helper()
		now, err := readLocalNow(p, host)
		if err != nil {
			t.Fatal(err)
		}
		_, r := hafresh.DecideKeep(view, self, "L1", now)
		return r
	}
	release := func(p instancePaths, host string) {
		t.Helper()
		now, err := readLocalNow(p, host)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeReleaseRecord(p, host, hafresh.LocalRecord{Marker: m, DB: now.DB, WALEmpty: now.WALEmpty, TreeDigest: now.TreeDigest}); err != nil {
			t.Fatal(err)
		}
	}

	p, host := recordFixture(t)
	if got, want := recordPath(p, host), p.dbPath+".release.json"; got != want {
		t.Fatalf("recordPath = %s, want %s", got, want)
	}
	if r := decide(p, host); r != "no-record" {
		t.Fatalf("before any release: %s", r)
	}
	release(p, host)
	if r := decide(p, host); r != "kept" {
		t.Fatalf("unchanged since the release: %s", r)
	}
	// An empty -wal is no change; one with content is.
	if err := os.WriteFile(p.dbPath+"-wal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := decide(p, host); r != "kept" {
		t.Fatalf("empty wal: %s", r)
	}

	for name, c := range map[string]struct {
		change func(p instancePaths, host string)
		want   string
	}{
		"db chmod": {func(p instancePaths, _ string) { os.Chmod(p.dbPath, 0o640) }, "db-changed"},
		"db write": {func(p instancePaths, _ string) { os.WriteFile(p.dbPath, []byte("sqlitE"), 0o600) }, "db-changed"},
		"db replaced": {func(p instancePaths, _ string) {
			os.WriteFile(p.dbPath+".n", []byte("sqlite"), 0o600)
			os.Rename(p.dbPath+".n", p.dbPath)
		}, "db-changed"},
		"db removed":  {func(p instancePaths, _ string) { os.Remove(p.dbPath) }, "no-db"},
		"wal content": {func(p instancePaths, _ string) { os.WriteFile(p.dbPath+"-wal", []byte("frame"), 0o600) }, "wal"},
		"file touched": {func(p instancePaths, host string) {
			os.Chtimes(filepath.Join(p.dataDir, host, "report.token"), time.Now(), time.Now())
		}, "tree-changed"},
		"env written": {func(p instancePaths, _ string) { os.WriteFile(p.envFile, []byte("K=w\n"), 0o600) }, "tree-changed"},
		"record torn": {func(p instancePaths, host string) { os.WriteFile(recordPath(p, host), []byte(`{"marker":`), 0o600) }, "no-record"},
		"record gone": {func(p instancePaths, host string) { os.Remove(recordPath(p, host)) }, "no-record"},
	} {
		p, host := recordFixture(t)
		release(p, host)
		if r := decide(p, host); r != "kept" {
			t.Fatalf("%s: before the change: %s", name, r)
		}
		nextTick()
		c.change(p, host)
		if r := decide(p, host); r != c.want {
			t.Errorf("%s: %s, want %s", name, r, c.want)
		}
	}
}

func TestWriteReleaseRecordReplacesAPlantedLink(t *testing.T) {
	p, host := recordFixture(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, recordPath(p, host)); err != nil {
		t.Fatal(err)
	}
	if err := writeReleaseRecord(p, host, hafresh.LocalRecord{Marker: hafresh.Marker{V: 1, Box: "a"}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep me" {
		t.Fatalf("written through the link: %q", b)
	}
	if fi, err := os.Lstat(recordPath(p, host)); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("record is not a regular file: %v %v", fi, err)
	}
	now, err := readLocalNow(p, host)
	if err != nil || !now.HaveRecord || now.Record.Marker.Box != "a" {
		t.Fatalf("%+v %v", now, err)
	}
	entries, _ := os.ReadDir(p.dataDir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temporary file left: %s", e.Name())
		}
	}
}
