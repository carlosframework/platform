package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func gvisorShownFixture(t *testing.T, host string, role Role) string {
	t.Helper()
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	p := gvisorUnitProperties(host, role)
	cmds, err := gvisorCommands(pin, host, role)
	if err != nil {
		t.Fatal(err)
	}
	for key, list := range cmds {
		for i, cmd := range list {
			if i > 0 {
				p[key] += "\n" + key + "="
			}
			ignore := "no"
			if cmd.Ignore {
				ignore = "yes"
			}
			p[key] += fmt.Sprintf("{ path=%s ; argv[]=%s ; ignore_errors=%s ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }", cmd.Args[0], strings.Join(cmd.Args, " "), ignore)
		}
	}
	var lines []string
	for k, v := range p {
		lines = append(lines, k+"="+v)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}
func TestGVisorUnitMutations(t *testing.T) {
	pin, _ := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	for _, role := range []Role{RoleRun, roleProbe} {
		host := "demo.example"
		if role == roleProbe {
			host = ProbeDirName
		}
		valid := gvisorShownFixture(t, host, role)
		if err := gvisorUnitShown(valid, host, role, pin); err != nil {
			t.Fatal(err)
		}
		for key, value := range parseShow(valid) {
			t.Run(string(role)+"/"+key, func(t *testing.T) {
				bad := strings.Replace(valid, key+"="+value, key+"=mutated", 1)
				if gvisorUnitShown(bad, host, role, pin) == nil {
					t.Fatal("accepted mutation")
				}
				bad = strings.Replace(valid, key+"="+value, "", 1)
				if value != "" && gvisorUnitShown(bad, host, role, pin) == nil {
					t.Fatal("accepted missing property")
				}
			})
		}
		for _, pair := range [][2]string{{"--network=none", "--network=host"}, {"--overlay2=none", "--overlay2=self"}, {pin.SetID(), strings.Repeat("0", 64)}, {"--bundle ", "--bundle /bad "}, {"ignore_errors=no", "ignore_errors=yes"}, {" TERM", " KILL"}, {"--host-uds=create", "--host-uds=all"}, {"--platform=systrap", "--platform=ptrace"}, {" --platform=systrap", ""}, {"--directfs=true", "--directfs=false"}, {" --directfs=true", ""}} {
			if gvisorUnitShown(strings.Replace(valid, pair[0], pair[1], 1), host, role, pin) == nil {
				t.Fatalf("accepted %v", pair)
			}
		}
	}
}

func TestGVisorUnitMutationsBeforeStart(t *testing.T) {
	host := "demo.example"
	valid := gvisorShownFixture(t, host, RoleRun)
	for key, value := range parseShow(valid) {
		t.Run(key, func(t *testing.T) {
			s, starts := gvisorStartFixture(t)
			base := s.Systemctl
			s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				out, err := base(ctx, args...)
				if args[0] == "show" && len(args) > 1 && args[1] == GVisorUnitName(host) && strings.Contains(strings.Join(args, " "), "NeedDaemonReload") {
					out = strings.Replace(out, key+"="+value, key+"=mutated", 1)
				}
				return out, err
			}
			w := httptest.NewRecorder()
			s.handleStart(w, gvisorStartRequest(s))
			if w.Code/100 == 2 || starts() != 0 {
				t.Fatalf("mutation submitted: %d %s", w.Code, w.Body)
			}
		})
	}
	for _, failure := range []string{"bundle", "reload", "parent-memory", "child-tasks"} {
		t.Run(failure, func(t *testing.T) {
			s, starts := gvisorStartFixture(t)
			switch failure {
			case "bundle":
				s.gvisorBundleTestOps.verify = func(string, Role, uint64) error { return errors.New("mutated bundle") }
			case "reload":
				base := s.Systemctl
				s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "daemon-reload" {
						return "", errors.New("reload failed")
					}
					return base(ctx, args...)
				}
			case "parent-memory":
				os.WriteFile(filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), "memory.max"), []byte("0"), 0600)
			case "child-tasks":
				os.WriteFile(filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), GVisorUnitName(host), "pids.max"), []byte("1"), 0600)
			}
			w := httptest.NewRecorder()
			s.handleStart(w, gvisorStartRequest(s))
			if w.Code/100 == 2 || starts() != 0 {
				t.Fatalf("failure submitted: %d %s", w.Code, w.Body)
			}
		})
	}
}
func TestGVisorProbeOutputContract(t *testing.T) {
	good := "[Service]\nStandardOutput=append:" + gvisorProbeOutput + "\n"
	if err := gvisorProbeOutputShown(good); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(good, "append:", "truncate:", 1), good + "StandardOutput=append:/wrong\n", good + "StandardOutput=\n", good + "Environment=x\\\n"} {
		if gvisorProbeOutputShown(bad) == nil {
			t.Fatal("bad output accepted")
		}
	}
}

func TestGVisorUnitArgumentBoundaries(t *testing.T) {
	pin, _ := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	source, err := gvisorDropIn(pin, "demo.example", RoleRun)
	if err != nil {
		t.Fatal(err)
	}
	if err = gvisorCommandSource(source, "demo.example", RoleRun, pin); err != nil {
		t.Fatal(err)
	}
	quoted := strings.Replace(source, "--network=none --host-uds=create", `"--network=none --host-uds=create"`, 1)
	if gvisorCommandSource(quoted, "demo.example", RoleRun, pin) == nil {
		t.Fatal("joined argv hid argument boundaries")
	}
	shown := gvisorShownFixture(t, "demo.example", RoleRun)
	if strings.Count(shown, "ExecStopPost=") != 2 {
		t.Fatal("fixture must use real systemd repeated property lines")
	}
	for _, key := range []string{"ExecCondition", "ExecStartPost", "ExecReload"} {
		if gvisorUnitShown(shown+"\n"+key+"=injected", "demo.example", RoleRun, pin) == nil {
			t.Fatal("unexpected executable accepted")
		}
	}
}

func TestGVisorProbeExit(t *testing.T) {
	for _, fields := range []string{"ExecMainCode=1\nExecMainStatus=0", "ExecMainCode=0\nExecMainStatus=0", "ExecMainCode=\nExecMainStatus=", "", "ExecMainCode=2\nExecMainStatus=9"} {
		if err := gvisorProbeExitShown("Result=success\n" + fields); err != nil {
			t.Fatal(fields, err)
		}
		for _, result := range []string{"timeout", "exit-code", ""} {
			if gvisorProbeExitShown("Result="+result+"\n"+fields) == nil {
				t.Fatal("accepted failed or absent Result", result, fields)
			}
		}
	}
}
