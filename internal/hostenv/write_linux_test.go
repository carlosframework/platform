//go:build linux

package hostenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// U3 (census condition 2 on runHostEnv): write's path is fixed, and the
// file is written only through etc and etc/carlos held by descriptor,
// each a real directory this user owns and nobody else can write.
func TestWriteGoesOnlyThroughDirectoriesRootAloneCanWrite(t *testing.T) {
	read := func(root string) string {
		b, _ := os.ReadFile(filepath.Join(root, "etc", "carlos", "host.env"))
		return string(b)
	}
	t.Run("lands whole, and replaces whole", func(t *testing.T) {
		root := withHostEnvRoot(t)
		if err := writeHostEnv(root, []byte("CARLOS_REGION=ie\n")); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(filepath.Join(root, "etc", "carlos"))
		if err != nil || fi.Mode().Perm()&0o022 != 0 || !fi.IsDir() {
			t.Fatalf("created directory %v %v", fi, err)
		}
		first, err := os.Stat(filepath.Join(root, "etc", "carlos", "host.env"))
		if err != nil {
			t.Fatal(err)
		}
		if err := writeHostEnv(root, []byte("CARLOS_REGION=uk\n")); err != nil {
			t.Fatal(err)
		}
		f, err := os.Stat(filepath.Join(root, "etc", "carlos", "host.env"))
		if err != nil || f.Mode().Perm() != 0o600 || read(root) != "CARLOS_REGION=uk\n" {
			t.Fatalf("host.env %v %v %q", f, err, read(root))
		}
		// Replaced by rename, not rewritten in place: a reader holding the
		// old file never sees part of the new one.
		if os.SameFile(first, f) {
			t.Fatal("host.env was rewritten in place")
		}
		ents, _ := os.ReadDir(filepath.Join(root, "etc", "carlos"))
		if len(ents) != 1 {
			t.Fatalf("left behind: %v", ents)
		}
	})
	for name, spoil := range map[string]func(t *testing.T, root string){
		"a group-writable etc/carlos": func(t *testing.T, root string) {
			dir := filepath.Join(root, "etc", "carlos")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o775); err != nil {
				t.Fatal(err)
			}
		},
		"a world-writable etc": func(t *testing.T, root string) {
			if err := os.Chmod(filepath.Join(root, "etc"), 0o757); err != nil {
				t.Fatal(err)
			}
		},
		"an etc/carlos another user owns": func(t *testing.T, root string) {
			if err := os.Mkdir(filepath.Join(root, "etc", "carlos"), 0o755); err != nil {
				t.Fatal(err)
			}
			was := hostEnvOwner
			hostEnvOwner = func() int { return was() + 1 }
			t.Cleanup(func() { hostEnvOwner = was })
		},
		"a symlinked etc/carlos": func(t *testing.T, root string) {
			elsewhere := safeDir(t)
			if err := os.Symlink(elsewhere, filepath.Join(root, "etc", "carlos")); err != nil {
				t.Fatal(err)
			}
		},
		"a symlinked etc, an ancestor": func(t *testing.T, root string) {
			elsewhere := safeDir(t)
			if err := os.Mkdir(filepath.Join(elsewhere, "carlos"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(root, "etc")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(root, "etc")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := withHostEnvRoot(t)
			spoil(t, root)
			err := writeHostEnv(root, []byte("CARLOS_REGION=ie\n"))
			if err == nil || !strings.Contains(err.Error(), "is not a directory only root can write") {
				t.Fatalf("%v", err)
			}
			if got := read(root); got != "" {
				t.Fatalf("wrote %q", got)
			}
		})
	}
}

// safeDir is a directory that passes every check but the one under test:
// this user's, 0755 whatever the umask, so a symlink to it is refused only
// for being a symlink.
func safeDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDepartureHostEnvKeys(t *testing.T) {
	env := today()
	env["CARLOS_HA_FIXED_BOX_IDENTITIES"] = `{"peer":"i-1123456789abcdef0", "other":"i-2123456789abcdef0"}`
	env["CARLOS_TERMINATION_QUEUE_URL"] = "https://sqs.eu-west-1.amazonaws.com/123456789012/terminations"
	p := &fakeParams{vals: map[string]string{}}
	if _, err := Seed(t.Context(), p, "example", "ie", env); err != nil {
		t.Fatal(err)
	}
	body, err := Fetch(t.Context(), p, "example", "ie")
	if err != nil {
		t.Fatal(err)
	}
	root := withHostEnvRoot(t)
	if err = writeHostEnv(root, body); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "etc", "carlos", "host.env")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"CARLOS_HA_FIXED_BOX_IDENTITIES", "CARLOS_TERMINATION_QUEUE_URL"} {
		if !Allowed(key) || got[key] != env[key] {
			t.Fatalf("key=%s got=%q", key, got[key])
		}
	}
	cmd := exec.Command("bash", "--noprofile", "--norc", "-c", `. "$1"; printf '%s' "$CARLOS_HA_FIXED_BOX_IDENTITIES"`, "host-env", path)
	output, err := cmd.Output()
	if err != nil || string(output) != env["CARLOS_HA_FIXED_BOX_IDENTITIES"] {
		t.Fatalf("shell parse: %q %v", output, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode=%v", info.Mode())
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		t.Fatalf("owner=%v", info.Sys())
	}
}

func TestDepartureHostEnvRejectsUnsafeBindings(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{"peer":"$(id)"}`, `{"peer":"i-1123456789abcdef0'"}`, "{\n\"peer\":\"i-1123456789abcdef0\"}", `{"peer/other":"i-1123456789abcdef0"}`, `{"peer":"wrong"}`} {
		if _, err := Render(map[string]string{"CARLOS_HA_FIXED_BOX_IDENTITIES": raw}); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	if _, err := Render(map[string]string{"CARLOS_HIBERNATE_PREFIX": `{"peer":"i-1123456789abcdef0"}`}); err == nil {
		t.Fatal("JSON exception escaped its key")
	}
}

func TestDemoAPIHostEnvWrite(t *testing.T) {
	root := withHostEnvRoot(t)
	for _, present := range []bool{true, false} {
		env := today()
		if present {
			env["CARLOS_DEMO_API_ORIGIN"] = "https://example.com"
			env["CARLOS_DEMO_API_CONSOLE_ORIGIN"] = "https://console.example.com"
		}
		body, err := Render(env)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeHostEnv(root, body); err != nil {
			t.Fatal(err)
		}
		body, err = os.ReadFile(filepath.Join(root, "etc", "carlos", "host.env"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := Parse(body)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"CARLOS_DEMO_API_ORIGIN", "CARLOS_DEMO_API_CONSOLE_ORIGIN"} {
			if got[k] != env[k] {
				t.Errorf("write round trip lost %s", k)
			}
		}
	}
}
