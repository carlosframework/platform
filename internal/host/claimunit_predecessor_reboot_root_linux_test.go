//go:build linux && rootrunner

package host

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const rebootPredecessorUnit = "plan14-e51-predecessor.service"

func rebootPredecessorCtl(ctx context.Context, args ...string) (string, error) {
	raw, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	return strings.TrimSpace(string(raw)), err
}

func claimRebootPredecessorPhase1(t *testing.T) {
	path := "/etc/systemd/system/" + rebootPredecessorUnit
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString("[Service]\nType=simple\nExecStart=/bin/sleep infinity\nKillMode=control-group\n")
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := rebootPredecessorCtl(t.Context(), "daemon-reload"); err != nil {
		t.Fatal(out, err)
	}
	if out, err := rebootPredecessorCtl(t.Context(), "start", rebootPredecessorUnit); err != nil {
		t.Fatal(out, err)
	}
	_, in, shape := plan14UnitBindingFixture(t, rebootPredecessorUnit, "", "")
	binding := claimUnitBinding{Schema: 1, Owner: unitBindingOwner(in), Shape: shape}
	kernel := claimPredecessorKernel{ctl: rebootPredecessorCtl, group: claimPredecessorGroup, boot: claimUnitBoot}
	predecessor, err := kernel.capture(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(predecessor)
	if err := os.WriteFile(filepath.Join(claimUnitRebootDir, "predecessor.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("predecessor before boot=%s device=%d inode=%d", predecessor.Boot, predecessor.GroupIdentity.Device, predecessor.GroupIdentity.Inode)
}

func claimRebootPredecessorPhase2(t *testing.T) {
	t.Cleanup(func() {
		rebootPredecessorCtl(context.Background(), "stop", rebootPredecessorUnit)
		os.Remove("/etc/systemd/system/" + rebootPredecessorUnit)
		rebootPredecessorCtl(context.Background(), "daemon-reload")
	})
	var predecessor claimUnitPredecessor
	raw, err := os.ReadFile(filepath.Join(claimUnitRebootDir, "predecessor.json"))
	if err != nil || json.Unmarshal(raw, &predecessor) != nil {
		t.Fatal(err)
	}
	boot, err := claimUnitBoot()
	if err != nil || boot == predecessor.Boot {
		t.Fatal("actual reboot required", err)
	}
	stops := 0
	kernel := claimPredecessorKernel{group: claimPredecessorGroup, boot: claimUnitBoot, ctl: func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "stop" {
			stops++
		}
		return rebootPredecessorCtl(ctx, args...)
	}}
	if err = kernel.stop(t.Context(), predecessor); err != nil {
		t.Fatal("old boot empty predecessor", err)
	}
	if out, err := rebootPredecessorCtl(t.Context(), "start", rebootPredecessorUnit); err != nil {
		t.Fatal(out, err)
	}
	invocation, err := rebootPredecessorCtl(t.Context(), "show", "-p", "InvocationID", "--value", rebootPredecessorUnit)
	if err != nil {
		t.Fatal(err)
	}
	if err = kernel.stop(t.Context(), predecessor); err == nil {
		t.Fatal("old boot stopped replacement")
	}
	after, err := rebootPredecessorCtl(t.Context(), "show", "-p", "InvocationID", "--value", rebootPredecessorUnit)
	if err != nil || invocation == "" || invocation != after || stops != 0 {
		t.Fatal("replacement touched", invocation, after, stops, err)
	}
}
