//go:build linux

package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"golang.org/x/sys/unix"
)

func TestExecSandboxHostEnvironmentRegularFile(t *testing.T) {
	for _, kind := range []string{"fifo", "directory"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "host.env")
			var err error
			if kind == "fifo" {
				err = unix.Mkfifo(path, 0600)
			} else {
				err = os.Mkdir(path, 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			f, err := openSandboxHostEnvironment(path)
			if f != nil {
				f.Close()
			}
			if err == nil {
				t.Error("opener accepted non-regular host.env")
			}
			a := systemApplier{sandboxEnvironment: func() (func(string) string, error) {
				return sandboxHostEnvironmentAt(path)
			}}
			mode, err := a.sandboxMode()
			if mode != execsandbox.EffectiveGVisor || !errors.Is(err, errExecSandboxFloor) {
				t.Fatalf("floor = %s, %v; want strict refusal", mode, err)
			}
		})
	}
}

func TestExecSandboxStatusHostEnvironmentFiles(t *testing.T) {
	for _, kind := range []string{"fifo", "directory", "symlink", "oversize", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "host.env")
			var err error
			switch kind {
			case "fifo":
				err = unix.Mkfifo(path, 0600)
			case "directory":
				err = os.Mkdir(path, 0700)
			case "symlink":
				err = os.Symlink("missing", path)
			case "oversize":
				err = os.WriteFile(path, make([]byte, (1<<20)+1), 0600)
			case "invalid":
				err = os.WriteFile(path, []byte("CARLOS_EXEC_SANDBOX=broken\n"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			read := func() (func(string) string, error) { return sandboxHostEnvironmentAt(path) }
			if err := sandboxEnvironmentProblem(read); err == nil || !strings.Contains(err.Error(), "/etc/carlos/host.env") {
				t.Fatalf("problem=%v", err)
			}
			a := systemApplier{sandboxEnvironment: read}
			if mode, err := a.sandboxMode(); mode != execsandbox.EffectiveGVisor || !errors.Is(err, errExecSandboxFloor) {
				t.Fatal(mode, err)
			}
		})
	}
}
