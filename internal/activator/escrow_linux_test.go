//go:build linux

package activator

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
)

// Review Focus 5: a tenant plants a symlink, a FIFO or a 2 GiB file at one
// of the escrowed names. The sweep refuses that item without following,
// blocking or reading past 1 MiB, publishes nothing for it, names the host
// failing, and still escrows the rest.
func TestEscrowReadRefusesLinkFIFOAndOversize(t *testing.T) {
	for _, tc := range []struct {
		name, item string
		plant      func(t *testing.T, path string)
	}{
		{name: "symlink at the env", item: "env.sealed", plant: func(t *testing.T, path string) {
			secret := filepath.Join(t.TempDir(), "litestream.env")
			if err := os.WriteFile(secret, []byte("AWS_SECRET=planted\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(secret, path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "fifo at instance.key", item: "instance.key.sealed", plant: func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "2 GiB at report.token", item: "report.token.sealed", plant: func(t *testing.T, path string) {
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := f.Truncate(2 << 30); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, rt := escrowBackend(t, escrowHost)
			files := map[string]string{"instance.key": "ik", "report.token": "rt"}
			env := envA
			var path string
			switch tc.item {
			case "env.sealed":
				path, env = b.pathsFor(rt).envFile, ""
			case "instance.key.sealed":
				delete(files, "instance.key")
				path = filepath.Join(filesDirOf(b, rt), "instance.key")
			case "report.token.sealed":
				delete(files, "report.token")
				path = filepath.Join(filesDirOf(b, rt), "report.token")
			}
			if env != "" {
				writeEnv(t, b, rt, env)
			}
			writeFiles(t, b, rt, files)
			tc.plant(t, path)

			done := make(chan EscrowSweepReport, 1)
			goTracked(func() { done <- b.EscrowSweep(context.Background(), []registry.Route{rt}) })
			var rep EscrowSweepReport
			select {
			case rep = <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("the sweep blocked on the planted file")
			}
			if len(rep.Failing) != 1 || rep.Failing[0] != rt.Host {
				t.Fatalf("sweep: %+v, want the host failing", rep)
			}
			m := loadManifest(t, b, rt)
			if _, ok := m.Platform[tc.item]; ok {
				t.Fatalf("%s was published", tc.item)
			}
			// The rest is escrowed.
			for _, item := range []string{"env.sealed", "instance.key.sealed", "report.token.sealed"} {
				if item == tc.item {
					continue
				}
				if _, ok := m.Platform[item]; !ok {
					t.Errorf("%s was not escrowed beside the refused item", item)
				}
			}
			for key, body := range prefixObjects(t, b, rt) {
				if bytes.Contains(body, []byte("planted")) {
					t.Fatalf("%s holds the link target's bytes", key)
				}
			}
		})
	}
}

// P2-5: on the pre-3a paths (no sealing key and no escrow in the bucket,
// or no files store), the mode decides before any escrow-specific check of
// the trio: a valid env and a FIFO at <host>/instance.key launch exactly as
// before 3a, through the real wake.
func TestFallbackIgnoresARefusedTrioPath(t *testing.T) {
	for _, mode := range []string{"no key, no escrow", "no files store"} {
		t.Run(mode, func(t *testing.T) {
			s := escrowService(t, escrowHost)
			if mode == "no key, no escrow" {
				s.b.EscrowKeys = appconfig.Keys{}
			} else {
				s.b.FilesStore = nil
			}
			writeEnv(t, s.b, s.rt, envA)
			writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "app"})
			if err := syscall.Mkfifo(filepath.Join(filesDirOf(s.b, s.rt), "instance.key"), 0o600); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			goTracked(func() { _, err := s.wakeForTest(context.Background()); done <- err })
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("wake: %v\n%s", err, s.ctl.joined())
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the wake blocked on the FIFO")
			}
			if got := launchToken(t, s.b, s.rt); got != "tok-a" {
				t.Fatalf("launch token %q, want the env's", got)
			}
		})
	}
}
