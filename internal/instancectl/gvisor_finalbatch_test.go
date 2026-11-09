package instancectl

import (
	"context"
	"errors"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorNativeReadyFilesystemGate(t *testing.T) {
	for _, state := range []string{"absent", "empty parents", "bundle", "skeleton", "unreadable"} {
		t.Run(state, func(t *testing.T) {
			s, _ := gvisorStartFixture(t)
			s.SandboxEffective = execsandbox.EffectiveSystemd
			root := t.TempDir()
			s.sandboxBundleRoot, s.sandboxRootfsRoot = filepath.Join(root, "bundles"), filepath.Join(root, "skeletons")
			calls := 0
			s.Systemctl = func(_ context.Context, args ...string) (string, error) {
				calls++
				if args[0] == "list-units" {
					return GVisorUnitName("demo.example") + " loaded active running", nil
				}
				if args[0] == "show" {
					return strings.ReplaceAll(systemd257Stopped(GVisorUnitName("demo.example")), "ActiveState=inactive", "ActiveState=active"), nil
				}
				return "", nil
			}
			if state != "absent" {
				for _, p := range []string{s.sandboxBundleRoot, s.sandboxRootfsRoot} {
					if err := os.Mkdir(p, 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			switch state {
			case "bundle":
				if err := os.Mkdir(filepath.Join(s.sandboxBundleRoot, "run-demo.example"), 0700); err != nil {
					t.Fatal(err)
				}
			case "skeleton":
				if err := os.Mkdir(filepath.Join(s.sandboxRootfsRoot, "run-demo.example"), 0700); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				s.sandboxBundleRoot = filepath.Join(root, "file")
				if err := os.WriteFile(s.sandboxBundleRoot, nil, 0600); err != nil {
					t.Fatal(err)
				}
			default:
				s.CgroupRoot = filepath.Join(root, "not-a-directory")
				if err := os.WriteFile(s.CgroupRoot, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			rep, ready := s.Ready()
			want := state == "absent" || state == "empty parents"
			if ready != want {
				t.Fatalf("ready=%v report=%+v", ready, rep)
			}
			if want && calls != 0 {
				t.Fatalf("native Ready queried systemd %d times", calls)
			}
			if (state == "bundle" || state == "skeleton") && calls == 0 {
				t.Fatal("retained state did not trigger drain")
			}
		})
	}
}

func TestGVisorCgroupDisappearsDuringWalk(t *testing.T) {
	root := t.TempDir()
	first, last := filepath.Join(root, "a"), filepath.Join(root, "z")
	for _, p := range []string{first, last} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	removed := false
	err := walkSandboxCgroups(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == first {
			removed = true
			return os.Remove(last)
		}
		return nil
	})
	if err != nil || !removed {
		t.Fatalf("removed=%v walk=%v", removed, err)
	}
	if err := walkSandboxCgroups(root, func(string, fs.DirEntry, error) error { return os.ErrPermission }); !errors.Is(err, os.ErrPermission) {
		t.Fatal("lost permission error", err)
	}
}

func TestGVisorSweepFailureStaysWithItsHost(t *testing.T) {
	s, _ := gvisorStartFixture(t)
	s.sandboxBundleRoot = t.TempDir()
	for _, id := range []string{"run-demo.example", "run-other.example"} {
		if err := os.Mkdir(filepath.Join(s.sandboxBundleRoot, id), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fail := true
	s.removeSandbox = func(id string) error {
		if id == "run-demo.example" && fail {
			return errors.New("fixture cleanup refused")
		}
		return nil
	}
	if rep, ready := s.Ready(); !ready {
		t.Fatalf("one host blocked box: %+v", rep)
	}
	w := httptest.NewRecorder()
	s.handleStart(w, httptest.NewRequest("POST", "/start?host=demo.example&role=run&memory_max=268435456", nil))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "fixture cleanup refused") {
		t.Fatal(w.Code, w.Body)
	}
	if _, err := s.requestFamily(request{host: "other.example"}, RoleRun); err != nil {
		t.Fatal("unrelated host refused", err)
	}
	for _, path := range []string{"/start?host=demo.example&role=run", "/start?host=demo.example&gen=1", "/seed?host=demo.example", "/cmd?host=demo.example", "/tty?host=demo.example"} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, nil))
		if w.Code != 503 || !strings.Contains(w.Body.String(), "fixture cleanup refused") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	fail = false
	if rep, ready := s.Ready(); !ready {
		t.Fatal(rep)
	}
	if _, err := s.requestFamily(request{host: "demo.example"}, RoleRun); err != nil {
		t.Fatal("recovered host still refused", err)
	}
}

func TestNativeSweepKeepsPollingUntilSettled(t *testing.T) {
	unit := UnitName(RoleRun, "native.example")
	polls, stops := 0, 0
	s := &Server{CgroupRoot: t.TempDir(), cgroupWaitBudget: time.Second}
	s.Systemctl = func(_ context.Context, args ...string) (string, error) {
		switch args[0] {
		case "list-units":
			return unit + " loaded activating start", nil
		case "list-jobs":
			return "", nil
		case "stop":
			stops++
			return "", nil
		case "show":
			if strings.Join(args, " ") != "show -p ActiveState --value "+unit {
				t.Fatalf("unexpected proof %v", args)
			}
			polls++
			if polls < 3 {
				return "activating\n", nil
			}
			return "inactive\n", nil
		}
		t.Fatalf("unexpected command %v", args)
		return "", nil
	}
	w := httptest.NewRecorder()
	s.handleSweep(w, httptest.NewRequest("POST", "/sweep", nil))
	if w.Code != 200 || stops != 1 || polls != 3 {
		t.Fatalf("status=%d stops=%d polls=%d: %s", w.Code, stops, polls, w.Body)
	}
}
