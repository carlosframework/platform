//go:build linux

package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRollbackRefusedBeforeDisruption: the operator's rollback of a
// completed apply, on a box armed for PROXY protocol, is refused when
// carlos.prev lacks ingress-proxy-v2, before anything is staged, begun or
// journaled: no journal, no ingress drain, no quiesce, the binary as it
// was and the permit unconsumed, so the same rollback goes through once the
// box is no longer armed.
func TestRollbackRefusedBeforeDisruption(t *testing.T) {
	f, p, cmd := maintenancePrepareFixture(t)
	if _, err := runMaintenanceVerb(cmd, "prepare", nil); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p)
	if _, err := runMaintenanceVerb(cmd, "permit", b); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.NewSHA256) {
		t.Fatal("apply did not install")
	}
	if _, err := runMaintenanceVerb(cmd, "revoke", nil); err != nil {
		t.Fatal(err)
	}
	p.Action = "rollback"
	b, _ = json.Marshal(p)
	if _, err := runMaintenanceVerb(cmd, "permit", b); err != nil {
		t.Fatal(err)
	}
	// Arm the box: the region's parameters now carry the key.
	hostEnv := filepath.Join(f.a.etcDir, "carlos", "host.env")
	original, err := os.ReadFile(hostEnv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostEnv, append(append([]byte{}, original...), "CARLOS_INGRESS_PROXY_SOURCES=10.0.1.5\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	answerVersionJSON(f, noFeatures)
	drained := false
	f.a.askIngressDrain = func(context.Context) (drainCallResult, error) {
		drained = true
		return drainCallResult{}, nil
	}
	f.calls = nil
	_, err = runMaintenanceVerb(cmd, "rollback", nil)
	var refusal *proxyFeatureRefusal
	if !errors.As(err, &refusal) || refusal.binary != systemPrevPath(f.a.optDir) {
		t.Fatalf("rollback: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(systemRootDir(f.a.optDir), "journal.json")); !os.IsNotExist(err) {
		t.Fatalf("a journal was written: %v", err)
	}
	if drained || f.called("systemctl") {
		t.Fatalf("the refusal drained (%v) or touched systemd: %v", drained, f.calls)
	}
	if !f.called("run carlos.prev version --json") {
		t.Fatalf("carlos.prev was not asked: %v", f.calls)
	}
	if !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.NewSHA256) {
		t.Fatal("the binary changed")
	}
	if _, err := os.Lstat(filepath.Join(f.a.maintenance().dir, "used-"+p.Transaction+"-rollback")); !os.IsNotExist(err) {
		t.Fatalf("the refused rollback consumed its permit: %v", err)
	}
	// Unarmed, the same permit rolls back.
	if err := os.WriteFile(hostEnv, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runMaintenanceVerb(cmd, "rollback", nil); err != nil {
		t.Fatal(err)
	}
	if !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) {
		t.Fatal("the rollback did not complete once unarmed")
	}
}

// groupProxyFixture is a group member armed for PROXY protocol whose
// permit authorises a rollback to a carlos.prev without ingress-proxy-v2,
// with the hairpin clear counted.
func groupProxyFixture(t *testing.T) (*applyFixture, groupMaintenancePermit, *int) {
	t.Helper()
	f, p := maintenanceFixture(t)
	if err := os.WriteFile(systemPrevPath(f.a.optDir), []byte("#!/bin/sh\necho carlos v0.9.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old, err := maintenanceBinaryDigest(systemPrevPath(f.a.optDir))
	if err != nil {
		t.Fatal(err)
	}
	current, err := maintenanceBinaryDigest(systemBinaryPath(f.a.optDir))
	if err != nil {
		t.Fatal(err)
	}
	p.Action, p.OldSHA256, p.NewSHA256 = "rollback", old, current
	writeMaintenancePermit(t, f, p)
	clears := 0
	f.a.maintenance().clearHairpin = func() error { clears++; return nil }
	armProxy(t, f.a.etcDir)
	answerVersionJSON(f, noFeatures)
	writeJSONDurable(filepath.Join(systemRootDir(f.a.optDir), "journal.json"),
		systemJournal{Phase: systemPhaseInstalled, Target: "v1.0.0", PrevBuild: "v0.9.0", StartedAt: f.now}, 0o600)
	return f, p, &clears
}

// assertGroupUntouched: the permit is unconsumed, the hairpin uncleared,
// the binary and journal as they were, and systemd untouched.
func assertGroupUntouched(t *testing.T, f *applyFixture, p groupMaintenancePermit, clears int, binary []byte) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(f.a.maintenance().dir, "used-"+p.Transaction+"-rollback")); !os.IsNotExist(err) {
		t.Fatalf("the refusal consumed the permit: %v", err)
	}
	if clears != 0 {
		t.Fatalf("the refusal cleared the hairpin %d times", clears)
	}
	if after, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); string(after) != string(binary) {
		t.Fatal("the binary changed")
	}
	if j, _ := readSystemJournal(f.a.optDir); j == nil {
		t.Fatal("the journal was closed")
	}
	if f.called("systemctl") {
		t.Fatalf("the refusal touched systemd: %v", f.calls)
	}
}

