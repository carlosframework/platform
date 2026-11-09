package instancectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorBundle(t *testing.T) {
	in := gvisorInputs{User: execsandbox.User{UID: 1001, GID: 1002, AdditionalGids: []uint32{}}, NOFILE: execsandbox.Rlimit{Type: "RLIMIT_NOFILE", Soft: 1024, Hard: 524288}, App: "/opt/carlos/versions/v1/demo", Live: "/run/carlos-control/exe/demo.example/live"}
	raw, layout, err := gvisorBundlePlan("demo.example", RoleRun, 0, in)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := gvisorBundlePlan("demo.example", RoleRun, 0, in)
	if err != nil || !bytes.Equal(raw, again) {
		t.Fatal("not deterministic", err)
	}
	var spec execsandbox.Spec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Version != "1.0.2" || !spec.Root.Readonly || spec.Root.Path != execsandbox.RootfsDir("run-demo.example") {
		t.Fatal(spec.Root)
	}
	if !reflect.DeepEqual(spec.Process.Args, []string{SystemBinary, "instance-exec", "--sandbox=gvisor", "run", "demo.example"}) || spec.Process.Cwd != "/data/instances/demo.example" {
		t.Fatal(spec.Process)
	}
	if !reflect.DeepEqual(spec.Process.Env, []string{"GOMEMLIMIT=241591905"}) || !spec.Process.NoNewPrivileges || !reflect.DeepEqual(spec.Process.Capabilities, execsandbox.EmptyCapabilities()) {
		t.Fatal(spec.Process)
	}
	if !reflect.DeepEqual(spec.Linux.Namespaces, []execsandbox.Namespace{{Type: "pid"}, {Type: "ipc"}, {Type: "uts"}, {Type: "mount"}, {Type: "network"}}) {
		t.Fatal(spec.Linux)
	}
	for _, set := range [][]string{spec.Process.Capabilities.Bounding, spec.Process.Capabilities.Effective, spec.Process.Capabilities.Inheritable, spec.Process.Capabilities.Permitted, spec.Process.Capabilities.Ambient} {
		if set == nil || len(set) != 0 {
			t.Fatal("guest capability set", set)
		}
	}
	if spec.Process.User.UID != 1001 || spec.Process.User.GID != 1002 || len(spec.Process.User.AdditionalGids) != 0 || !reflect.DeepEqual(spec.Process.Rlimits, []execsandbox.Rlimit{{Type: "RLIMIT_NOFILE", Soft: 1024, Hard: 524288}}) {
		t.Fatal(spec.Process)
	}
	if len(layout.Mounts) != 10 || !reflect.DeepEqual(layout.Mounts, spec.Mounts) {
		t.Fatal(layout)
	}
	for _, i := range []int{5, 6, 7} {
		if !reflect.DeepEqual(spec.Mounts[i].Options, []string{"bind", "ro"}) {
			t.Fatal(spec.Mounts[i])
		}
		changed := spec
		changed.Mounts = append([]execsandbox.Mount(nil), spec.Mounts...)
		changed.Mounts[i].Options = []string{"bind", "rw"}
		bad, _ := json.Marshal(changed)
		if execsandbox.CompareBundle(bad, raw) == nil {
			t.Fatal("writable bind accepted")
		}
	}
	in.Nonce = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	raw, _, err = gvisorBundlePlan(ProbeDirName, roleProbe, 0, in)
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(raw, &spec)
	if spec.Root.Path != execsandbox.RootfsDir("probe") || spec.Process.Cwd != "/data/instances/_probe" || !reflect.DeepEqual(spec.Process.Args, []string{SystemBinary, "instance-probe", "--sandbox=gvisor"}) || spec.Process.Env[1] != "CARLOS_GVISOR_PROBE_NONCE="+in.Nonce {
		t.Fatal(spec)
	}
	if _, ok := ParseRole("probe"); ok {
		t.Fatal("public probe role")
	}
}

func TestGVisorBundleAuthority(t *testing.T) {
	t.Run("valid-control", func(t *testing.T) {
		s, roots := gvisorAuthorityFixture(t)
		id, raw, err := s.writeGVisorBundle("demo.example", RoleRun, 0)
		if err != nil || id != "run-demo.example" || len(raw) == 0 {
			t.Fatalf("valid writer: id=%q err=%v", id, err)
		}
		for _, root := range roots {
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 1 || entries[0].Name() != id {
				t.Fatalf("writer did not reach target root %s: %v, %v", root, entries, err)
			}
		}
	})
	for _, tc := range []struct {
		name, host string
		role       Role
		gen        uint64
	}{
		{"generation", "demo.example", RoleRun, 1},
		{"seed", "demo.example", RoleSeed, 0},
		{"sidecar", "demo.example", RoleSidecar, 0},
		{"command", "demo.example", RoleCmd, 0},
		{"tty", "demo.example", RoleTTY, 0},
		{"worker", "demo.example", RoleWorker, 0},
		{"unknown-role", "demo.example", Role("other"), 0},
		{"empty-role", "demo.example", Role(""), 0},
		{"probe-as-run", "_probe", RoleRun, 0},
		{"probe-wrong-host", "demo.example", roleProbe, 0},
		{"probe-generation", "_probe", roleProbe, 1},
		{"traversal-host", "../bad", RoleRun, 0},
		{"empty-host", "", RoleRun, 0},
		{"slash-host", "demo.example/path", RoleRun, 0},
		{"nul-host", "demo.example\x00", RoleRun, 0},
		{"space-host", "demo example", RoleRun, 0},
	} {
		t.Run("refused/"+tc.name, func(t *testing.T) {
			s, roots := gvisorAuthorityFixture(t)
			if _, err := GVisorID(tc.host, tc.role, tc.gen); !errors.Is(err, execsandbox.ErrUnsupported) {
				t.Errorf("GVisorID refusal: got %v, want ErrUnsupported", err)
			}
			if _, _, err := s.writeGVisorBundle(tc.host, tc.role, tc.gen); !errors.Is(err, execsandbox.ErrUnsupported) {
				t.Errorf("writeGVisorBundle refusal: got %v, want ErrUnsupported", err)
			}
			for name, root := range roots {
				entries, err := os.ReadDir(root)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 0 {
					t.Errorf("%s target changed: %v", name, entries)
				}
			}
		})
	}
}

