package demobuild

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var updateLock = flag.Bool("update", false, "regenerate the demo lock and starter with the pinned Go toolchain")
var verifyLock = flag.Bool("verify-lock", false, "resolve and rebuild the demo starter offline, then compare generated files")

// Reproduce from the repository root with Go 1.26.10 and the default populated
// module cache (no proxy/network fallback):
//
// nice -n 10 go test ./internal/demobuild -run '^TestLockMatchesStarter$' -count=1 -update
// nice -n 10 go test ./internal/demobuild -run '^TestLockMatchesStarter$' -count=1 -verify-lock
//
// The seed is only demo.local/app, Go 1.26.10, and Rastrillo v0.30.2. The Go
// command supplies every selected version and h1 sum. The full graph is made
// explicit in the starter so an offline -mod=readonly build cannot select new
// versions. The standard-library inventory comes from the same toolchain for
// CGO_ENABLED=0, GOOS=linux, GOARCH=arm64, excluding internal/vendor packages.
func TestLockMatchesStarter(t *testing.T) {
	if *updateLock || *verifyLock {
		generateLock(t, *updateLock)
	}
	l := testLock(t)
	es := starter(t)
	main, err := os.ReadFile("testdata/starter/main.go")
	if err != nil {
		t.Fatal(err)
	}
	es[2].body = string(main)
	validate(t, archive(t, es), true)
	if l.ModulesDigest() == "" {
		t.Fatal("missing digest")
	}
}

func generateLock(t *testing.T, update bool) {
	t.Helper()
	tmp := os.Getenv("TMPDIR")
	if tmp == "" || !filepath.IsAbs(tmp) || tmp == "/tmp" || strings.HasPrefix(tmp, "/tmp/") {
		t.Fatal("set TMPDIR to an absolute on-disk scratch directory")
	}
	dir, err := os.MkdirTemp(tmp, "demobuild-lock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	env := []string{}
	for _, e := range os.Environ() {
		key, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(key, "GO") || key == "CGO_ENABLED" {
			continue
		}
		env = append(env, e)
	}
	env = append(env, "GOTOOLCHAIN=local", "GOWORK=off", "GOENV=off", "GOFLAGS=-mod=mod -buildvcs=false", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0", "GOOS=linux", "GOARCH=arm64")
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir, cmd.Env = dir, env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
		}
		return b
	}
	if got := strings.TrimSpace(string(run("env", "GOVERSION"))); got != "go"+ToolchainVersion {
		t.Fatalf("toolchain %s", got)
	}
	write := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", fmt.Appendf(nil, "module demo.local/app\n\ngo %s\n\nrequire %s %s\n", ToolchainVersion, rastrilloPath, rastrilloVersion))
	main, err := os.ReadFile("testdata/starter/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write("main.go", main)
	d := json.NewDecoder(bytes.NewReader(run("mod", "download", "-json", "all")))
	l := Lock{GoVersion: ToolchainVersion, Rastrillo: ModulePin{rastrilloPath, rastrilloVersion}, ImportPrefixes: []string{rastrilloPath}, EntryPackage: "."}
	for {
		var m struct{ Path, Version, Sum, GoModSum, Error string }
		if err := d.Decode(&m); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if m.Error != "" {
			t.Fatal(m.Error)
		}
		l.Modules = append(l.Modules, Module{m.Path, m.Version, m.Sum, m.GoModSum})
	}
	slices.SortFunc(l.Modules, func(a, b Module) int { return strings.Compare(a.Path, b.Path) })
	if err := l.validate(); err != nil {
		t.Fatalf("resolved invalid lock: %v", err)
	}
	var mod, sum strings.Builder
	fmt.Fprintf(&mod, "module demo.local/app\n\ngo %s\n\nrequire (\n", l.GoVersion)
	for _, m := range l.Modules {
		indirect := " // indirect"
		if m.Path == l.Rastrillo.Path {
			indirect = ""
		}
		fmt.Fprintf(&mod, "\t%s %s%s\n", m.Path, m.Version, indirect)
		fmt.Fprintf(&sum, "%s %s %s\n%s %s/go.mod %s\n", m.Path, m.Version, m.Sum, m.Path, m.Version, m.GoModSum)
	}
	mod.WriteString(")\n")
	write("go.mod", []byte(mod.String()))
	write("go.sum", []byte(sum.String()))
	// This also proves that the starter's framework can build without cgo.
	run("build", "-mod=readonly", "-trimpath", "-o", filepath.Join(dir, "starter"), ".")
	for name, want := range map[string]string{"go.mod": mod.String(), "go.sum": sum.String()} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != want {
			t.Fatalf("readonly build changed %s: %v", name, err)
		}
	}
	var std []string
	for _, p := range strings.Fields(string(run("list", "std"))) {
		if p == "C" || slices.Contains(strings.Split(p, "/"), "internal") || slices.Contains(strings.Split(p, "/"), "vendor") {
			continue
		}
		std = append(std, p)
	}
	slices.Sort(std)
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string][]byte{
		"toolchain.lock.json":     append(b, '\n'),
		"testdata/starter/go.mod": []byte(mod.String()),
		"testdata/starter/go.sum": []byte(sum.String()),
		"stdlib_linux_arm64.txt":  []byte(strings.Join(std, "\n") + "\n"),
	}
	for name, want := range outputs {
		if update {
			if err := os.WriteFile(name, want, 0644); err != nil {
				t.Fatal(err)
			}
		} else {
			got, err := os.ReadFile(name)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s differs from toolchain output: %v", name, err)
			}
		}
	}
	t.Logf("resolved %d modules; built linux/arm64 starter offline; ModulesDigest=%s", len(l.Modules), l.ModulesDigest())
}