// TestGroupRollbackRefusedBeforePermit: apply's rollback on a group member
// refuses a featureless carlos.prev before groupTarget consumes the
// rollback permit or clears the hairpin. Unarmed, the same call does
// consume it, which is what makes the order matter.
func TestGroupRollbackRefusedBeforePermit(t *testing.T) {
	f, p, clears := groupProxyFixture(t)
	binary, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	j := systemJournal{Phase: systemPhaseInstalled, Target: "v1.0.0", PrevBuild: "v0.9.0"}
	err := f.a.rollback(context.Background(), systemRequest{Version: "v1.0.0", PromotedAt: f.now}, "gate", &j)
	if err == nil || !strings.Contains(err.Error(), (&proxyFeatureRefusal{binary: systemPrevPath(f.a.optDir)}).Error()) {
		t.Fatalf("rollback: %v", err)
	}
	assertGroupUntouched(t, f, p, *clears, binary)
	if err := os.Remove(filepath.Join(f.a.etcDir, "carlos", "host.env")); err != nil {
		t.Fatal(err)
	}
	_ = f.a.rollback(context.Background(), systemRequest{Version: "v1.0.0", PromotedAt: f.now}, "gate", &j)
	if _, err := os.Lstat(filepath.Join(f.a.maintenance().dir, "used-"+p.Transaction+"-rollback")); err != nil || *clears == 0 {
		t.Fatalf("unarmed, the rollback did not reach its permit: %v, clears %d", err, *clears)
	}
}

// TestGroupRecoveryRefusedBeforePermit: recovery on a group member refuses
// a featureless carlos.prev before groupTarget consumes the rollback
// permit or clears the hairpin.
func TestGroupRecoveryRefusedBeforePermit(t *testing.T) {
	f, p, clears := groupProxyFixture(t)
	binary, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	_, err := f.a.recoverIfNeeded(context.Background())
	var refusal *proxyFeatureRefusal
	if !errors.As(err, &refusal) || refusal.binary != systemPrevPath(f.a.optDir) {
		t.Fatalf("recovery: %v", err)
	}
	assertGroupUntouched(t, f, p, *clears, binary)
}

