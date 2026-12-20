package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/hostenv"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGroupMaintenanceRestartGuard(t *testing.T) {
	for _, entry := range []string{"apply", "recover", "restart", "quiesce", "repoint", "units", "rollback", "restore", "recovery", "install-channel"} {
		t.Run(entry, func(t *testing.T) {
			f := newApplyFixture(t, "stable", "v1.0.0")
			os.MkdirAll(filepath.Join(f.a.etcDir, "carlos"), 0700)
			os.WriteFile(filepath.Join(f.a.etcDir, "carlos", "group.json"), []byte(`{}`), 0644)
			var err error
			switch entry {
			case "apply":
				err = f.a.Run(t.Context(), false)
			case "recover":
				err = f.a.Run(t.Context(), true)
			case "restart":
				err = f.a.restartEdge()
			case "quiesce":
				_, err = f.a.quiesce()
			case "repoint":
				err = f.a.activationGuard(t.Context(), "v1.1.0", "v1.0.0", func(context.Context) error { f.calls = append(f.calls, "REPOINT"); return nil })
			case "units":
				err = f.a.installUnits(t.Context(), t.TempDir(), nil)
			case "rollback":
				err = f.a.rollback(t.Context(), systemRequest{}, "test", &systemJournal{})
			case "restore":
				_, err = f.a.restoreFiles(t.Context(), &systemJournal{}, false)
			case "recovery":
				_, err = f.a.recoverIfNeeded(t.Context())
			case "install-channel":
				in := channelInstall{a: f.a}
				_, err = in.run(t.Context())
			}
			if !errors.Is(err, errGroupMaintenance) {
				t.Error("entry accepted group without permit")
			}
			for _, call := range f.calls {
				if strings.Contains(call, "stop") || strings.Contains(call, "restart") || strings.Contains(call, "REPOINT") || strings.HasPrefix(call, "run ") {
					t.Errorf("side effect before guard: %s", call)
				}
			}
		})
	}
}

func TestGroupUnitsCannotRearmUpdate(t *testing.T) {
	etc := t.TempDir()
	os.MkdirAll(filepath.Join(etc, "carlos"), 0700)
	os.WriteFile(filepath.Join(etc, "carlos", "group.json"), []byte(`{}`), 0644)
	var calls []string
	ctl := func(args ...string) (string, error) { calls = append(calls, strings.Join(args, " ")); return "", nil }
	probe := func(args ...string) (string, error) { return "inactive", nil }
	ensureSystemUnits(etc, filepath.Join(t.TempDir(), "lock"), ctl, probe, func(string, ...any) {})
	if len(calls) > 0 {
		t.Fatalf("group repair mutated without permit: %v", calls)
	}
}

