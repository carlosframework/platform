package caps

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Ops.systemctl wraps systemctl's error with %w, so a caller can still read
// it: the exit status here, and a TimeoutError's Temporary() through
// caps.Restart into adoption, which decides on it whether to poison a
// version. A fake systemctl on PATH answers; the real one never runs.
func TestOpsSystemctlKeepsTheErrorReadable(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho \"Unit $2 not found.\"\nexit 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	err := Ops{}.systemctl("restart", "carlos-app@shop.example.com.service")
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 5 {
		t.Fatalf("err = %v, want systemctl's *exec.ExitError (exit 5) wrapped", err)
	}
	if !strings.Contains(err.Error(), "systemctl restart carlos-app@shop.example.com.service") || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %q, want the command and systemctl's words", err)
	}
}
