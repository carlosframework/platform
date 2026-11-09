//go:build linux && rootrunner

package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

// This witnesses the production /stop handler, systemd state and cgroup proof.
// The gVisor-named fixture runs sleep, not runsc; runtime isolation is not claimed.
func TestRootGVisorStopProof(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("requires the throwaway root runner")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ctl := func(ctx context.Context, args ...string) (string, error) {
		b, e := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		return string(b), e
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := ctl(ctx, args...)
		if err != nil {
			t.Fatalf("systemctl %v: %v: %s", args, err, out)
		}
		return out
	}
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	host := "gs" + hex.EncodeToString(nonce[:]) + ".example"
	native, gvisor := instancectl.UnitName(instancectl.RoleRun, host), instancectl.GVisorUnitName(host)
	slice := instancectl.SliceName(host)
	parents := []string{slice, "carlos-instances.slice", "carlos.slice"}
	for _, unit := range append([]string{native, gvisor}, parents...) {
		raw := must("show", "-p", "ActiveState", unit)
		if !strings.Contains(raw, "ActiveState=inactive\n") {
			t.Fatalf("fixture unit already used: %s %s", unit, raw)
		}
	}
	var files, dirs []string
	t.Cleanup(func() {
		clean, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		for _, unit := range []string{native, gvisor} {
			_, _ = ctl(clean, "stop", unit)
		}
		for _, path := range files {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
		}
		_, _ = ctl(clean, "daemon-reload")
		for _, unit := range parents {
			_, _ = ctl(clean, "stop", unit)
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			if err := os.Remove(dirs[i]); err != nil && !os.IsNotExist(err) {
				t.Errorf("fixture cleanup %s: %v", dirs[i], err)
			}
		}
	})
	install := func(unit string) {
		t.Helper()
		path := filepath.Join("/run/systemd/system", unit)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, path)
		body := fmt.Sprintf("[Unit]\nDescription=Task 5 stop proof fixture\n[Service]\nType=exec\nExecStart=/bin/sleep infinity\nSlice=%s\nKillMode=control-group\nTimeoutStopSec=3s\n", slice)
		if unit == gvisor {
			body += "ExecStop=/bin/kill -TERM $MAINPID\nKillSignal=SIGCONT\n"
		}
		_, err = f.WriteString(body)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
		must("daemon-reload")
	}
	for _, dir := range []string{"/run/carlos-control", "/run/carlos-control/oci", "/var/lib/carlos", "/var/lib/carlos/oci-rootfs"} {
		if err := os.Mkdir(dir, 0700); err == nil {
			dirs = append(dirs, dir)
		} else if !os.IsExist(err) {
			t.Fatal(err)
		}
	}
	id, err := instancectl.GVisorID(host, instancectl.RoleRun, 0)
	if err != nil {
		t.Fatal(err)
	}
	artifacts := []string{execsandbox.BundleDir(id), execsandbox.RootfsDir(id)}
	makeArtifacts := func() {
		t.Helper()
		for _, dir := range artifacts {
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			dirs = append(dirs, dir)
		}
	}
	s := &instancectl.Server{Systemctl: ctl, CgroupRoot: "/sys/fs/cgroup", SandboxConfigErr: execsandbox.ErrRunsc}
	handler := s.Handler()
	stop := func() {
		t.Helper()
		path := "/stop?host=" + host + "&role=run"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx))
		if w.Code != http.StatusNoContent {
			t.Fatalf("/stop: %d %s; want %d", w.Code, w.Body, http.StatusNoContent)
		}
	}
	show := func(unit string) string {
		raw := must("show", "-p", "Id,LoadState,ActiveState,SubState,Job,ControlPID,MainPID,ExecMainStatus,Result,InvocationID,ControlGroup", unit)
		t.Logf("%s:\n%s", unit, raw)
		return raw
	}
	checkRemoved := func() {
		t.Helper()
		for _, dir := range artifacts {
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Fatalf("kept artifact %s: %v", dir, err)
			}
		}
	}
	install(native)
	if raw := show(native); !strings.Contains(raw, "LoadState=loaded\n") || !strings.Contains(raw, "Job=\n") {
		t.Fatal(raw)
	}
	if raw := show(gvisor); !strings.Contains(raw, "LoadState=not-found\n") {
		t.Fatal(raw)
	}
	makeArtifacts()
	stop()
	checkRemoved()
	install(gvisor)
	for _, unit := range []string{native, gvisor} {
		must("start", unit)
		if raw := show(unit); !strings.Contains(raw, "ActiveState=active\n") {
			t.Fatal(raw)
		}
		makeArtifacts()
		stop()
		checkRemoved()
		if raw := show(unit); !strings.Contains(raw, "ActiveState=inactive\n") || !strings.Contains(raw, "MainPID=0\n") || !strings.Contains(raw, "ControlPID=0\n") {
			t.Fatal(raw)
		}
	}
	t.Log("loaded-inactive, not-found and running native/gVisor fixtures: PASS")
}