func maintenanceFixture(t *testing.T) (*applyFixture, groupMaintenancePermit) {
	t.Helper()
	f := newApplyFixture(t, "stable", "v1.0.0")
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	f.a.etcDir = filepath.Join(root, "etc")
	dir := filepath.Join(root, "maintenance")
	for _, p := range []string{filepath.Join(f.a.etcDir, "carlos"), dir} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := groupConfigFixture()
	c.Deadline = f.now.Add(time.Minute).Unix()
	c.ConfigDigest = c.Digest()
	b, _ := json.Marshal(c)
	if err := os.WriteFile(filepath.Join(f.a.etcDir, "carlos", "group.json"), b, 0644); err != nil {
		t.Fatal(err)
	}
	f.a.groupMaintenance = &groupMaintenance{dir: dir, owner: os.Geteuid(), read: func(path string, owner int, mode os.FileMode) ([]byte, error) {
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, hostenv.ErrGroupConfig
		}
		return hostenv.ReadGroupFileAt(root, "/"+filepath.ToSlash(rel), owner, mode)
	}, bootID: func() string { return c.BootID }}
	old, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	sum := sha256.Sum256(old)
	p := groupMaintenancePermit{V: 1, Account: c.Account, Region: c.AWSRegion, Group: c.Group, Instance: c.InstanceID, BootID: c.BootID, ConfigDigest: c.ConfigDigest, Transaction: "tx-1", Phase: "mutation", Action: "apply", OldSHA256: hex.EncodeToString(sum[:]), NewSHA256: strings.Repeat("a", 64), Expires: f.now.Add(time.Hour).Unix()}
	writeMaintenancePermit(t, f, p)
	return f, p
}
func writeMaintenancePermit(t *testing.T, f *applyFixture, p groupMaintenancePermit) {
	t.Helper()
	b, _ := json.Marshal(p)
	if err := os.WriteFile(filepath.Join(f.a.maintenance().dir, "permit.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestGroupMaintenanceClearsHairpinOnce(t *testing.T) {
	for _, action := range []string{"apply", "rollback"} {
		t.Run(action, func(t *testing.T) {
			f, p := maintenanceFixture(t)
			p.Action = action
			p.AllowRollback = true
			writeMaintenancePermit(t, f, p)
			clears := 0
			f.a.maintenance().clearHairpin = func() error { clears++; return nil }
			if err := f.a.requireGroupMaintenance("check"); err != nil || clears != 0 {
				t.Fatalf("check: clears=%d err=%v", clears, err)
			}
			if err := f.a.requireGroupMaintenance(action); err != nil || clears != 1 {
				t.Fatalf("first consumption: clears=%d err=%v", clears, err)
			}
			// These are the real restart entry and the guard used by the relay,
			// activation finish and arm after it. None may tombstone the successor.
			if err := f.a.restartEdge(); err != nil {
				t.Fatal(err)
			}
			f.a.restartRelay()
			for range 3 {
				if err := f.a.requireGroupMaintenance("apply", "rollback"); err != nil || clears != 1 {
					t.Fatalf("post-restart guard: clears=%d err=%v", clears, err)
				}
			}
			if action == "apply" {
				// A failed forward gate consumes rollback while the failed process
				// still runs. Helpers continue selecting the permit's apply action.
				if err := f.a.requireGroupMaintenance("rollback"); err != nil || clears != 2 {
					t.Fatalf("rollback consumption: clears=%d err=%v", clears, err)
				}
				if err := f.a.restartEdge(); err != nil {
					t.Fatal(err)
				}
				f.a.restartRelay()
				for _, guard := range [][]string{{"rollback"}, {"apply", "rollback"}, {"apply", "rollback"}} {
					if err := f.a.requireGroupMaintenance(guard[0], guard[1:]...); err != nil || clears != 2 {
						t.Fatalf("rollback successor guard: clears=%d err=%v", clears, err)
					}
				}
			}
			before := clears
			p.Expires = f.now.Unix()
			writeMaintenancePermit(t, f, p)
			if err := f.a.requireGroupMaintenance("apply", "rollback"); !errors.Is(err, errGroupMaintenance) || clears != before {
				t.Fatalf("expired consumed permit: clears=%d err=%v", clears, err)
			}
		})
	}
}
func TestGroupMaintenanceRetriesFailedHairpinClear(t *testing.T) {
	for _, action := range []string{"apply", "rollback"} {
		t.Run(action, func(t *testing.T) {
			f, p := maintenanceFixture(t)
			p.Action = action
			writeMaintenancePermit(t, f, p)
			clearErr := errors.New("hairpin clear failed")
			clears := 0
			f.a.maintenance().clearHairpin = func() error {
				clears++
				if clears == 1 {
					return clearErr
				}
				return nil
			}
			if err := f.a.requireGroupMaintenance(action); !errors.Is(err, clearErr) || clears != 1 {
				t.Fatalf("first guard: clears=%d err=%v", clears, err)
			}
			if err := f.a.requireGroupMaintenance(action); err != nil || clears != 2 {
				t.Fatalf("retry: clears=%d err=%v", clears, err)
			}
			if err := f.a.restartEdge(); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if err := f.a.requireGroupMaintenance(action); err != nil || clears != 2 {
					t.Fatalf("after success: clears=%d err=%v", clears, err)
				}
			}
			f.a.resetGroupMaintenance()
			p.Transaction = "tx-2"
			writeMaintenancePermit(t, f, p)
			if err := f.a.requireGroupMaintenance(action); err != nil || clears != 3 {
				t.Fatalf("new run: clears=%d err=%v", clears, err)
			}
		})
	}
}

func TestGroupMaintenanceFailedHairpinClearBlocksRestart(t *testing.T) {
	f, _ := maintenanceFixture(t)
	clearErr := errors.New("hairpin clear failed")
	clears := 0
	f.a.maintenance().clearHairpin = func() error {
		clears++
		return clearErr
	}
	if err := f.a.notePendingRearm([]string{"carlos-adopt.timer"}); err != nil {
		t.Fatal(err)
	}
	f.a.rearmPending()
	if clears != 1 || len(f.calls) != 0 {
		t.Fatalf("pending rearm: clears=%d calls=%v", clears, f.calls)
	}
	for want := 2; want <= 3; want++ {
		if err := f.a.restartEdge(); !errors.Is(err, clearErr) || clears != want {
			t.Fatalf("restart: clears=%d want=%d err=%v", clears, want, err)
		}
		if len(f.calls) != 0 {
			t.Fatalf("failed clear allowed systemctl: %v", f.calls)
		}
	}
	if _, err := os.Stat(f.a.file(rearmPendingFile)); err != nil {
		t.Fatalf("failed clear lost pending rearm: %v", err)
	}
}

func TestGroupMaintenancePermit(t *testing.T) {
	for _, bad := range []string{"valid", "missing", "account", "region", "group", "iid", "boot", "transaction", "old", "new", "digest", "expiry", "verify", "return", "revoked", "mode", "symlink", "hardlink", "directory", "oversize", "unknown", "trailing", "parent-mode", "marker-mode", "marker-corrupt", "agent-receipt"} {
		t.Run(bad, func(t *testing.T) {
			f, p := maintenanceFixture(t)
			path := filepath.Join(f.a.maintenance().dir, "permit.json")
			switch bad {
			case "account":
				p.Account = "other"
			case "region":
				p.Region = "other"
			case "group":
				p.Group = "other"
			case "iid":
				p.Instance = "other"
			case "boot":
				p.BootID = "other"
			case "transaction":
				p.Transaction = "../escape"
			case "old":
				p.OldSHA256 = strings.Repeat("b", 64)
			case "new":
				p.NewSHA256 = "unsigned"
			case "digest":
				p.ConfigDigest = "other"
			case "expiry":
				p.Expires = f.now.Unix()
			case "verify", "return", "revoked":
				p.Phase = bad
			}
			writeMaintenancePermit(t, f, p)
			switch bad {
			case "missing":
				os.Remove(path)
			case "mode":
				os.Chmod(path, 0644)
			case "symlink":
				os.Rename(path, path+".real")
				os.Symlink(path+".real", path)
			case "hardlink":
				os.Link(path, path+".link")
			case "directory":
				os.Remove(path)
				os.Mkdir(path, 0600)
			case "oversize":
				os.WriteFile(path, []byte(strings.Repeat(" ", 65537)), 0600)
			case "unknown":
				b, _ := os.ReadFile(path)
				os.WriteFile(path, append(b[:len(b)-1], []byte(`,"extra":1}`)...), 0600)
			case "trailing":
				b, _ := os.ReadFile(path)
				os.WriteFile(path, append(b, []byte(` {}`)...), 0600)
			case "parent-mode":
				os.Chmod(f.a.maintenance().dir, 0770)
			case "marker-mode":
				os.Chmod(filepath.Join(f.a.etcDir, "carlos", "group.json"), 0664)
			case "marker-corrupt":
				os.WriteFile(filepath.Join(f.a.etcDir, "carlos", "group.json"), []byte(`{}`), 0644)
			case "agent-receipt":
				os.Remove(path)
				os.MkdirAll(filepath.Join(f.a.dataDir, "carlos", "group-admission"), 0700)
				b, _ := json.Marshal(p)
				os.WriteFile(filepath.Join(f.a.dataDir, "carlos", "group-admission", "receipt.json"), b, 0600)
			}
			err := f.a.restartEdge()
			if (err == nil) != (bad == "valid") {
				t.Fatalf("%s: %v", bad, err)
			}
			if bad != "valid" && len(f.calls) != 0 {
				t.Fatalf("side effects: %v", f.calls)
			}
		})
	}
	t.Run("production-owner", func(t *testing.T) {
		f, _ := maintenanceFixture(t)
		f.a.maintenance().owner = 0
		if f.a.restartEdge() == nil {
			t.Fatal("nonroot config trusted")
		}
	})
	t.Run("replay-and-expiry", func(t *testing.T) {
		f, _ := maintenanceFixture(t)
		if err := f.a.restartEdge(); err != nil {
			t.Fatal(err)
		}
		g := f.a.maintenance()
		g.permit = nil
		g.used = nil
		if f.a.restartEdge() == nil {
			t.Fatal("stale permit replayed")
		}
		f.now = f.now.Add(2 * time.Hour)
		if f.a.restartEdge() == nil {
			t.Fatal("expired permit mutated")
		}
	})
	t.Run("rollback", func(t *testing.T) {
		f, p := maintenanceFixture(t)
		old, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
		os.WriteFile(systemPrevPath(f.a.optDir), old, 0755)
		if f.a.groupTarget(systemPrevPath(f.a.optDir), true) == nil {
			t.Fatal("implicit rollback")
		}
		p.AllowRollback = true
		writeMaintenancePermit(t, f, p)
		if err := f.a.groupTarget(systemPrevPath(f.a.optDir), true); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(systemPrevPath(f.a.optDir), []byte("wrong"), 0755)
		if f.a.groupTarget(systemPrevPath(f.a.optDir), true) == nil {
			t.Fatal("wrong rollback artifact")
		}
	})
	t.Run("target", func(t *testing.T) {
		f, _ := maintenanceFixture(t)
		if f.a.groupTarget(systemBinaryPath(f.a.optDir), false) == nil {
			t.Fatal("wrong new artifact")
		}
	})
	t.Run("expired-before-repoint", func(t *testing.T) {
		f, _ := maintenanceFixture(t)
		f.a.beforeSwap = func() { f.now = f.now.Add(2 * time.Hour) }
		called := false
		err := f.a.activationGuard(t.Context(), "v1.0.0", "v1.0.0", func(context.Context) error { called = true; return nil })
		if err == nil || called {
			t.Fatal("repoint after expiry")
		}
	})
}
func TestGroupMaintenanceInitialInstall(t *testing.T) {
	f, _ := maintenanceFixture(t)
	f.edgeStartedThisBoot = false
	if err := f.a.requireGroupInstall(); err != nil {
		t.Fatal(err)
	}
	if !groupInstallationConsumed(f.a.etcDir) {
		t.Fatal("permission not consumed")
	}
	f.a.maintenance().initial = false
	if f.a.requireGroupInstall() == nil {
		t.Fatal("initial installation replayed")
	}
	f2, _ := maintenanceFixture(t)
	if f2.a.requireGroupInstall() == nil {
		t.Fatal("booted member reused installation")
	}
}
func TestGroupMaintenanceUnitPreservation(t *testing.T) {
	f, _ := maintenanceFixture(t)
	if err := preserveGroupUnits(f.a.etcDir); err != nil {
		t.Fatal(err)
	}
	if err := preserveGroupUnits(f.a.etcDir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(f.a.etcDir, "systemd/system/carlos-edge.service.d/50-group.conf"))
	if err != nil || string(b) != groupUnitProtection || !strings.Contains(string(b), "Restart=no") {
		t.Fatalf("drop-in: %s %v", b, err)
	}
	for _, u := range []string{systemUpdatePathUnit, "carlos-system-update.service", systemRecoverUnit, imageEnsureUnit} {
		to, err := os.Readlink(filepath.Join(f.a.etcDir, "systemd/system", u))
		if err != nil || to != "/dev/null" {
			t.Fatal(u, to, err)
		}
	}
	if err := f.a.arm(bootstrapPlan{Enabled: append([]string{systemEdgeUnit}, ensureSystemArmed...)}); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.calls {
		if strings.Contains(call, "system-update") || strings.Contains(call, "system-recover") {
			t.Fatal("automatic update armed", call)
		}
	}
}

func TestGroupMaintenanceSystemLegDisabled(t *testing.T) {
	get := func(k string) string {
		if k == "CARLOS_BOX_REFERENCE" {
			return "group"
		}
		return ""
	}
	if l := newSystemLeg(nil, nil, get, t.TempDir(), t.TempDir()); l != nil {
		t.Fatal("group self-update leg armed")
	}
	if l := newSystemLeg(nil, nil, func(string) string { return "" }, t.TempDir(), t.TempDir()); l == nil {
		t.Fatal("fixed self-update changed")
	}
}
func TestGroupMaintenanceRepair(t *testing.T) {
	f, p := maintenanceFixture(t)
	p.Action = "repair"
	writeMaintenancePermit(t, f, p)
	probe := func(args ...string) (string, error) {
		if args[0] == "is-enabled" {
			return "disabled", nil
		}
		return "inactive", nil
	}
	ensureSystemUnitsWithGuard(f.a.etcDir, f.a.lockPath(), f.a.ops.systemctl, probe, t.Logf, f.a)
	for _, call := range f.calls {
		if strings.Contains(call, "system-update") || strings.Contains(call, "system-recover") {
			t.Fatal("repair rearmed update", call)
		}
	}
	if _, err := os.Stat(filepath.Join(f.a.etcDir, "systemd/system", instanceControlSocket)); err != nil {
		t.Fatal("repair did not install control socket", err)
	}
	b, err := os.ReadFile(filepath.Join(f.a.etcDir, "systemd/system/carlos-edge.service.d/50-group.conf"))
	if err != nil || string(b) != groupUnitProtection {
		t.Fatal("repair lost group drop-in", err)
	}
	for _, u := range []string{systemUpdatePathUnit, "carlos-system-update.service", systemRecoverUnit, imageEnsureUnit} {
		to, err := os.Readlink(filepath.Join(f.a.etcDir, "systemd/system", u))
		if err != nil || to != "/dev/null" {
			t.Fatal("repair lost mask", u)
		}
	}
}

func TestGroupMaintenanceBootstrap(t *testing.T) {
	f, _ := maintenanceFixture(t)
	if unlock, err := f.a.guardGroupBootstrap(); err == nil {
		unlock()
		t.Fatal("booted bootstrap accepted")
	}
	f.edgeStartedThisBoot = false
	unlock, err := f.a.guardGroupBootstrap()
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := f.a.requireGroupInstall(); err != nil {
		t.Fatal(err)
	}
	if unlock, err := f.a.guardGroupBootstrap(); err == nil {
		unlock()
		t.Fatal("bootstrap reused consumed initial permission")
	}
}
func TestGroupMaintenanceStrictPermit(t *testing.T) {
	_, p := maintenanceFixture(t)
	raw, _ := json.Marshal(p)
	for _, b := range [][]byte{append([]byte(`{"v":1,`), raw[1:]...), bytes.Replace(raw, []byte(`"v"`), []byte(`"V"`), 1), bytes.Replace(raw, []byte(`"allow_rollback":false`), []byte(`"allow_rollback":null`), 1), bytes.Replace(raw, []byte(`,"allow_rollback":false`), nil, 1)} {
		var out groupMaintenancePermit
		if decodeMaintenancePermit(b, &out) == nil {
			t.Fatalf("ambiguous permit accepted: %s", b)
		}
	}
}

func TestGroupMaintenanceApplyAndRecovery(t *testing.T) {
	for _, mode := range []string{"apply", "rollback", "recovery", "wrong-signed-target"} {
		t.Run(mode, func(t *testing.T) {
			m, p := maintenanceFixture(t)
			f, _ := applyHappy(t)
			f.a.etcDir = m.a.etcDir
			f.a.groupMaintenance = m.a.groupMaintenance
			old, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
			sum := sha256.Sum256(old)
			p.OldSHA256 = hex.EncodeToString(sum[:])
			body, _ := os.ReadFile(systemCachePath(f.a.dataDir, "v2"))
			sum = sha256.Sum256(body)
			p.NewSHA256 = hex.EncodeToString(sum[:])
			p.AllowRollback = true
			if mode == "wrong-signed-target" {
				p.NewSHA256 = strings.Repeat("d", 64)
			}
			writeMaintenancePermit(t, f, p)
			envPath := filepath.Join(f.a.etcDir, "carlos/host.env")
			os.WriteFile(envPath, []byte("EXISTING=value\n"), 0600)
			certPath := filepath.Join(f.a.dataDir, "cert.pem")
			os.WriteFile(certPath, []byte("preserved cert"), 0600)
			if mode == "rollback" {
				f.edgeUp = false
				orig := f.a.ops.systemctl
				f.a.ops.systemctl = func(args ...string) (string, error) {
					if args[0] == "restart" && systemCacheHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) {
						f.edgeUp = true
					}
					return orig(args...)
				}
			}
			err := f.a.Run(t.Context(), false)
			if mode == "wrong-signed-target" {
				if err == nil || len(f.calls) != 0 {
					t.Fatal("executed unpermitted signed artifact", err, f.calls)
				}
				return
			}
			if mode == "rollback" {
				if err == nil || f.result() == nil || f.result().Outcome != systemOutcomeRolledBack {
					t.Fatal("rollback", err, f.result())
				}
			} else if err != nil || f.result() == nil || f.result().Outcome != systemOutcomeApplied {
				t.Fatal("apply", err, f.result())
			}
			if mode == "recovery" {
				// Reconstruct a pre-gate crash journal and explicitly authorize rollback.
				req, _ := f.a.readRequest()
				f.a.journal(systemJournal{Phase: systemPhaseInstalled, Target: "v2", PrevBuild: "v1", PromotedAt: req.PromotedAt})
				f.a.maintenance().used = nil
				f.a.maintenance().permit = nil
				p.Action = "rollback"
				writeMaintenancePermit(t, f, p)
				if err := f.a.Run(t.Context(), true); err != nil {
					t.Fatal("authorized recovery", err)
				}
				if !systemCacheHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) {
					t.Fatal("recovery did not restore recorded artifact")
				}
			}
			for _, call := range f.calls {
				if (strings.HasPrefix(call, "systemctl enable") || strings.HasPrefix(call, "systemctl start")) && (strings.Contains(call, "system-update") || strings.Contains(call, "system-recover")) {
					t.Fatal("rearmed automatic update", call)
				}
			}
			for path, want := range map[string]string{envPath: "EXISTING=value\n", certPath: "preserved cert"} {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Fatal("restart-time configuration changed", path, err)
				}
			}
			for _, u := range []string{systemUpdatePathUnit, "carlos-system-update.service", systemRecoverUnit, imageEnsureUnit} {
				to, err := os.Readlink(filepath.Join(f.a.etcDir, "systemd/system", u))
				if err != nil || to != "/dev/null" {
					t.Fatal("apply/recovery mask lost", u)
				}
			}
		})
	}
}

