package instancectl

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorKernelMemoryHighRounded(t *testing.T) {
	page := int64(os.Getpagesize())
	rounded := strconv.FormatInt(271790892/page*page, 10)
	t.Run("run-and-parent", func(t *testing.T) {
		s, _ := gvisorStartFixture(t)
		host := "demo.example"
		unit := GVisorUnitName(host)
		dirs := []string{filepath.Join(s.CgroupRoot, parentSlices, SliceName(host)), filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), unit)}
		for _, dir := range dirs {
			if err := os.WriteFile(filepath.Join(dir, "memory.high"), []byte(rounded), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.demoCgroup(host, unit); err != nil {
			t.Fatal("rejected kernel-rounded high", err)
		}
		for _, dir := range dirs {
			for key, value := range map[string]string{"memory.high": "271790892", "memory.max": "301989887"} {
				path := filepath.Join(dir, key)
				old, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
				err = s.demoCgroup(host, unit)
				if err == nil || !strings.Contains(err.Error(), value) {
					t.Fatalf("expected observed %s=%s in refusal: %v", key, value, err)
				}
				if err := os.WriteFile(path, old, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	t.Run("probe", func(t *testing.T) {
		s := &Server{CgroupRoot: t.TempDir()}
		dir := filepath.Join(s.CgroupRoot, parentSlices, gvisorProbeUnit)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		values := map[string]string{"memory.max": "301989888", "memory.high": rounded, "memory.swap.max": "301989888", "pids.max": "320", "cpu.weight": "50", "io.weight": "default 50", "cpu.max": "50000 100000"}
		for key, value := range values {
			if err := os.WriteFile(filepath.Join(dir, key), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.gvisorProbeKernelLimits(); err != nil {
			t.Fatal("rejected kernel-rounded high", err)
		}
		for key, value := range map[string]string{"memory.high": fmt.Sprint(271790892/page*page + 1), "memory.max": "301989887"} {
			if err := os.WriteFile(filepath.Join(dir, key), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
			err := s.gvisorProbeKernelLimits()
			if err == nil || !strings.Contains(err.Error(), value) {
				t.Fatalf("expected observed %s=%s in refusal: %v", key, value, err)
			}
			if err := os.WriteFile(filepath.Join(dir, key), []byte(values[key]), 0600); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestGVisorSystemdMemoryHighStaysExact(t *testing.T) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []Role{RoleRun, roleProbe} {
		host := "demo.example"
		if role == roleProbe {
			host = ProbeDirName
		}
		out := gvisorShownFixture(t, host, role)
		if !strings.Contains(out, "MemoryHigh=271790892") {
			t.Fatal("systemctl expectation was rounded", out)
		}
		if err := gvisorUnitShown(out, host, role, pin, gvisorTestLayout(t, host, role)); err != nil {
			t.Fatal(err)
		}
		rounded := 271790892 / int64(os.Getpagesize()) * int64(os.Getpagesize())
		bad := strings.Replace(out, "MemoryHigh=271790892", "MemoryHigh="+strconv.FormatInt(rounded, 10), 1)
		if err := gvisorUnitShown(bad, host, role, pin, gvisorTestLayout(t, host, role)); err == nil {
			t.Fatal("systemctl accepted a rounded MemoryHigh")
		}
	}
}
