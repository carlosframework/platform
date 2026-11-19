package medialocal

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	modulePath = "github.com/carlosframework/platform"
	selfPath   = modulePath + "/internal/medialocal"
)

// crossStep is the CI step that cross-compiles the module, one target per
// shard; its targets are this guard's, so the two lists cannot drift.
const crossStep = "../../.amadan/ci.d/20-cross@5"

// nativeTarget is what the gate (.amadan/ci.d/10-gate) builds and tests
// on, which the cross step leaves out.
const nativeTarget = "linux/amd64"

// crossTarget matches one shard's target line: `0) GOOS=darwin GOARCH=arm64 ;;`.
var crossTarget = regexp.MustCompile(`(?m)^\s*[0-9]+\)\s+GOOS=([a-z0-9]+)\s+GOARCH=([a-z0-9]+)\s*;;`)

// supportedTargets are nativeTarget and every target crossStep builds. A
// step it cannot read, or one with fewer targets than its shard count,
// fails the test: an empty list must not pass.
func supportedTargets(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(crossStep)
	if err != nil {
		t.Fatalf("read the cross-compile step: %v", err)
	}
	targets := []string{nativeTarget}
	for _, m := range crossTarget.FindAllStringSubmatch(string(b), -1) {
		if target := m[1] + "/" + m[2]; !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	if got, shards := len(targets)-1, 5; got < shards {
		t.Fatalf("read %d targets from %s, which deals %d shards: has its target lines' shape changed?", got, crossStep, shards)
	}
	return targets
}

// TestMedialocalIsTestOnly: no non-test package of the module imports
// this one, on any supported target (supportedTargets), so a forbidden
// import in a file built for one target only (say *_linux_arm64.go) is
// caught too. The runner contains the codec, not its descendants
// (package doc): a descendant that leaves the codec's process group or
// session outlives Stop, the deadline and the runner. Production
// containment is the ECS task, or the systemd unit's cgroup with
// RuntimeMaxSec on a deployment without AWS (spec §8), so using the
// runner as a production engine needs that containment first, and this
// guard removed on purpose.
func TestMedialocalIsTestOnly(t *testing.T) {
	//lint:ignore SA1019 the go command that built this test (go test also puts it first on PATH, the fallback); go env GOROOT would need a go to ask
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(gobin); err != nil {
		if gobin, err = exec.LookPath("go"); err != nil {
			t.Skip("no go toolchain to list imports with")
		}
	}
	targets := supportedTargets(t)
	type listing struct {
		out []byte
		err error
	}
	results := make([]listing, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			goos, goarch, _ := strings.Cut(target, "/")
			cmd := exec.Command(gobin, "list", "-e", "-f", "{{.ImportPath}} {{join .Imports \" \"}}", modulePath+"/...")
			cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
			results[i].out, results[i].err = cmd.Output()
		}()
	}
	wg.Wait()
	for i, target := range targets {
		if results[i].err != nil {
			t.Fatalf("go list (%s): %v", target, results[i].err)
		}
		lines := strings.Split(strings.TrimSpace(string(results[i].out)), "\n")
		if len(lines) < 10 {
			t.Fatalf("go list (%s) answered %d packages", target, len(lines))
		}
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) == 0 || fields[0] == selfPath {
				continue
			}
			if slices.Contains(fields[1:], selfPath) {
				t.Errorf("%s: %s imports internal/medialocal. The local runner is a test harness: a "+
					"codec's descendant that leaves its process group or session outlives Stop, the "+
					"deadline and the runner itself. Production containment is the ECS task or a systemd "+
					"unit's cgroup (spec §8). Use it only from tests.", target, fields[0])
			}
		}
	}
}

// TestSupportedTargetsReadTheCrossStep: the guard covers the gate's
// target and the cross step's five, read from the step itself.
func TestSupportedTargetsReadTheCrossStep(t *testing.T) {
	want := []string{"linux/amd64", "darwin/arm64", "darwin/amd64", "linux/arm64", "windows/amd64", "windows/arm64"}
	if got := supportedTargets(t); !slices.Equal(got, want) {
		t.Fatalf("supported targets %v, want %v", got, want)
	}
}
