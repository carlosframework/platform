//go:build linux

package instanceexec

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancefs"
	"golang.org/x/sys/unix"
)

func TestGVisorProbeNonce(t *testing.T) {
	for _, nonce := range []string{"", "root-challenge-one", "root-challenge-two"} {
		t.Setenv("CARLOS_GVISOR_PROBE_NONCE", nonce)
		raw, err := json.Marshal(gvisorProbeChecks())
		if err != nil {
			t.Fatal(err)
		}
		var report map[string]any
		if err := json.Unmarshal(raw, &report); err != nil {
			t.Fatal(err)
		}
		if nonce == "" {
			if _, ok := report["nonce"]; ok {
				t.Fatal("empty nonce changed legacy report shape")
			}
		} else if report["nonce"] != nonce {
			t.Fatalf("nonce=%v, want %q", report["nonce"], nonce)
		}
	}
}

func TestGVisorLaunchValidation(t *testing.T) {
	const host = "gvisor.example.com"
	for _, flags := range [][]string{
		{"--rootfs"}, {"--claim-reservation=" + instancectl.ClaimExecSnapshot},
	} {
		args := append([]string{"--sandbox=gvisor"}, flags...)
		if _, err := parseExecArgs(append(args, "run", host)); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	for _, role := range []string{"seed", "sidecar", "cmd", "tty", "worker"} {
		if _, err := parseExecArgs([]string{"--sandbox=gvisor", role, host}); err == nil {
			t.Errorf("accepted role %s", role)
		}
	}
	for _, inst := range []string{host + ":1", "../escape", "", "/absolute"} {
		if _, err := parseExecArgs([]string{"--sandbox=gvisor", "run", inst}); err == nil {
			t.Errorf("accepted instance %q", inst)
		}
	}
	for _, mode := range []string{"auto", "systemd", "bogus"} {
		if _, err := parseExecArgs([]string{"--sandbox=" + mode, "run", host}); err == nil {
			t.Errorf("accepted explicit mode %q", mode)
		}
	}
	c, err := parseExecArgs([]string{"--sandbox=gvisor", "run", host})
	if err != nil || c.sandbox != execsandbox.EffectiveGVisor {
		t.Fatalf("gvisor parse: %+v %v", c, err)
	}
	native, err := parseExecArgs([]string{"run", host})
	if err != nil || native.sandbox != execsandbox.EffectiveSystemd || reflect.ValueOf(native.launcher()).Pointer() != reflect.ValueOf(scopedInit).Pointer() {
		t.Fatalf("native launcher changed: %+v %v", native, err)
	}
	t.Setenv("GOMEMLIMIT", "241591905")
	for _, tc := range []struct {
		name   string
		change func(*instancectl.Launch)
	}{
		{"schema", func(l *instancectl.Launch) { l.Schema++ }},
		{"host", func(l *instancectl.Launch) { l.Host = "not a host" }},
		{"binding", func(l *instancectl.Launch) { l.Host = "other.example.com" }},
		{"empty argv", func(l *instancectl.Launch) { l.Argv = nil }},
		{"outside executable", func(l *instancectl.Launch) { l.Argv[0] = "/bin/sh" }},
		{"other executable", func(l *instancectl.Launch) { l.Argv[0] = LiveDir + "/other.example.com" }},
		{"traversal", func(l *instancectl.Launch) { l.Argv[0] = LiveDir + "/../live/" + host }},
		{"environment", func(l *instancectl.Launch) { l.Env = []string{"invalid"} }},
		{"valid", func(l *instancectl.Launch) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := t.TempDir()
			l := instancectl.Launch{Schema: instancectl.LaunchSchema, Host: host, Argv: []string{LiveDir + "/" + host}}
			tc.change(&l)
			writeLaunch(t, filepath.Join(data, "instances", host), instancectl.RoleRun, l)
			var got captured
			err := execLaunch(data, c.role, c.inst, gvisorLauncher(got.exec, os.Getenv))
			if tc.name == "valid" {
				if err != nil || got.calls != 1 {
					t.Fatalf("valid launch: %v %+v", err, got)
				}
			} else if err == nil || got.calls != 0 {
				t.Fatalf("unsafe launch: %v %+v", err, got)
			}
		})
	}
	for _, component := range []string{"leaf", "parent"} {
		t.Run("symlink "+component, func(t *testing.T) {
			data := t.TempDir()
			dir := filepath.Join(data, "instances", host)
			writeLaunch(t, dir, instancectl.RoleRun, instancectl.Launch{Schema: 1, Host: host, Argv: []string{LiveDir + "/" + host}})
			path := filepath.Join(dir, "launch.run.json")
			if component == "parent" {
				path = filepath.Join(data, "instances")
			}
			if err := os.Rename(path, path+"-real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+"-real", path); err != nil {
				t.Fatal(err)
			}
			var got captured
			err := execLaunch(data, c.role, c.inst, gvisorLauncher(got.exec, os.Getenv))
			if !errors.Is(err, instancefs.ErrSymlink) || got.calls != 0 {
				t.Fatalf("symlink: %v %+v", err, got)
			}
		})
	}
}