// The post-admission inputs stay valid even for a refused request. This isolates
// the first authority gate: later validation cannot make its regression pass.
// Filesystem callbacks replace only privileged I/O, and write to the very roots
// each assertion inspects. The valid control proves both callbacks write there.
func gvisorAuthorityFixture(t *testing.T) (*Server, map[string]string) {
	t.Helper()
	root := t.TempDir()
	s := &Server{ExeRoot: filepath.Join(root, "exe")}
	app := filepath.Join(root, "app")
	if err := os.WriteFile(app, []byte("fixture executable"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := ensureExe(s.ExeRoot, "demo.example", app, "demo.example"); err != nil {
		t.Fatal(err)
	}
	roots := map[string]string{"bundle": filepath.Join(root, "oci"), "rootfs": filepath.Join(root, "oci-rootfs")}
	for _, p := range roots {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	in := gvisorInputs{User: execsandbox.User{UID: 1000, GID: 1000}, NOFILE: execsandbox.Rlimit{Type: "RLIMIT_NOFILE", Soft: 1024, Hard: 524288}, App: app, Live: filepath.Join(s.ExeRoot, "demo.example", "live")}
	raw, layout, err := gvisorBundlePlan("demo.example", RoleRun, 0, in)
	if err != nil {
		t.Fatal(err)
	}
	s.gvisorBundleTestOps = &gvisorBundleOps{
		layout: func(string, Role, uint64) ([]byte, execsandbox.MountLayout, error) { return raw, layout, nil },
		writeRootfs: func(id string, p execsandbox.MountLayout) error {
			if !execsandbox.ValidID(id) {
				t.Fatalf("unsafe fixture id: %q", id)
			}
			for _, entry := range p.Skeleton {
				target := filepath.Join(roots["rootfs"], id, entry.Path)
				if entry.File {
					if err := os.WriteFile(target, nil, 0444); err != nil {
						return err
					}
				} else if err := os.MkdirAll(target, 0755); err != nil {
					return err
				}
			}
			return nil
		},
		writeBundle: func(id string, b []byte) error {
			if !execsandbox.ValidID(id) {
				t.Fatalf("unsafe fixture id: %q", id)
			}
			dir := filepath.Join(roots["bundle"], id)
			if err := os.Mkdir(dir, 0700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, "config.json"), b, 0600)
		},
		verify: func(host string, role Role, gen uint64) error {
			id, err := GVisorID(host, role, gen)
			if err != nil {
				return err
			}
			got, err := os.ReadFile(filepath.Join(roots["bundle"], id, "config.json"))
			if err != nil {
				return err
			}
			return execsandbox.CompareBundle(got, raw)
		},
	}
	return s, roots
}

func TestGVisorBundleIdentity(t *testing.T) {
	if GVisorUnitName("demo-test.example") != `carlos-instance-gvisor@demo\x2dtest.example.service` || GVisorUnitName("../bad") != "" {
		t.Fatal("unit name")
	}
	for _, raw := range []string{"root:x:0:0::/:/bin/sh\n", "carlos:x:0:1000::/:/bin/sh\n", "carlos:x:1000:0::/:/bin/sh\n", "carlos:x:1000:1000::/:/bin/sh\ncarlos:x:1001:1001::/:/bin/sh\n"} {
		if _, err := parseCarlosUser([]byte(raw)); err == nil {
			t.Fatal("unsafe passwd accepted")
		}
	}
	u, err := parseCarlosUser([]byte("carlos:x:1001:1002::/:/bin/false\n"))
	if err != nil || u.UID != 1001 || u.GID != 1002 {
		t.Fatal(u, err)
	}
}

func TestGVisorBundleNativeLimits(t *testing.T) {
	for _, tc := range []struct {
		out string
		ok  bool
	}{{"DefaultLimitNOFILE=524288\nDefaultLimitNOFILESoft=1024\n", true}, {"DefaultLimitNOFILE=524288\n", false}, {"DefaultLimitNOFILE=100\nDefaultLimitNOFILESoft=1024\n", false}, {"DefaultLimitNOFILE=infinity\nDefaultLimitNOFILESoft=1024\n", false}} {
		s := &Server{Systemctl: func(_ context.Context, args ...string) (string, error) {
			if !reflect.DeepEqual(args, []string{"show", "--property=DefaultLimitNOFILE", "--property=DefaultLimitNOFILESoft"}) {
				t.Fatalf("unexpected command: %v", args)
			}
			return tc.out, nil
		}}
		got, err := s.gvisorNOFILE()
		if (err == nil) != tc.ok {
			t.Fatal(tc.out, err)
		}
		if tc.ok && (got.Soft != 1024 || got.Hard != 524288 || got.Type != "RLIMIT_NOFILE") {
			t.Fatal(got)
		}
	}
}
