//go:build linux

package instanceexec

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
)

func writeLaunch(t *testing.T, dir string, role instancectl.Role, l instancectl.Launch) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, instancectl.LaunchFileName(role)), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

type captured struct {
	argv0 string
	argv  []string
	env   []string
	calls int
}

func (c *captured) exec(argv0 string, argv, env []string) error {
	c.calls++
	c.argv0, c.argv, c.env = argv0, argv, env
	return nil
}

func TestExecLaunchExecsExactlyWhatTheAgentWrote(t *testing.T) {
	data := t.TempDir()
	iid := "bill.example.com"
	dir := filepath.Join(data, "instances", iid)
	writeLaunch(t, dir, instancectl.RoleRun, instancectl.Launch{
		Schema: 1, Host: "bill.example.com",
		Argv: []string{"/opt/carlos/live/bill.example.com", "--socket", "/run/carlos/instances/bill.example.com/app.sock", "--db", "/data/instances/bill.example.com/bill.example.com.db"},
		Env:  []string{"PATH=/usr/bin", "CARLOS_ADMIN_TOKEN=abc"},
	})
	var c captured
	if err := execLaunch(data, instancectl.RoleRun, iid, c.exec); err != nil {
		t.Fatalf("execLaunch: %v", err)
	}
	if c.calls != 1 || c.argv0 != "/opt/carlos/live/bill.example.com" || len(c.argv) != 5 || c.argv[2] != "/run/carlos/instances/bill.example.com/app.sock" {
		t.Errorf("exec = %+v", c)
	}
	if len(c.env) != 2 || c.env[1] != "CARLOS_ADMIN_TOKEN=abc" {
		t.Errorf("env = %v", c.env)
	}
}

func TestExecLaunchRefusesAnArgv0OutsideTheLiveDir(t *testing.T) {
	data := t.TempDir()
	iid := "h.example.com"
	dir := filepath.Join(data, "instances", iid)
	for _, argv0 := range []string{"/bin/sh", "/opt/carlos/live/../carlos", "/opt/carlos/live/other.example.com", "opt/carlos/live/h.example.com", ""} {
		writeLaunch(t, dir, instancectl.RoleRun, instancectl.Launch{Schema: 1, Host: "h.example.com", Argv: []string{argv0}, Env: nil})
		var c captured
		err := execLaunch(data, instancectl.RoleRun, iid, c.exec)
		if err == nil || c.calls != 0 {
			t.Errorf("argv0 %q: err = %v, calls = %d; want a refusal and no exec", argv0, err, c.calls)
		}
	}
}

func TestExecLaunchRefusesUnknownSchemaAndBadEnv(t *testing.T) {
	data := t.TempDir()
	iid := "h.example.com"
	dir := filepath.Join(data, "instances", iid)
	good := []string{"/opt/carlos/live/h.example.com"}
	writeLaunch(t, dir, instancectl.RoleRun, instancectl.Launch{Schema: 2, Host: "h.example.com", Argv: good})
	var c captured
	if err := execLaunch(data, instancectl.RoleRun, iid, c.exec); err == nil || c.calls != 0 {
		t.Errorf("schema 2: err = %v, calls = %d", err, c.calls)
	}
	writeLaunch(t, dir, instancectl.RoleRun, instancectl.Launch{Schema: 1, Host: "h.example.com", Argv: good, Env: []string{"NOEQUALS"}})
	if err := execLaunch(data, instancectl.RoleRun, iid, c.exec); err == nil || c.calls != 0 {
		t.Errorf("bad env: err = %v, calls = %d", err, c.calls)
	}
	writeLaunch(t, dir, instancectl.RoleRun, instancectl.Launch{Schema: 1, Host: "not a host", Argv: []string{"/opt/carlos/live/not a host"}})
	if err := execLaunch(data, instancectl.RoleRun, iid, c.exec); err == nil || c.calls != 0 {
		t.Errorf("bad host: err = %v, calls = %d", err, c.calls)
	}
}

func TestExecLaunchRefusesASymlinkedLaunchFile(t *testing.T) {
	data := t.TempDir()
	iid := "h.example.com"
	dir := filepath.Join(data, "instances", iid)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "launch.run.json")
	l := instancectl.Launch{Schema: 1, Host: "h.example.com", Argv: []string{"/opt/carlos/live/h.example.com"}}
	b, _ := json.Marshal(l)
	if err := os.WriteFile(other, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, "launch.run.json")); err != nil {
		t.Fatal(err)
	}
	var c captured
	err := execLaunch(data, instancectl.RoleRun, iid, c.exec)
	if err == nil || c.calls != 0 || !errors.Is(err, errSymlinkOrEscape) {
		t.Errorf("symlinked launch file: err = %v, calls = %d", err, c.calls)
	}
}

func TestExecLaunchRefusesAHostThatIsNotThisInstance(t *testing.T) {
	// Case 1: launch file in instances/a.example.com/ with Host: b.example.com
	data := t.TempDir()
	iidA := "a.example.com"
	dirA := filepath.Join(data, "instances", iidA)
	writeLaunch(t, dirA, instancectl.RoleRun, instancectl.Launch{
		Schema: 1, Host: "b.example.com",
		Argv: []string{"/opt/carlos/live/b.example.com"},
	})
	var c captured
	if err := execLaunch(data, instancectl.RoleRun, iidA, c.exec); err == nil || c.calls != 0 {
		t.Errorf("host mismatch (short): err = %v, calls = %d; want refusal", err, c.calls)
	}

	// Case 2: long hostname (60 bytes), directory name is provision.InstanceID(long), Host is long
	long := "a" + "b" + "c" + "d" + "e" + "f" + "g" + "h" + "i" + "j" +
		"k" + "l" + "m" + "n" + "o" + "p" + "q" + "r" + "s" + "t" +
		"u" + "v" + "w" + "x" + "y" + "z" + "0" + "1" + "2" + "3" +
		"4" + "5" + "6" + "7" + "8" + "9" + "a" + "b" + "c" + "d" +
		"e" + "f" + "g" + "h" + "i" + "j" + "k" + "l" + "m" + "n" +
		"o" + "p" + "q" + "r" + "s" + "t" + "u" + "v" + "w" + "x"
	if len(long) != 60 {
		t.Fatalf("long host is %d bytes, want 60", len(long))
	}
	iidLong := provision.InstanceID(long)
	dirLong := filepath.Join(data, "instances", iidLong)
	writeLaunch(t, dirLong, instancectl.RoleRun, instancectl.Launch{
		Schema: 1, Host: long,
		Argv: []string{"/opt/carlos/live/" + long},
	})
	c2 := captured{}
	if err := execLaunch(data, instancectl.RoleRun, iidLong, c2.exec); err != nil {
		t.Errorf("host match (long): err = %v; want no error", err)
	}
	if c2.calls != 1 {
		t.Errorf("host match (long): calls = %d; want 1", c2.calls)
	}
}
