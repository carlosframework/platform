package main

import (
	"os/exec"
	"strings"
	"testing"
)

func runCarlosCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	bin := buildCarlos(t)
	cmd := exec.Command(bin, args...)
	cmd.Env = carlosTestEnv(t)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestGateNeedsASubVerb(t *testing.T) {
	out, err := runCarlosCLI(t, "gate")
	if err == nil {
		t.Fatalf("bare `gate` exited 0: %s", out)
	}
	for _, w := range []string{"set", "clear", "list"} {
		if !strings.Contains(out, w) {
			t.Fatalf("usage should name %s: %s", w, out)
		}
	}
}

func TestGateSetRefusesAnEmptyPasswordBeforeTheNetwork(t *testing.T) {
	out, err := runCarlosCLI(t, "gate", "set", "-app", "site", "-password", "")
	if err == nil || !strings.Contains(out, "password") {
		t.Fatalf("empty -password: err=%v out=%s", err, out)
	}
}

func TestReadGatePassword(t *testing.T) {
	if got, err := readGatePassword("flagged", strings.NewReader("")); err != nil || got != "flagged" {
		t.Fatalf("flag: %q %v", got, err)
	}
	if got, err := readGatePassword("", strings.NewReader("from stdin\n")); err != nil || got != "from stdin" {
		t.Fatalf("stdin: %q %v", got, err)
	}
	if _, err := readGatePassword("", strings.NewReader("\n")); err == nil {
		t.Fatal("empty stdin line accepted")
	}
}
