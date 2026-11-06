package activator

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestStatelessStatefulWakeHashesOneCapture(t *testing.T) {
	r := newWakeRelRig(t)
	r.rt.Runtime = ""
	r.routes.set(r.rt)
	r.a.Planner = nil
	eb := &ExecBackend{ServedPools: eligibleSharedPools, OptDir: t.TempDir()}
	path := release.VersionPath(eb.OptDir, r.rt.Account, "v1", r.rt.App)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	const size = 16 << 20
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0755); err != nil {
		t.Fatal(err)
	}
	repointLiveLink(t, eb, r.rt.Host, path)
	r.a.liveVer = eb.LiveVersion
	b := &capturedWakeBackend{wakeRelBackend: r.b, capture: eb.LiveIdentity}
	r.a.backend = b
	declarations := 0
	r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
		declarations++
		return false, "manifest", release.VerifyStaged(id)
	}
	// Let the existing cache's two-second settle window pass. /proc counts
	// actual read bytes, so an uncached hash cannot hide behind the OS cache.
	time.Sleep(2100 * time.Millisecond)
	readBytes := func() uint64 {
		raw, err := os.ReadFile("/proc/self/io")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "rchar:") {
				var n uint64
				if _, err := fmt.Sscanf(line, "rchar: %d", &n); err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		t.Fatal("missing rchar")
		return 0
	}
	before := readBytes()
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	read := readBytes() - before
	if b.captures != 1 || declarations != 0 || read < size || read >= 2*size {
		t.Fatalf("captures=%d declarations=%d read=%d, want one %d-byte hash", b.captures, declarations, read, size)
	}
	t.Logf("one capture, no declaration lookup, %d bytes read for a %d-byte build", read, size)
}
