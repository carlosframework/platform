package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/registry"
)

func gvisorStartFixture(t *testing.T) (*Server, func() int) {
	t.Helper()
	host := "demo.example"
	var mu sync.Mutex
	started := 0
	active := false
	s := &Server{DemoBox: true, SandboxEffective: execsandbox.EffectiveGVisor, CgroupRoot: t.TempDir(), DropInDir: t.TempDir(),
		SandboxBaseline: func() error { return nil }, SandboxRunsc: func(context.Context) error { return nil },
		HostDemo:           func(string) (*registry.Route, error) { return &registry.Route{DemoID: "demo"}, nil },
		gvisorIdentityTest: func() (string, error) { return "runtime-identity", nil }, gvisorProbeIdentity: "runtime-identity", probed: true, report: ProbeReport{Ready: true},
	}
	s.removeSandbox = func(string) error { return nil }
	s.gvisorBundleTestOps = &gvisorBundleOps{layout: func(host string, role Role, _ uint64) ([]byte, execsandbox.MountLayout, error) {
		return []byte("bundle"), gvisorTestLayout(t, host, role), nil
	}, writeRootfs: func(string, execsandbox.MountLayout) error { return nil }, writeBundle: func(string, []byte) error { return nil }, verify: func(string, Role, uint64) error { return nil }}
	unit := GVisorUnitName(host)
	for _, dir := range []string{filepath.Join(s.CgroupRoot, parentSlices, SliceName(host)), filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), unit)} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{"cgroup.events": "populated 0\n", "memory.max": "301989888", "memory.high": fmt.Sprint(execsandbox.KernelMemoryHigh(271790892)), "memory.swap.max": "301989888", "pids.max": "320", "cpu.weight": "50", "io.weight": "default 50", "cpu.max": "50000 100000"} {
			if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	shown := gvisorShownFixture(t, host, RoleRun)
	s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		joined := strings.Join(args, " ")
		switch args[0] {
		case "start":
			if args[1] == SliceName(host) {
				return "", ctx.Err()
			}
			if args[1] != unit {
				t.Errorf("native start %v", args)
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			started++
			active = true
			return "", nil
		case "stop":
			if args[1] == unit {
				active = false
			}
			return "", nil
		case "list-units", "list-jobs", "set-property", "daemon-reload", "reset-failed":
			return "", nil
		case "cat":
			pin, _ := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
			return gvisorDropIn(pin, host, RoleRun, gvisorTestLayout(t, host, RoleRun))
		case "show":
			if strings.Contains(joined, runProofProperties) {
				name := args[len(args)-1]
				out := systemd257Stopped(name)
				if name == unit && active {
					out = strings.Replace(out, "ActiveState=inactive", "ActiveState=active", 1)
					out = strings.Replace(out, "SubState=dead", "SubState=running", 1)
				}
				return out, nil
			}
			if strings.Contains(joined, "--value") {
				return "1234567890abcdef1234567890abcdef", nil
			}

			return shown, nil
		}
		return "", errors.New("unexpected systemctl " + joined)
	}
	return s, func() int { mu.Lock(); defer mu.Unlock(); return started }
}
func gvisorStartRequest(s *Server) *http.Request {
	r := httptest.NewRequest("POST", "/start?host=demo.example&role=run&memory_max=268435456", nil)
	return r.WithContext(context.WithValue(r.Context(), connSeqKey{}, s.nextConnSeq()))
}
func TestGVisorConcurrentStart(t *testing.T) {
	s, starts := gvisorStartFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	s.gvisorBundleTestOps.writeBundle = func(string, []byte) error { close(entered); <-release; return nil }
	done := make(chan *httptest.ResponseRecorder, 1)
	first := gvisorStartRequest(s)
	go func() { w := httptest.NewRecorder(); s.handleStart(w, first); done <- w }()
	<-entered
	second := httptest.NewRecorder()
	s.handleStart(second, gvisorStartRequest(s))
	if second.Code != 409 {
		t.Fatalf("duplicate %d %s", second.Code, second.Body)
	}
	cancelled := make(chan struct{})
	s.legacyMu.Lock()
	for attempt := range s.legacyStarts["demo.example"] {
		cancel := attempt.cancel
		attempt.cancel = func() { cancel(); close(cancelled) }
	}
	s.legacyMu.Unlock()
	stopDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		s.handleStop(w, httptest.NewRequest("POST", "/stop?host=demo.example&role=run", nil))
		stopDone <- w
	}()
	// The fence is visible before cancellation; wait for the latter so the
	// blocked writer cannot finish in that interval.
	<-cancelled
	close(release)
	if w := <-done; w.Code/100 == 2 {
		t.Fatal("cancelled start succeeded")
	}
	if w := <-stopDone; w.Code != 204 {
		t.Fatalf("stop %d %s", w.Code, w.Body)
	}
	if starts() != 0 {
		t.Fatal("submitted after cleanup fence")
	}
}
func TestGVisorStopOvertakesAcceptedStartGVisor(t *testing.T) {
	s, starts := gvisorStartFixture(t)
	req := gvisorStartRequest(s)
	w := httptest.NewRecorder()
	s.handleStop(w, httptest.NewRequest("POST", "/stop?host=demo.example&role=run", nil))
	if w.Code != 204 {
		t.Fatal(w.Body)
	}
	w = httptest.NewRecorder()
	s.handleStart(w, req)
	if w.Code != 409 || starts() != 0 {
		t.Fatalf("delayed start %d starts=%d", w.Code, starts())
	}
}
func TestGVisorConcurrentStartNoLiveReplacement(t *testing.T) {
	s, starts := gvisorStartFixture(t)
	writes := 0
	s.gvisorBundleTestOps.writeBundle = func(string, []byte) error { writes++; return nil }
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		s.handleStart(w, gvisorStartRequest(s))
		if i == 0 && w.Code != 200 {
			t.Fatalf("start %d %s", w.Code, w.Body)
		}
		if i == 1 && w.Code != 409 {
			t.Fatalf("overlap %d %s", w.Code, w.Body)
		}
	}
	if starts() != 1 || writes != 1 {
		t.Fatalf("starts=%d writes=%d", starts(), writes)
	}
}
func TestGVisorLimits(t *testing.T) {
	s, _ := gvisorStartFixture(t)
	host := "demo.example"
	unit := GVisorUnitName(host)
	if err := s.demoCgroup(host, unit); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(s.CgroupRoot, parentSlices, SliceName(host)), filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), unit)} {
		for _, key := range []string{"memory.max", "memory.high", "memory.swap.max", "pids.max", "cpu.max", "cpu.weight", "io.weight"} {
			t.Run(filepath.Base(dir)+"/"+key, func(t *testing.T) {
				path := filepath.Join(dir, key)
				raw, _ := os.ReadFile(path)
				os.WriteFile(path, []byte("0"), 0600)
				defer os.WriteFile(path, raw, 0600)
				if s.demoCgroup(host, unit) == nil {
					t.Fatal("accepted mutated kernel limit")
				}
			})
		}
	}
}

