//go:build linux

package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

func replicaHealthFixture(t *testing.T) (string, func(), *atomic.Int64) {
	t.Helper()
	dir, err := os.MkdirTemp("", "rh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, ".replicas", "health.sock")
	var reads atomic.Int64
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serveReplicaHealth(ctx, path, func() map[string]replicas.Snapshot {
			reads.Add(1)
			return map[string]replicas.Snapshot{"shop.example.com": {Host: "shop.example.com", Incarnation: "private-lifetime", Revision: 7}}
		})
	}()
	var stopped atomic.Bool
	stop := func() {
		if stopped.Swap(true) {
			return
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("snapshot shutdown did not join")
		}
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm() == 0600 {
			break
		}
		select {
		case err := <-done:
			stopped.Store(true)
			cancel()
			t.Fatalf("socket startup: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("socket never became ready")
		}
		time.Sleep(time.Millisecond)
	}
	return path, stop, &reads
}

func TestReplicaHealthSocketMode(t *testing.T) {
	path, stop, _ := replicaHealthFixture(t)
	for p, mode := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700} {
		info, err := os.Lstat(p)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v", p, info, err)
		}
		if info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			t.Fatal("not agent-owned")
		}
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	res, err := client.Get("http://local/replica-health")
	if err != nil {
		t.Fatal(err)
	}
	var snapshots map[string]replicas.Snapshot
	err = json.NewDecoder(res.Body).Decode(&snapshots)
	res.Body.Close()
	if err != nil || snapshots["shop.example.com"].Incarnation != "private-lifetime" {
		t.Fatalf("snapshot=%+v err=%v", snapshots, err)
	}
	// Another listener must not unlink the first one's socket.
	if err := serveReplicaHealth(t.Context(), path, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second listener: %v", err)
	}
	stop()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket remains: %v", err)
	}
}

func TestReplicaHealthNamespace(t *testing.T) {
	if os.Getenv("CARLOS_REPLICA_NAMESPACE_CHILD") == "1" {
		path := os.Getenv("CARLOS_REPLICA_NAMESPACE_PATH")
		if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
			t.Fatal(err)
		}
		// The tenant template replaces /run/carlos with a private tmpfs.
		// Apply the same mount to the fixture's runtime directory.
		if err := syscall.Mount("tmpfs", filepath.Dir(filepath.Dir(path)), "tmpfs", syscall.MS_RDONLY, "mode=0755"); err != nil {
			t.Fatal(err)
		}
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			t.Fatal("tenant reached health socket")
		}
		return
	}
	path, _, reads := replicaHealthFixture(t)
	unit, err := unitsFS.ReadFile("units/carlos-instance@.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "TemporaryFileSystem=/run/carlos:ro") {
		t.Fatal("tenant no longer hides runtime directory")
	}
	for _, line := range strings.Split(string(unit), "\n") {
		if strings.HasPrefix(line, "Bind") && strings.Contains(line, "/.replicas") {
			t.Fatal("tenant exposes snapshot directory")
		}
	}
	// Neither the public listener nor the authenticated app door installs
	// the snapshot handler. An app URL cannot invoke its read callback.
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"public.example.com", "shop.example.com"} {
		for _, urlPath := range []string{"/replica-health", "/__carlos/replica-probe"} {
			r := httptest.NewRequest("GET", "http://"+host+urlPath, nil)
			r.Header.Set("X-Carlos-Replica-Probe", "1")
			w := httptest.NewRecorder()
			e.ServeHTTP(w, r)
			if w.Code == 200 || strings.Contains(w.Body.String(), "private-lifetime") || reads.Load() != 0 {
				t.Fatal("public request read health snapshot")
			}
		}
	}
	t.Run("tenant-mount", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReplicaHealthNamespace$", "-test.timeout=8s")
		cmd.Env = append(os.Environ(), "CARLOS_REPLICA_NAMESPACE_CHILD=1", "CARLOS_REPLICA_NAMESPACE_PATH="+path)
		cmd.Dir = filepath.Dir(path)
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}, GidMappingsEnableSetgroups: false}
		out, err := cmd.CombinedOutput()
		if errors.Is(err, syscall.EPERM) {
			t.Skipf("unprivileged mount namespace unavailable: %v", err)
		}
		if err != nil {
			t.Fatalf("namespace witness: %v\n%s", err, out)
		}
	})
}
