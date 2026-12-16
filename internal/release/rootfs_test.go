package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/caps"
)

func rootfsManifest() *Manifest {
	return &Manifest{Schema: 1, App: "shop", Version: "0.1.0-1", Kind: KindRootfs,
		Artifacts: map[string]Artifact{RootfsArtifactKey: {File: RootfsArtifactFile, SHA256: strings.Repeat("a", 64), Size: 1}},
		Processes: map[string]Process{
			"web":     {Command: []string{"bundle", "exec", "puma", "-C", "config/puma.rb"}},
			"worker":  {Command: []string{"bin/jobs"}},
			"release": {Command: []string{"bin/rails", "db:migrate"}, TimeoutSec: 900},
		}}
}

// putRootfsRelease is putRawRelease's shape for a rootfs release: the image at
// ArtifactKey(acct, app, ver, RootfsArtifactFile), then a manifest with kind
// rootfs, the one rootfs-linux-arm64 artifact and a web process. hibernate
// sets the manifest's hibernate flag (preflight 1.10). Returns the manifest
// bytes exactly as stored.
func putRootfsRelease(t *testing.T, s Store, acct, app, ver string, body []byte, hibernate bool) []byte {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Put(ctx, ArtifactKey(acct, app, ver, RootfsArtifactFile), body, ""); err != nil {
		t.Fatalf("put artifact: %v", err)
	}
	m := Manifest{Schema: 1, App: app, Version: ver, Kind: KindRootfs, Hibernate: hibernate,
		Artifacts: map[string]Artifact{RootfsArtifactKey: {File: RootfsArtifactFile, SHA256: etagOf(body), Size: int64(len(body))}},
		Processes: map[string]Process{ProcessWeb: {Command: []string{"bin/web"}}}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, ManifestKey(acct, app, ver), raw, ""); err != nil {
		t.Fatalf("put manifest: %v", err)
	}
	return raw
}

func TestPutRootfsReleaseReadsBack(t *testing.T) {
	s := NewDirStore(t.TempDir())
	putRootfsRelease(t, s, "bab", "shop", "0.1.0-1", []byte("image"), true)
	m, err := GetManifest(context.Background(), s, "bab", "shop", "0.1.0-1")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if m.Kind != KindRootfs || !m.Hibernate || len(m.Processes) != 1 {
		t.Fatalf("manifest = %+v", m)
	}
}