func TestGVisorDispatchReloadDebt(t *testing.T) {
	s, _ := gvisorStartFixture(t)
	unit := GVisorUnitName("demo.example")
	if err := s.writeDropIn(unit, gvisorDropInName, "[Service]\n"); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	s.Systemctl = func(context.Context, ...string) (string, error) {
		attempts++
		if attempts == 1 {
			return "", errors.New("reload failed")
		}
		return "", nil
	}
	if s.removeGVisorDropIn(context.Background(), unit) == nil {
		t.Fatal("reload failure hidden")
	}
	if err := s.removeGVisorDropIn(context.Background(), unit); err != nil || attempts != 2 {
		t.Fatal(err, attempts)
	}
}

func TestGVisorRemovalUsesExistingOwner(t *testing.T) {
	s := &Server{DropInDir: t.TempDir()}
	unit := GVisorUnitName("demo.example")
	sibling := GVisorUnitName("other.example")
	for _, name := range []string{unit, sibling} {
		dir := filepath.Join(s.DropInDir, name+".d")
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, gvisorDropInName), []byte("keep"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []string{UnitName(RoleRun, "demo.example"), RootfsUnitName(RoleRun, "demo.example"), "../escape", ""} {
		for _, kind := range []gvisorRemoval{gvisorRemoveDropIn, gvisorRemoveBundle, gvisorRemoveFixture, gvisorRemoveOutput} {
			if _, err := s.removeGenFiles(invalid, kind); err == nil {
				t.Fatalf("accepted %q kind %d", invalid, kind)
			}
		}
	}
	if removed, err := s.removeGenFiles(unit, gvisorRemoveDropIn); !removed || err != nil {
		t.Fatal(removed, err)
	}
	if _, err := os.Stat(filepath.Join(s.DropInDir, sibling+".d", gvisorDropInName)); err != nil {
		t.Fatal("removed sibling", err)
	}
	if removed, err := s.removeGenFiles(unit, gvisorRemoveDropIn); removed || err != nil {
		t.Fatal(removed, err)
	}
}