func TestGroupMaintenanceInitialChannelInstall(t *testing.T) {
	m, _ := maintenanceFixture(t)
	f := newChannelFixture(t, "")
	f.a.etcDir = m.a.etcDir
	f.a.groupMaintenance = m.a.groupMaintenance
	f.edgeStartedThisBoot = false
	f.in.group = true
	if _, err := f.in.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !groupInstallationConsumed(f.a.etcDir) {
		t.Fatal("edge could start without consumed initial permission")
	}
	if _, err := f.in.run(t.Context()); err == nil {
		t.Fatal("direct reentry reused first boot")
	}
}

func TestGroupMaintenanceArtifactLink(t *testing.T) {
	f, _ := maintenanceFixture(t)
	path := systemBinaryPath(f.a.optDir)
	if err := os.Rename(path, path+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".real", path); err != nil {
		t.Fatal(err)
	}
	if err := f.a.restartEdge(); err == nil || len(f.calls) != 0 {
		t.Fatal("followed artifact link", err, f.calls)
	}
}

func TestGroupMaintenanceBootstrapLaunchPlan(t *testing.T) {
	for _, group := range []bool{false, true} {
		t.Run(fmtGroupMode(group), func(t *testing.T) {
			root := t.TempDir()
			output, err := os.CreateTemp(t.TempDir(), "bootstrap-output")
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			original := os.Stdout
			os.Stdout = output
			defer func() { os.Stdout = original }()
			err = bootstrapWithGroup(root, nil, false, group)
			os.Stdout = original
			if err != nil {
				t.Fatal(err)
			}
			printed, err := os.ReadFile(output.Name())
			if err != nil {
				t.Fatal(err)
			}
			names, err := unitNames()
			if err != nil {
				t.Fatal(err)
			}
			automatic := []string{"carlos-system-update.path", "carlos-system-update.service", "carlos-system-recover.service", "carlos-image-ensure.service"}
			for _, name := range names {
				path := filepath.Join(root, "etc/systemd/system", name)
				if group && slices.Contains(automatic, name) {
					if to, err := os.Readlink(path); err != nil || to != "/dev/null" {
						t.Errorf("automatic unit not masked: %s %s %v", name, to, err)
					}
					if strings.Contains(string(printed), "wrote "+path) {
						t.Errorf("automatic unit written: %s", name)
					}
					continue
				}
				got, err := os.ReadFile(path)
				want, _ := unitsFS.ReadFile("units/" + name)
				want = claimUnitContent(name, want, claimUnitSettings{})
				if err != nil || !bytes.Equal(got, want) {
					t.Errorf("unit changed: %s %v", name, err)
				}
			}
			var commands [][]string
			for _, line := range strings.Split(string(printed), "\n") {
				if strings.HasPrefix(line, "  systemctl ") && !strings.Contains(line, "systemd-journald") {
					commands = append(commands, strings.Fields(strings.TrimPrefix(line, "  systemctl ")))
				}
			}
			wantEnabled := append([]string(nil), enabledUnits...)
			if group {
				wantEnabled = slices.DeleteFunc(wantEnabled, func(u string) bool { return slices.Contains(automatic, u) })
				drop, err := os.ReadFile(filepath.Join(root, "etc/systemd/system/carlos-edge.service.d/50-group.conf"))
				if err != nil || string(drop) != groupUnitProtection {
					t.Errorf("group drop-in: %s %v", drop, err)
				}
				conf, err := os.ReadFile(filepath.Join(root, "etc/tmpfiles.d/carlos-group-maintenance.conf"))
				if err != nil || string(conf) != "d /run/carlos-group-maintenance 0700 root root -\n" {
					t.Errorf("group runtime directory: %s %v", conf, err)
				}
			} else {
				if _, err := os.Stat(filepath.Join(root, "etc/systemd/system/carlos-edge.service.d/50-group.conf")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("fixed bootstrap gained group drop-in", err)
				}
				conf, err := os.ReadFile(filepath.Join(root, "etc/tmpfiles.d/carlos.conf"))
				if err != nil || string(conf) != tmpfilesConf {
					t.Fatal("fixed tmpfiles changed", err)
				}
			}
			if !reflect.DeepEqual(commands, systemctlPlan(wantEnabled)) {
				t.Errorf("launch plan: got %v want %v", commands, systemctlPlan(wantEnabled))
			}
		})
	}
}
func fmtGroupMode(group bool) string {
	if group {
		return "group"
	}
	return "fixed"
}

