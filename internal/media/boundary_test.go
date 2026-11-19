package media

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const modulePath = "github.com/carlosframework/platform"

// corePackages are the provider-neutral core (spec §8, plan 3 Task 13):
// none may link a cloud SDK or the console. internal/mediaaws is the
// AWS adapter and is not among them.
var corePackages = []string{
	modulePath + "/internal/media/...",
	modulePath + "/internal/mediajobs/...",
	modulePath + "/internal/mediahandler/...",
	modulePath + "/internal/medialocal/...",
	modulePath + "/internal/storecfg/...",
	modulePath + "/cmd/carlos-media",
}

// goList answers `go list -deps` of patterns for linux/arch with cgo
// off: one import path a line.
func goList(t *testing.T, arch string, patterns ...string) []string {
	t.Helper()
	//lint:ignore SA1019 the go command that built this test (go test also puts it first on PATH, the fallback); go env GOROOT would need a go to ask
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(gobin); err != nil {
		if gobin, err = exec.LookPath("go"); err != nil {
			t.Skip("no go toolchain to list dependencies with")
		}
	}
	cmd := exec.Command(gobin, append([]string{"list", "-deps"}, patterns...)...)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list (%s): %v\n%s", arch, err, out)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

// coreMatch reports whether path is one of corePackages.
func coreMatch(path string) bool {
	for _, p := range corePackages {
		if dir, ok := strings.CutSuffix(p, "/..."); ok {
			if path == dir || strings.HasPrefix(path, dir+"/") {
				return true
			}
		} else if path == p {
			return true
		}
	}
	return false
}

// TestCoreLinksNoCloudSDK: the core links no package under
// github.com/aws/ and nothing of internal/console, on both
// architectures the engine and the console run on; and the root binary
// links none of the core (its census scope stays as it was).
func TestCoreLinksNoCloudSDK(t *testing.T) {
	console := modulePath + "/internal/console"
	for _, arch := range []string{"amd64", "arm64"} {
		deps := goList(t, arch, corePackages...)
		if len(deps) < len(corePackages) {
			t.Fatalf("linux/%s: go list answered %d packages", arch, len(deps))
		}
		for _, path := range deps {
			if strings.HasPrefix(path, "github.com/aws/") {
				t.Errorf("linux/%s: the media core links %s", arch, path)
			}
			if path == console || strings.HasPrefix(path, console+"/") {
				t.Errorf("linux/%s: the media core links %s", arch, path)
			}
		}
		for _, path := range goList(t, arch, modulePath) {
			if coreMatch(path) {
				t.Errorf("linux/%s: the root binary links %s", arch, path)
			}
		}
	}
}
