//go:build linux

package instancectl

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorProbeProcesses(t *testing.T) {
	for _, fault := range []string{"", "outside-child", "membership", "executable", "missing-gofer", "missing-sentry"} {
		t.Run(fault, func(t *testing.T) {
			proc, cg := t.TempDir(), t.TempDir()
			group := "/" + parentSlices + "/" + gvisorProbeUnit
			pin, _ := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
			write := func(path, value string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(cg, group, "cgroup.procs"), "101\n102\n103\n104\n")
			for _, p := range []struct{ pid, exe, args, children string }{
				{"101", execsandbox.RunscPath(pin), "runsc\x00run\x00probe", "102 103 104"},
				{"102", execsandbox.RunscPath(pin), "runsc\x00gofer\x00probe", ""},
				{"103", filepath.Join(execsandbox.RunscDir(pin), "gvisor-bin/gvisor_sentry"), "gvisor_sentry", ""},
				{"104", filepath.Join(execsandbox.RunscDir(pin), "gvisor-bin/runsc-fd-parking"), "runsc-fd-parking", ""},
			} {
				base := filepath.Join(proc, p.pid)
				membership := "0::" + group
				if fault == "membership" && p.pid == "104" {
					membership = "0::/elsewhere"
				}
				if fault == "executable" && p.pid == "104" {
					p.exe = "/bin/sh"
				}
				if fault == "outside-child" && p.pid == "103" {
					p.children = "105"
				}
				if fault == "missing-gofer" && p.pid == "102" {
					p.args = "runsc\x00run"
				}
				if fault == "missing-sentry" && p.pid == "103" {
					p.exe = execsandbox.RunscPath(pin)
				}
				write(filepath.Join(base, "cgroup"), membership+"\n")
				write(filepath.Join(base, "cmdline"), p.args)
				write(filepath.Join(base, "task", p.pid, "children"), p.children)
				if err := os.Symlink(p.exe, filepath.Join(base, "exe")); err != nil {
					t.Fatal(err)
				}
			}
			err := gvisorProbeProcesses(proc, cg, group, 101, pin)
			if (err == nil) != (fault == "") {
				t.Fatalf("process proof: %v", err)
			}
		})
	}
}
