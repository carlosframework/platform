//go:build linux

package managedboot

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestManagedUserDataAptRetry runs the rendered script's aptr against a fake
// apt-get: install (like update) recovers after failed tries, and after the
// twelfth failure the script exits with apt's own status and runs nothing
// after it.
func TestManagedUserDataAptRetry(t *testing.T) {
	script, err := RenderUserData(goldenInput())
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(script, "aptr() {\n")
	j := strings.Index(script[i:], "\n}\n")
	if i < 0 || j < 0 {
		t.Fatal("no aptr in the script")
	}
	aptr := script[i : i+j+3]
	for _, c := range []struct {
		fails, tries int
		status       string
	}{{2, 3, "0"}, {11, 12, "0"}, {12, 12, "100"}} {
		dir := t.TempDir()
		count := filepath.Join(dir, "count")
		fake := "#!/bin/sh\nn=$(cat " + count + " 2>/dev/null || echo 0)\nn=$((n+1))\necho $n > " + count + "\n[ $n -gt " + strconv.Itoa(c.fails) + " ] && exit 0\nexit 100\n"
		if err := os.WriteFile(filepath.Join(dir, "apt-get"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		body := "set -eu\nsleep() { :; }\n" + aptr + "aptr -y -q -o DPkg::Lock::Timeout=120 install nftables\necho after\n"
		cmd := exec.Command("/bin/sh", "-c", body)
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		status := "0"
		if ee, ok := err.(*exec.ExitError); ok {
			status = strconv.Itoa(ee.ExitCode())
		} else if err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(count)
		tries, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		ran := strings.Contains(string(out), "after")
		if status != c.status || tries != c.tries || ran != (c.status == "0") {
			t.Fatalf("%d failures: status %s, %d tries, ran after %v (%s)", c.fails, status, tries, ran, out)
		}
	}
}
