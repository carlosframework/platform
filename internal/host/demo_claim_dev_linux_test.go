//go:build linux

package host

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// This test binary is built on the workstation. The controller runs it only
// in the designated disposable sandbox after merge, never on a tenant box.
func TestDemoClaimDevAcceptance(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_CLAIM_DEV_WITNESS") != "1" {
		t.Skip("R6: real freeze and purge acceptance outstanding; designated sandbox required")
	}
	t.Run("sourceFrozenDuringCopy", TestDemoClaimFreezeDevWitness)
	t.Run("snapshotRuntime", func(t *testing.T) {
		binary := os.Getenv("CARLOS_DEMO_CLAIM_INSTANCECTL_TEST_BINARY")
		if !filepath.IsAbs(binary) {
			t.Fatal("provide the absolute path to the workstation-built instance-control test binary")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "-test.run=^TestDemoClaimSnapshotRuntimeDevWitness$", "-test.v")
		out, err := cmd.CombinedOutput()
		if err != nil || bytes.Contains(out, []byte("--- SKIP:")) || !bytes.Contains(out, []byte("--- PASS: TestDemoClaimSnapshotRuntimeDevWitness")) {
			t.Fatalf("snapshot runtime witness incomplete: %v\n%s", err, out)
		}
		t.Log(string(out))
	})
	t.Run("rootPurgeAck", func(t *testing.T) {
		t.Setenv("CARLOS_DEMO_KERNEL_WITNESS", "1")
		demoKernelAppWitness(t, demoDevPurgeRunning)
	})
}
