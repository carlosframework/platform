package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/registry"
)

func TestClaimLaunchShapeSidecarInspection(t *testing.T) {
	const host = "claim-sidecar.example"
	rt := registry.Route{Host: host}

	t.Run("proven absent", func(t *testing.T) {
		b := &ExecBackend{ServedPools: eligibleSharedPools, DataDir: t.TempDir()}
		if err := b.claimLaunchShape(rt); err != nil {
			t.Fatalf("claimLaunchShape: %v", err)
		}
	})

	t.Run("present", func(t *testing.T) {
		b := &ExecBackend{ServedPools: eligibleSharedPools, DataDir: t.TempDir()}
		if err := os.WriteFile(filepath.Join(b.DataDir, host+"-sidecar.env"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := b.claimLaunchShape(rt); !errors.Is(err, hostbox.ErrUnsupported) {
			t.Fatalf("claimLaunchShape error = %v, want unsupported", err)
		}
	})

	t.Run("symlink loop", func(t *testing.T) {
		b := &ExecBackend{ServedPools: eligibleSharedPools, DataDir: t.TempDir()}
		path := filepath.Join(b.DataDir, host+"-sidecar.env")
		if err := os.Symlink(filepath.Base(path), path); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !errors.Is(err, syscall.ELOOP) {
			t.Fatalf("fixture os.Stat error = %v, want ELOOP", err)
		}
		if err := b.claimLaunchShape(rt); !errors.Is(err, syscall.ELOOP) {
			t.Fatalf("claimLaunchShape error = %v, want ELOOP", err)
		}
	})

	t.Run("permission denied", func(t *testing.T) {
		parent := t.TempDir()
		dataDir := filepath.Join(parent, "data")
		if err := os.Mkdir(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dataDir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dataDir, 0o700) })
		path := filepath.Join(dataDir, host+"-sidecar.env")
		if _, err := os.Stat(path); !errors.Is(err, syscall.EACCES) {
			t.Skipf("fixture cannot produce EACCES: %v", err)
		}
		b := &ExecBackend{ServedPools: eligibleSharedPools, DataDir: dataDir}
		if err := b.claimLaunchShape(rt); !errors.Is(err, syscall.EACCES) {
			t.Fatalf("claimLaunchShape error = %v, want EACCES", err)
		}
	})
}

func TestClaimLaunchRolesPropagatesInjectedInspectionErrors(t *testing.T) {
	b := &ExecBackend{ServedPools: eligibleSharedPools, DataDir: t.TempDir()}
	for _, want := range []error{syscall.EACCES, syscall.EIO, syscall.ELOOP} {
		t.Run(want.Error(), func(t *testing.T) {
			roles, err := b.claimLaunchRoles(registry.Route{Host: "claim-sidecar.example"}, func(string) (os.FileInfo, error) {
				return nil, want
			})
			if roles != nil || !errors.Is(err, want) {
				t.Fatalf("roles=%v error=%v, want nil roles and %v", roles, err, want)
			}
		})
	}
}

func TestEnsureClaimAdminTokenInspectsSidecarBeforeAuthorize(t *testing.T) {
	const host = "claim-sidecar.example"
	b := &ExecBackend{ServedPools: eligibleSharedPools, DataDir: t.TempDir()}
	path := filepath.Join(b.DataDir, host+"-sidecar.env")
	if err := os.Symlink(filepath.Base(path), path); err != nil {
		t.Fatal(err)
	}
	rt := registry.Route{Host: host, Socket: "/run/carlos/claim-sidecar.sock", DBPath: "/data/claim-sidecar.db"}
	authorized := 0
	err := b.EnsureClaimAdminToken(context.Background(), rt, func(_ context.Context, write func() error) error {
		authorized++
		return write()
	})
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("EnsureClaimAdminToken error = %v, want ELOOP", err)
	}
	if authorized != 0 {
		t.Fatalf("authorize called %d times after sidecar inspection failed", authorized)
	}
}