func TestValidWorkerName(t *testing.T) {
	for _, ok := range []string{"worker", "jobs", "a", "sidekiq-2", "q0123456789abcde"} {
		if !ValidWorkerName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "web", "release", "console", "seed", "Worker", "2jobs", "-jobs",
		"jobs_2", "q0123456789abcdef", "jobs.1", "jöbs"} {
		if ValidWorkerName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestValidateProcesses(t *testing.T) {
	web := Process{Command: []string{"bin/web"}}
	cases := []struct {
		name  string
		procs map[string]Process
		want  string // "" = valid; else the start of the deck row
	}{
		{"web alone", map[string]Process{"web": web}, ""},
		{"every kind", map[string]Process{"web": web, "release": {Command: []string{"bin/rails", "db:migrate"}},
			"console": {Command: []string{"bin/rails", "console"}}, "jobs": {Command: []string{"bin/jobs"}}}, ""},
		{"no web", map[string]Process{"jobs": web}, "the processes declare no web process"},
		{"nil", nil, "the processes declare no web process"},
		{"bad name", map[string]Process{"web": web, "Jobs": web}, `"Jobs" is not a process name`},
		{"reserved", map[string]Process{"web": web, "seed": web}, `"seed" is reserved`},
		{"five workers", map[string]Process{"web": web, "a": web, "b": web, "c": web, "d": web, "e": web}, "a rootfs release can declare at most 4 worker processes, and this one declares 5"},
		{"empty command", map[string]Process{"web": {}}, "the web process needs a command"},
		{"empty first word", map[string]Process{"web": {Command: []string{"", "x"}}}, "the web process needs a command"},
		{"bad env name", map[string]Process{"web": {Command: web.Command, Env: map[string]string{"1X": "y"}}}, `the web process sets "1X" in env, which is not a variable name`},
		{"platform env", map[string]Process{"web": {Command: web.Command, Env: map[string]string{"CARLOS_DB": "/x"}}}, "the web process sets CARLOS_DB in env. names that start with CARLOS_"},
		{"relative dir", map[string]Process{"web": {Command: web.Command, WorkingDir: "app"}}, `the web process's working_dir must be an absolute path, and "app" is not`},
		{"unclean dir", map[string]Process{"web": {Command: web.Command, WorkingDir: "/app/../x"}}, "the web process's working_dir must be an absolute path"},
		{"timeout on web", map[string]Process{"web": {Command: web.Command, TimeoutSec: 5}}, "only the release process takes timeout_sec"},
		{"timeout too long", map[string]Process{"web": web, "release": {Command: web.Command, TimeoutSec: MaxReleaseTimeoutSec + 1}}, "the release process's timeout_sec must be between 1 and 21600 seconds"},
		{"negative timeout", map[string]Process{"web": web, "release": {Command: web.Command, TimeoutSec: -1}}, "the release process's timeout_sec must be between 1 and 21600 seconds"},
		{"nul in arg", map[string]Process{"web": {Command: []string{"bin/web", "a\x00b"}}}, "the web process contains a NUL byte"},
		{"nul in env value", map[string]Process{"web": {Command: web.Command, Env: map[string]string{"X": "a\x00"}}}, "the web process contains a NUL byte"},
		{"nul in working dir", map[string]Process{"web": {Command: web.Command, WorkingDir: "/a\x00b"}}, "the web process contains a NUL byte"},
		{"too big", map[string]Process{"web": {Command: web.Command, Env: map[string]string{"X": strings.Repeat("x", MaxProcessesBytes)}}}, "the processes are "},
	}
	for _, c := range cases {
		err := ValidateProcesses(c.procs)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.HasPrefix(err.Error(), c.want)):
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestDecodeProcesses(t *testing.T) {
	procs, err := DecodeProcesses([]byte(`{"web":{"command":["bin/web"],"env":{"A":"b"},"working_dir":"/app"},"release":{"command":["bin/migrate"],"timeout_sec":30}}`))
	if err != nil {
		t.Fatalf("a valid object refused: %v", err)
	}
	if got := procs["web"]; len(got.Command) != 1 || got.Env["A"] != "b" || got.WorkingDir != "/app" || procs["release"].TimeoutSec != 30 {
		t.Fatalf("decoded %+v", procs)
	}
	const c16 = "malformed processes block. want the processes object: web, any workers, release and console"
	const c17 = "processes: null. a rootfs release needs its processes, starting with web"
	for name, c := range map[string]struct{ raw, want string }{
		"null":          {`null`, c17},
		"padded null":   {" \n null \t", c17},
		"empty":         {``, c17},
		"blank":         {" \n", c17},
		"an array":      {`[]`, c16},
		"a string":      {`"web"`, c16},
		"cut off":       {`{"web":`, c16},
		"unknown field": {`{"web":{"command":["x"],"cmd":"y"}}`, c16},
		"trailing data": {`{"web":{"command":["x"]}} {}`, c16},
		"wrong type":    {`{"web":{"command":"x"}}`, c16},
	} {
		if _, err := DecodeProcesses([]byte(c.raw)); err == nil || err.Error() != c.want {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestProcessesEqual(t *testing.T) {
	a := map[string]Process{"web": {Command: []string{"bin/web"}, Env: map[string]string{"A": "1", "B": "2"}}, "jobs": {Command: []string{"bin/jobs"}}}
	b := map[string]Process{"jobs": {Command: []string{"bin/jobs"}}, "web": {Command: []string{"bin/web"}, Env: map[string]string{"B": "2", "A": "1"}}}
	if !ProcessesEqual(a, b) {
		t.Error("the same processes compare unequal")
	}
	for name, mut := range map[string]func(map[string]Process){
		"command":  func(m map[string]Process) { m["jobs"] = Process{Command: []string{"bin/jobs", "-v"}} },
		"env":      func(m map[string]Process) { p := m["web"]; p.Env = map[string]string{"A": "1"}; m["web"] = p },
		"timeout":  func(m map[string]Process) { m["jobs"] = Process{Command: []string{"bin/jobs"}, TimeoutSec: 1} },
		"a name":   func(m map[string]Process) { m["other"] = m["jobs"]; delete(m, "jobs") },
		"a dir":    func(m map[string]Process) { p := m["web"]; p.WorkingDir = "/app"; m["web"] = p },
		"an extra": func(m map[string]Process) { m["x"] = Process{Command: []string{"x"}} },
	} {
		c := map[string]Process{"web": a["web"], "jobs": a["jobs"]}
		mut(c)
		if ProcessesEqual(a, c) {
			t.Errorf("a changed %s compares equal", name)
		}
	}
}

func TestValidateManifestRootfsRules(t *testing.T) {
	if err := validateManifest(rootfsManifest()); err != nil {
		t.Fatalf("a valid rootfs manifest refused: %v", err)
	}
	withJIT := rootfsManifest()
	withJIT.JIT = true
	if err := validateManifest(withJIT); err != nil {
		t.Fatalf("a rootfs manifest with jit refused: %v", err)
	}
	for name, mut := range map[string]func(*Manifest){
		"no processes": func(m *Manifest) { m.Processes = nil },
		"binary key":   func(m *Manifest) { m.Artifacts = map[string]Artifact{"linux-arm64": m.Artifacts[RootfsArtifactKey]} },
		"a second key": func(m *Manifest) { m.Artifacts["linux-arm64"] = m.Artifacts[RootfsArtifactKey] },
		"another file": func(m *Manifest) {
			a := m.Artifacts[RootfsArtifactKey]
			a.File = "image.sqfs"
			m.Artifacts[RootfsArtifactKey] = a
		},
		"capabilities":     func(m *Manifest) { m.Capabilities = &caps.Set{} },
		"a program stamp":  func(m *Manifest) { m.Program = "example.com/shop" },
		"a program change": func(m *Manifest) { m.ProgramChange = true },
	} {
		m := rootfsManifest()
		mut(m)
		if err := validateManifest(m); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	bin := &Manifest{Schema: 1, App: "shop", Version: "0.1.0-1", Kind: "binary",
		Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64", SHA256: strings.Repeat("a", 64), Size: 1}}}
	for name, mut := range map[string]func(*Manifest){
		"processes": func(m *Manifest) { m.Processes = rootfsManifest().Processes },
		"hibernate": func(m *Manifest) { m.Hibernate = true },
	} {
		m := *bin
		mut(&m)
		if err := validateManifest(&m); !errors.Is(err, ErrRootfsFieldsOnly) {
			t.Errorf("binary with %s: err = %v, want ErrRootfsFieldsOnly", name, err)
		}
	}
	if err := validateManifest(bin); err != nil {
		t.Errorf("a plain binary manifest refused: %v", err)
	}
	// jit is no longer rootfs-only (#405): a binary may carry it.
	binJIT := *bin
	binJIT.JIT = true
	if err := validateManifest(&binJIT); err != nil {
		t.Errorf("a binary manifest with jit refused: %v", err)
	}
	if err := validateManifest(&Manifest{Schema: 1, App: "shop", Version: "0.1.0-1", Kind: "oci", Artifacts: bin.Artifacts}); err == nil {
		t.Error("an unknown kind accepted")
	}
}

// ---- the old adopters (spec C2) ----
//
// An old box runs the rules below forever, while the current code changes
// (Plan 2 stages rootfs images). So each rule is frozen here as a function of
// its own, and TestFrozenRulesMatchTheBaseCommit compares the frozen
// statements with the ones `git show 64a002c8:` holds, as printed Go syntax
// (whitespace and comments do not matter, every token does).

// legacyKindRule64a002c8 is validateManifest's kind check as main had it at
// 64a002c8 (release.go:332), verbatim. Every box released before rootfs apps
// runs it on every manifest it reads (GetManifestRaw), and a refusal there
// fails ensureStaged: nothing is staged or pointed (spec C2).
func legacyKindRule64a002c8(m *Manifest) error {
	if m.Kind != "binary" && m.Kind != "static" {
		return fmt.Errorf("invalid kind %q (binary | static)", m.Kind)
	}
	return nil
}

func TestTheOldKindRuleRefusesARootfsManifest(t *testing.T) {
	m := rootfsManifest()
	if err := validateManifest(m); err != nil {
		t.Fatalf("the new rule refuses the fixture: %v", err)
	}
	if err := legacyKindRule64a002c8(m); err == nil {
		t.Fatal("the old kind rule accepts a rootfs manifest")
	}
	for _, kind := range []string{"binary", "static"} {
		if err := legacyKindRule64a002c8(&Manifest{Kind: kind}); err != nil {
			t.Errorf("the frozen rule refuses kind %q: %v", kind, err)
		}
	}
}

// errLegacyNoBuild stands for the old stage pass's "no build for this
// platform, skipping" refusal (the `if !hasBuild {` block of stageFrom,
// adopt.go:2371-2376 at 64a002c8).
var errLegacyNoBuild = errors.New("legacy stage rule: no build for this platform")

// legacyStagePick64a002c8 is stageFrom's artifact pick as main had it at
// 64a002c8 (adopt.go:2327 and the no-build block): the GOOS-GOARCH key and
// nothing else, whatever the manifest's kind. Frozen here (Astra R2 finding
// 6): an old box runs this rule forever, while Plan 2 changes the current
// ensureStaged to stage rootfs images, so the old rule cannot be tested
// through today's code.
func legacyStagePick64a002c8(m *Manifest, platform string) (Artifact, error) {
	art, hasBuild := m.Artifacts[platform]
	if !hasBuild {
		return Artifact{}, errLegacyNoBuild
	}
	return art, nil
}

// C2's second half, against the frozen old rule: even an old box that
// somehow parsed a rootfs manifest finds no build on any platform and
// stages nothing. The current binary-row refusal is Plan 2 Task 3's, at the
// adopt pass that receives the row.
func TestTheOldStageRuleFindsNoBuildInARootfsManifest(t *testing.T) {
	m := rootfsManifest()
	for _, platform := range []string{"linux-arm64", "linux-amd64", "darwin-arm64"} {
		if _, err := legacyStagePick64a002c8(m, platform); !errors.Is(err, errLegacyNoBuild) {
			t.Errorf("%s: the old rule picked a build from a rootfs manifest: %v", platform, err)
		}
	}
	bin := &Manifest{Kind: "binary", Artifacts: map[string]Artifact{"linux-arm64": {File: "linux-arm64"}}}
	if a, err := legacyStagePick64a002c8(bin, "linux-arm64"); err != nil || a.File != "linux-arm64" {
		t.Fatalf("the frozen copy no longer picks a binary build: %+v %v", a, err)
	}
}

func printedGo(t *testing.T, fset *token.FileSet, n ast.Node) string {
	t.Helper()
	var b bytes.Buffer
	if err := printer.Fprint(&b, fset, n); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func parseGo(t *testing.T, name string, src []byte) (*token.FileSet, *ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return fset, f
}

func funcBody(t *testing.T, f *ast.File, name string) []ast.Stmt {
	t.Helper()
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name && fd.Body != nil {
			return fd.Body.List
		}
	}
	t.Fatalf("no function %s", name)
	return nil
}

// gitShowBase is a file as the base commit held it. A checkout without the
// commit (a shallow clone) skips the comparison; the frozen functions' own
// tests above still run.
func gitShowBase(t *testing.T, path string) []byte {
	t.Helper()
	out, err := exec.Command("git", "show", "64a002c8:"+path).Output()
	if err != nil {
		t.Skipf("the base commit is not in this checkout (a shallow clone?): %v", err)
	}
	return out
}

func TestFrozenRulesMatchTheBaseCommit(t *testing.T) {
	self, err := os.ReadFile("rootfs_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fsetSelf, fSelf := parseGo(t, "rootfs_test.go", self)

	t.Run("kind rule", func(t *testing.T) {
		fsetOld, fOld := parseGo(t, "release.go", gitShowBase(t, "internal/release/release.go"))
		var old string
		for _, st := range funcBody(t, fOld, "validateManifest") {
			if is, ok := st.(*ast.IfStmt); ok && strings.Contains(printedGo(t, fsetOld, is.Cond), "m.Kind") {
				old = printedGo(t, fsetOld, is)
				break
			}
		}
		if old == "" {
			t.Fatal("64a002c8's validateManifest has no check on m.Kind")
		}
		frozen := funcBody(t, fSelf, "legacyKindRule64a002c8")[0]
		if got := printedGo(t, fsetSelf, frozen); got != old {
			t.Fatalf("legacyKindRule64a002c8 no longer copies 64a002c8's rule.\nfrozen:\n%s\nbase:\n%s", got, old)
		}
	})

	t.Run("stage pick", func(t *testing.T) {
		fsetOld, fOld := parseGo(t, "adopt.go", gitShowBase(t, "internal/release/adopt.go"))
		var oldPick, oldCond string
		var oldRefusal ast.Stmt
		for _, st := range funcBody(t, fOld, "stageFrom") {
			switch s := st.(type) {
			case *ast.AssignStmt:
				if p := printedGo(t, fsetOld, s); strings.HasPrefix(p, "art, hasBuild :=") {
					oldPick = p
				}
			case *ast.IfStmt:
				if c := printedGo(t, fsetOld, s.Cond); c == "!hasBuild" {
					oldCond = c
					oldRefusal = s.Body.List[len(s.Body.List)-1]
				}
			}
		}
		if oldPick == "" || oldCond == "" {
			t.Fatal("64a002c8's stageFrom no longer picks the build by `art, hasBuild := m.Artifacts[...]` and `if !hasBuild`")
		}
		body := funcBody(t, fSelf, "legacyStagePick64a002c8")
		frozenPick := printedGo(t, fsetSelf, body[0])
		if want := strings.Replace(oldPick, "adoptPlatform", "platform", 1); frozenPick != want {
			t.Fatalf("the frozen pick is %q, the base commit's is %q (platform written for adoptPlatform)", frozenPick, want)
		}
		if got := printedGo(t, fsetSelf, body[1].(*ast.IfStmt).Cond); got != oldCond {
			t.Fatalf("the frozen condition is %q, the base commit's is %q", got, oldCond)
		}
		// The base commit's branch refuses: its last statement returns a nil
		// build and an error, as the frozen branch does with its sentinel.
		if rs, ok := oldRefusal.(*ast.ReturnStmt); !ok || len(rs.Results) != 2 || printedGo(t, fsetOld, rs.Results[0]) != "nil" {
			t.Fatalf("64a002c8's no-build branch no longer ends in `return nil, err`: %s", printedGo(t, fsetOld, oldRefusal))
		}
	})
}