// TestProxyHostEnvReadIsProtected: the activation guard reads host.env
// through the exec-sandbox reader's protected open, on the applier's path
// and the standalone verb's. A plain file is read; no file is no key; a
// symlinked host.env (even to a file without the key) or a FIFO is refused
// at once, without blocking, and the refusal arms the guard.
func TestProxyHostEnvReadIsProtected(t *testing.T) {
	plain := t.TempDir()
	armProxy(t, plain)
	if !(&systemApplier{etcDir: plain}).proxyArmedHere() {
		t.Fatal("an applier over an armed host.env is not armed")
	}
	if (&systemApplier{etcDir: t.TempDir()}).proxyArmedHere() {
		t.Fatal("an applier over no host.env is armed")
	}
	unarmed := t.TempDir()
	if err := os.MkdirAll(filepath.Join(unarmed, "carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unarmed, "carlos", "host.env"), []byte("CARLOS_REGION=ie\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if (&systemApplier{etcDir: unarmed}).proxyArmedHere() {
		t.Fatal("an applier over a host.env without the key is armed")
	}

	// A symlinked host.env pointing at a file without the key: a plain
	// open follows it and reads "unarmed" from another pathname.
	link := t.TempDir()
	if err := os.MkdirAll(filepath.Join(link, "carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(unarmed, "carlos", "host.env"), filepath.Join(link, "carlos", "host.env")); err != nil {
		t.Fatal(err)
	}
	// A FIFO: a plain open blocks until a writer appears.
	fifo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(fifo, "carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(fifo, "carlos", "host.env")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	// Whatever happens, never leave a reader blocked on the FIFO.
	t.Cleanup(func() {
		if w, err := os.OpenFile(fifoPath, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	within := func(what string, f func() bool) bool {
		t.Helper()
		ch := make(chan bool, 1)
		go func() { ch <- f() }()
		select {
		case v := <-ch:
			return v
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: blocked", what)
			return false
		}
	}
	prevRan := false
	run := func(context.Context, string, ...string) ([]byte, error) {
		prevRan = true
		return []byte(proxyFeatureLine), nil
	}
	for _, tc := range []struct{ name, etc string }{{"symlink", link}, {"fifo", fifo}} {
		if !within(tc.name+" applier", func() bool { return (&systemApplier{etcDir: tc.etc}).proxyArmedHere() }) {
			t.Fatalf("%s host.env: the applier's guard is not armed", tc.name)
		}
		hostEnv := filepath.Join(tc.etc, "carlos", "host.env")
		if !within(tc.name+" production arming", func() bool {
			return proxyGuardArmed(envOf(nil), func() (func(string) string, error) { return sandboxHostEnvironmentAt(hostEnv) })
		}) {
			t.Fatalf("%s host.env: the production reader did not arm the guard", tc.name)
		}
		// The standalone verb, as production wires it: armed, and the
		// exec-sandbox rule cannot be read either, so carlos.prev is
		// refused without being run.
		prev := filepath.Join(t.TempDir(), "carlos.prev")
		code := 0
		within(tc.name+" verb", func() bool {
			code = proxyAllowsPrevAt(context.Background(), []string{prev}, prev, hostEnv, envOf(nil), run, func(string, ...any) {})
			return true
		})
		if code != 1 || prevRan {
			t.Fatalf("%s host.env: proxy-allows-prev exit %d, ran carlos.prev %v; want 1, never run", tc.name, code, prevRan)
		}
	}
}

// TestProxyAllowsPrevChecksSandboxFirst: the standalone verb, wired as
// RunSystemProxyAllowsPrev wires it, on an armed box whose exec-sandbox
// rule refuses carlos.prev (gVisor, a predecessor below the protocol),
// exits 1 without running it. The same predecessor under systemd is asked
// for the feature; an unarmed box runs nothing.
func TestProxyAllowsPrevChecksSandboxFirst(t *testing.T) {
	prev := filepath.Join(t.TempDir(), "carlos.prev")
	if err := os.WriteFile(prev, []byte("#!/bin/sh\necho carlos v1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, hostEnv string
		want          int
		ran           bool
	}{
		{"armed, gvisor refuses prev", "CARLOS_INGRESS_PROXY_SOURCES=10.0.1.5\nCARLOS_EXEC_SANDBOX=gvisor\n", 1, false},
		{"armed, systemd, feature", "CARLOS_INGRESS_PROXY_SOURCES=10.0.1.5\nCARLOS_EXEC_SANDBOX=systemd\n", 0, true},
		{"unarmed, gvisor", "CARLOS_EXEC_SANDBOX=gvisor\n", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostEnv := filepath.Join(t.TempDir(), "host.env")
			if err := os.WriteFile(hostEnv, []byte(tc.hostEnv), 0o600); err != nil {
				t.Fatal(err)
			}
			ran := false
			run := func(_ context.Context, binary string, args ...string) ([]byte, error) {
				ran = true
				return []byte(proxyFeatureLine), nil
			}
			var logged []string
			logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
			if code := proxyAllowsPrevAt(context.Background(), []string{prev}, prev, hostEnv, envOf(nil), run, logf); code != tc.want || ran != tc.ran {
				t.Fatalf("exit %d, ran %v; want %d, %v (logged %q)", code, ran, tc.want, tc.ran, logged)
			}
			if tc.want == 1 && (len(logged) != 1 || !strings.Contains(logged[0], "exec-sandbox floor") || !strings.Contains(logged[0], "not running it")) {
				t.Fatalf("logged %q", logged)
			}
		})
	}
}
