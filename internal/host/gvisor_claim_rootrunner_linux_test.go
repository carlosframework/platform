//go:build linux && rootrunner

package host

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

var gvisorClaimGzip string

func TestRootGVisorClaimSnapshot(t *testing.T) {
	f := newGVisorLifecycle(t)
	f.probe()
	unit := f.startRun()
	const rows = 8
	for n := 1; n <= rows; n++ {
		f.guest("write", n)
	}
	if err := os.Mkdir("/var/lib/carlos-demo-snapshots", 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove("/var/lib/carlos-demo-snapshots"); err != nil {
			t.Error("snapshot cleanup", err)
		}
	})
	raw, err := unitsFS.ReadFile("units/carlos-demo-snapshot@.service")
	if err != nil {
		t.Fatal(err)
	}
	f.install("carlos-demo-snapshot@.service", raw)
	if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
		t.Fatal(out, err)
	}
	id, err := demobuild.NewJobID()
	if err != nil {
		t.Fatal(err)
	}
	d := demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: gvisorFixtureHost, Lifetime: "fixture", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	rt := registry.Route{Host: d.Host, DemoID: d.ID, DemoHost: d.Host, DemoLifetime: d.Lifetime, DemoExpiresAt: d.ExpiresAt, Account: "shop", App: "tmp-demo-bright-otter-42", FleetBox: "box", Region: "fleet/demo", Status: "moving", HoldOp: "demo-claim/" + id, Provisioned: true, DBPath: provision.NestedDBPath("/data", d.Host)}
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	f.writeJSON("/run/carlos-control/task9-claim.json", struct {
		Route  registry.Route
		Config demo.Config
	}{rt, cfg}, 0600)
	slotPath := "/opt/carlos/task9-slot.test"
	if err := os.WriteFile(slotPath, gvisorDecodeHelper(t, gvisorBuildGzip), 0755); err != nil {
		t.Fatal(err)
	}
	slot := exec.Command(slotPath, "-test.v", "-test.run=^TestRootGVisorSnapshotSlotAdapter$", "-test.count=1", "-test.timeout=3m")
	slot.Stdout = os.Stderr
	slot.Stderr = os.Stderr
	if err := slot.Start(); err != nil {
		t.Fatal(err)
	}
	slotDone := make(chan error, 1)
	go func() { slotDone <- slot.Wait() }()
	t.Cleanup(func() {
		slot.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-slotDone:
			if err != nil {
				t.Error("slot adapter", err)
			}
		case <-time.After(5 * time.Second):
			slot.Process.Kill()
			<-slotDone
			t.Error("slot adapter did not stop")
		}
	})
	for deadline := time.Now().Add(10 * time.Second); ; {
		if _, err := os.Stat("/run/carlos-control/task9-slot.sock"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("real worker slot socket missing")
		}
		time.Sleep(10 * time.Millisecond)
	}
	path := "/opt/carlos/task9-claim.test"
	if err := os.WriteFile(path, gvisorDecodeHelper(t, gvisorClaimGzip), 0755); err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile("/run/carlos-control/task9-claim.log", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, path, "gvisor-claim-control")
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		log.Close()
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			cancel()
			<-done
		}
		cancel()
		log.Close()
		b, _ := os.ReadFile("/run/carlos-control/task9-claim.log")
		t.Logf("claim controller: %s", b)
	})
	ready := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		c, err := net.DialTimeout("unix", "/run/carlos-control/task9-claim.sock", time.Second)
		if err == nil {
			c.Close()
			ready = true
			break
		}
	}
	if !ready {
		b, _ := os.ReadFile("/run/carlos-control/task9-claim.log")
		t.Fatalf("claim server did not start: %s", b)
	}
	client := instancectl.NewClient("/run/carlos-control/task9-claim.sock", execsandbox.EffectiveGVisor)
	if err := client.FreezeDemo(t.Context(), d, id); err != nil {
		t.Fatal("production root freeze", err)
	}
	f.waitRunDead(unit)
	if _, err := os.Lstat(execsandbox.RootfsDir("run-" + gvisorFixtureHost)); !os.IsNotExist(err) {
		t.Fatal("claim cleanup retained skeleton", err)
	}
	f.forgetSkeleton(unit)
	// Repeat the ordinary root stop, which independently checks no job, no PIDs
	// and an empty cgroup before this agent can open the DB or WAL.
	f.stopRun(unit)
	if b, err := os.ReadFile(filepath.Join(filepath.Dir(rt.DBPath), "graceful")); err != nil || string(b) != "SIGTERM" {
		t.Fatal("freeze preceded stop-post", err)
	}
	work := democlaim.Work{ID: id, Demo: d, Account: rt.Account, App: rt.App, Fleet: "demo", Box: "box", Generation: 1, Action: "export", Deadline: time.Now().Add(time.Minute)}
	w := &demoWorker{claimActivator: &claimActFake{quiet: true}}
	w.wireDemoClaimSnapshot(client, "/data")
	snap, err := w.claimSnapshot(t.Context(), work, rt)
	if err != nil {
		t.Fatal("production agent snapshot", err)
	}
	b, err := io.ReadAll(snap.Body)
	closeErr := snap.Body.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	if int64(len(b)) != snap.Bytes || fmt.Sprintf("%x", sha256.Sum256(b)) != snap.SHA256 {
		t.Fatal("snapshot content digest")
	}
	target := "/var/lib/carlos/task9-snapshot.db"
	if err := os.WriteFile(target, b, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", target)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var integrity string
	var count int
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM witness").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if integrity != "ok" || count != rows {
		t.Fatalf("snapshot integrity=%s rows=%d", integrity, count)
	}
	t.Logf("frozen guest DB/WAL streamed by agent: %d acknowledged rows, integrity=%s SHA256=%s", count, integrity, snap.SHA256)
}