func TestGVisorGuestMemoryLimit(t *testing.T) {
	const host = "gvisor.example.com"
	t.Setenv("GOMEMLIMIT", "241591905")
	var got captured
	launch := gvisorLauncher(got.exec, os.Getenv)
	// The trusted value must already be captured when launch JSON is read.
	t.Setenv("GOMEMLIMIT", "1")
	data := t.TempDir()
	writeLaunch(t, filepath.Join(data, "instances", host), instancectl.RoleRun, instancectl.Launch{
		Schema: 1, Host: host, Argv: []string{LiveDir + "/" + host},
		Env: []string{"GOMEMLIMIT=1", "KEEP=yes", "GOMEMLIMIT=off", "GOMEMLIMIT=999999999999"},
	})
	if err := execLaunch(data, instancectl.RoleRun, host, launch); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.env, []string{"KEEP=yes", "GOMEMLIMIT=241591905"}) {
		t.Fatalf("env = %v", got.env)
	}
	for _, bad := range []string{"", "off", "0", "241591905\x00"} {
		var got captured
		if err := gvisorLauncher(got.exec, func(string) string { return bad })("app", nil, []string{"GOMEMLIMIT=241591905"}); err == nil || got.calls != 0 {
			t.Errorf("invalid trusted limit %q: %v, calls=%d", bad, err, got.calls)
		}
	}
}

func TestGVisorExitRecordOwned(t *testing.T) {
	const host = "gvisor.example.com"
	const inv = "deadbeefdeadbeefdeadbeefdeadbeef"
	env := envOf(map[string]string{"INVOCATION_ID": inv, "SERVICE_RESULT": "exit-code", "EXIT_CODE": "exited", "EXIT_STATUS": "3"})
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	makeRun := func() string {
		run := t.TempDir()
		if err := os.MkdirAll(filepath.Join(run, "instances", host), 0o700); err != nil {
			t.Fatal(err)
		}
		return run
	}
	run, native := makeRun(), makeRun()
	// Ordinary tests use their current identity; the root runner checks carlos.
	if err := writeExitRecordOwned(run, instancectl.RoleRun, host, env, now, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if err := writeExitRecord(native, instancectl.RoleRun, host, env, now); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join("instances", host, instancectl.ExitRecordName(instancectl.RoleRun, inv))
	path := filepath.Join(run, name)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n, err := os.ReadFile(filepath.Join(native, name))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, n) {
		t.Fatalf("record changed:\n%s\n%s", b, n)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["kind"]; ok {
		t.Fatal("kind added")
	}
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	if st.Uid != uint32(os.Getuid()) || st.Gid != uint32(os.Getgid()) || st.Mode&0o777 != 0o600 {
		t.Fatalf("stat: %+v", st)
	}
	if err := writeExitRecordOwned(run, instancectl.RoleRun, host, env, now, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("overwrote record")
	}
	for _, component := range []string{"leaf", "parent"} {
		t.Run(component, func(t *testing.T) {
			run := makeRun()
			link := filepath.Join(run, name)
			targetDir := t.TempDir()
			targetFile := filepath.Join(targetDir, instancectl.ExitRecordName(instancectl.RoleRun, inv))
			target := targetFile
			if component == "parent" {
				link = filepath.Join(run, "instances", host)
				target = targetDir
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			err := writeExitRecordOwned(run, instancectl.RoleRun, host, env, now, os.Getuid(), os.Getgid())
			refused := errors.Is(err, instancefs.ErrSymlink)
			if component == "leaf" && err != nil {
				// O_EXCL can refuse the leaf before openat2 resolves the symlink.
				refused = refused || errors.Is(err, os.ErrExist) || err.Error() == "record for invocation "+inv+" already exists"
			}
			if !refused {
				t.Errorf("unexpected %s symlink refusal: %v", component, err)
			}
			if _, err := os.Lstat(targetFile); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s symlink target gained a record: %v", component, err)
			}
		})
	}
	for _, args := range [][]string{{"--sandbox=gvisor", "--rootfs", "run", host}, {"--sandbox=gvisor", "seed", host}, {"--sandbox=gvisor", "run", host + ":1"}} {
		if _, err := parseExitArgs(args); err == nil {
			t.Errorf("exit accepted %v", args)
		}
	}
	// Parse/write failures remain advisory: RunExit must return to its caller.
	t.Setenv("INVOCATION_ID", "bad")
	RunExit([]string{"--sandbox=gvisor", "--run-dir=" + run, "run", host})
	RunExit([]string{"--sandbox=gvisor", "seed", host})
	after, err := os.ReadFile(path)
	if err != nil || !strings.EqualFold(string(after), string(b)) {
		t.Fatalf("changed original: %v", err)
	}
}
