//go:build linux && rootrunner

package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func init() {
	if len(os.Args) < 3 || os.Args[1] != "system" {
		return
	}
	switch os.Args[2] {
	case "exec-sandbox-allows-prev":
		RunSystemExecSandboxAllowsPrev(os.Args[3:])
		os.Exit(0)
	case "apply":
		if len(os.Args) != 4 || os.Args[3] != "--recover" {
			os.Exit(75)
		}
		// Fixed fixture roots, real production recovery and host.env interpretation.
		a := productionSystemApplier("stable")
		a.optDir = "/opt/carlos"
		a.dataDir = "/data"
		a.etcDir = "/etc"
		if err := os.WriteFile("/opt/carlos/task9-current-recovery", []byte("entered"), 0600); err != nil {
			os.Exit(75)
		}
		err := a.Run(context.Background(), true)
		if err != nil && !errors.Is(err, errExecSandboxFloor) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(75)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(0)
	}
}

func TestRootGVisorRecoveryUnawarePrev(t *testing.T) {
	f := newGVisorLifecycle(t)
	// This witness needs the host test's recovery dispatch, not a guest applet.
	// It never passes this larger binary through the guest executable opener.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove("/opt/carlos/carlos"); err != nil {
		t.Fatal(err)
	}
	if err := copyFileDurable(self, "/opt/carlos/carlos", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("/etc/carlos", 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll("/etc/carlos"); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile("/etc/carlos/host.env", []byte("CARLOS_EXEC_SANDBOX=gvisor\nCARLOS_DEMO_BOX=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	prev := []byte("#!/bin/sh\nprintf unaware > /opt/carlos/task9-unaware-ran\nexit 83\n")
	if err := os.WriteFile("/opt/carlos/carlos.prev", prev, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("/opt/carlos/system/router", 0700); err != nil {
		t.Fatal(err)
	}
	journal := systemJournal{Phase: systemPhaseInstalled, Target: "v99.0.1", PrevBuild: "v99.0.0", StartedAt: time.Now().UTC()}
	if err := writeJSONDurable("/opt/carlos/system/router/journal.json", journal, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile("/opt/carlos/system/router/journal.json")
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile("/opt/carlos/carlos")
	if err != nil {
		t.Fatal(err)
	}
	beforeSHA := sha256.Sum256(binary)
	raw, err := unitsFS.ReadFile("units/carlos-instance-gvisor@.service")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := gvisorCommand(30*time.Second, "systemctl", "start", "carlos-system-recover.service"); err != nil {
		f.diagnostics("carlos-system-recover.service")
		t.Fatal(out, err)
	}
	if _, err := os.Stat("/opt/carlos/task9-current-recovery"); err != nil {
		t.Fatal("current recovery was not invoked", err)
	}
	if _, err := os.Stat("/opt/carlos/task9-unaware-ran"); !os.IsNotExist(err) {
		t.Fatal("unaware previous binary executed", err)
	}
	after, err := os.ReadFile("/opt/carlos/system/router/journal.json")
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("interrupted journal lost", err)
	}
	binary, err = os.ReadFile("/opt/carlos/carlos")
	if err != nil || sha256.Sum256(binary) != beforeSHA {
		t.Fatal("current binary replaced", err)
	}
	installed, err := os.ReadFile("/run/systemd/system/carlos-instance-gvisor@.service")
	if err != nil || !bytes.Equal(installed, raw) {
		t.Fatal("gVisor unit changed", err)
	}
	out, err := gvisorCommand(5*time.Second, "journalctl", "-u", "carlos-system-recover.service", "--no-pager", "-n", "20")
	if err != nil || !strings.Contains(out, "exec-sandbox floor") {
		t.Fatal("missing recovery refusal", out, err)
	}
	t.Log(out)
	// The exact unit's recovery execution is real; the unaware script is a sentinel,
	// not a claim to have executed a historical platform release.
}
