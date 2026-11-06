package main

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDemoClaimSnapshotPrivateDispatch(t *testing.T) {
	binary := sharedCarlos(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "__demo-snapshot", "/untrusted/source.db")
	cmd.Env = carlosTestEnv(t)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "DEMO-CLAIM-SNAPSHOT") || strings.Contains(string(out), "unknown command") {
		t.Fatalf("private dispatch must refuse arguments before opening any data: %s %v", out, err)
	}
	cmd = exec.CommandContext(ctx, binary, "help")
	cmd.Env = carlosTestEnv(t)
	cmd.Dir = t.TempDir()
	out, err = cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), "__demo-snapshot") {
		t.Fatalf("private worker exposed in help: %s %v", out, err)
	}
}