func TestGroupMaintenanceActionBinding(t *testing.T) {
	entries := map[string]func(*applyFixture) error{
		"quiesce": func(f *applyFixture) error { _, err := f.a.quiesce(); return err },
		"repoint": func(f *applyFixture) error {
			return f.a.activationGuard(t.Context(), "v1", "v1", func(context.Context) error { f.calls = append(f.calls, "REPOINT"); return nil })
		},
		"units": func(f *applyFixture) error { return f.a.installUnits(t.Context(), t.TempDir(), nil) },
		"stage-plan": func(f *applyFixture) error {
			_, _, err := f.a.stagePlan(t.Context(), systemBinaryPath(f.a.optDir), t.TempDir())
			return err
		},
		"restart-edge":      func(f *applyFixture) error { return f.a.restartEdge() },
		"restart-control":   func(f *applyFixture) error { return f.a.restartInstanceControl() },
		"restart-relay":     func(f *applyFixture) error { f.a.restartRelay(); return nil },
		"restart-inference": func(f *applyFixture) error { f.a.restartInference(); return nil },
		"arm":               func(f *applyFixture) error { return f.a.arm(currentBootstrapPlan()) },
		"rearm":             func(f *applyFixture) error { return f.a.rearm([]string{"carlos-adopt.timer"}) },
		"rearm-pending": func(f *applyFixture) error {
			if err := f.a.notePendingRearm([]string{"carlos-adopt.timer"}); err != nil {
				return err
			}
			f.a.rearmPending()
			return nil
		},
	}
	// The void entries swallow their refusal (they return nothing); the
	// no-mutation and permit-not-consumed checks below still prove they
	// did nothing.
	void := map[string]bool{"restart-relay": true, "restart-inference": true, "rearm-pending": true}
	for name, entry := range entries {
		for _, action := range []string{"install", "repair"} {
			t.Run(name+"/"+action, func(t *testing.T) {
				f, p := maintenanceFixture(t)
				p.Action = action
				writeMaintenancePermit(t, f, p)
				err := entry(f)
				if !void[name] && !errors.Is(err, errGroupMaintenance) {
					t.Errorf("wrong action accepted: %v", err)
				}
				if len(f.calls) != 0 {
					t.Errorf("wrong action mutated: %v", f.calls)
				}
				if _, err := os.Stat(filepath.Join(f.a.maintenance().dir, "used-"+p.Transaction+"-"+action)); !errors.Is(err, os.ErrNotExist) {
					t.Error("wrong action consumed", err)
				}
				if name == "rearm-pending" {
					if _, err := os.Stat(f.a.file(rearmPendingFile)); err != nil {
						t.Error("refusal lost pending rearm", err)
					}
				}
			})
		}
	}
	for _, action := range []string{"rollback", "repair"} {
		t.Run("stage/"+action, func(t *testing.T) {
			f, p := maintenanceFixture(t)
			p.Action = action
			writeMaintenancePermit(t, f, p)
			if err := f.a.groupStageDigest(p.NewSHA256); !errors.Is(err, errGroupMaintenance) {
				t.Fatal("staged wrong action", err)
			}
			if _, err := os.Stat(filepath.Join(f.a.maintenance().dir, "used-"+p.Transaction+"-"+action)); !errors.Is(err, os.ErrNotExist) {
				t.Error("staging consumed refused permit", err)
			}
			f.a.resetGroupMaintenance()
			if err := f.a.requireGroupMaintenance(action); err != nil {
				t.Fatal("refused permit cannot authorize its own action", err)
			}
		})
	}
	t.Run("generic-mutation", func(t *testing.T) {
		f, _ := maintenanceFixture(t)
		if err := f.a.requireGroupMaintenance("mutation"); !errors.Is(err, errGroupMaintenance) {
			t.Fatal("generic mutation accepted", err)
		}
	})
}
