//go:build linux

package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Configure really replaces the process environment. Restore it before the
// next test, including TMPDIR, without ever printing its contents.
func maintenanceRestoreEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("CARLOS_MAINTENANCE_TEST", "1")
	saved := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, entry := range saved {
			k, v, _ := strings.Cut(entry, "=")
			if err := os.Setenv(k, v); err != nil {
				t.Error(err)
			}
		}
	})
}

func maintenanceProductionConfigure(t *testing.T, f *applyFixture, cmd *groupMaintenanceCommand) *int {
	t.Helper()
	maintenanceRestoreEnvironment(t)
	fake := *f.a
	configured := 0
	cmd.configure = func(a *systemApplier, env map[string]string) error {
		configured++
		lock, err := openMaintenanceLock(a.lockPath(), false)
		if err != nil {
			t.Fatal(err)
		}
		lockErr := flockExclusiveNonblock(lock)
		lock.Close()
		if lockErr == nil {
			t.Fatal("configuration ran without the command lock")
		}
		if err := configureMaintenanceApplier(a, env); err != nil {
			return err
		}
		if a.channel != env["CARLOS_SYSTEM_CHANNEL"] || a.optDir != fake.optDir || a.dataDir != fake.dataDir || a.etcDir != fake.etcDir || a.groupMaintenance != fake.groupMaintenance {
			t.Fatal("configuration lost channel, locked roots or guard")
		}
		for _, key := range []string{"CARLOS_RELEASE_PUBKEY", "CARLOS_DEPLOYMENT_BUCKET", "CARLOS_OPT_DIR", "CARLOS_DATA_DIR"} {
			if os.Getenv(key) != env[key] {
				t.Fatalf("configuration did not replace %s", key)
			}
		}
		if os.Getenv("CARLOS_MAINTENANCE_TEST") != "" || os.Getenv("AWS_PROFILE") != "" || os.Getenv("INVOCATION_ID") != "" || !a.handRun {
			t.Fatal("caller environment survived configuration")
		}
		if os.Getenv("PATH") != "/usr/sbin:/usr/bin:/sbin:/bin" || os.Getenv("AWS_MAX_ATTEMPTS") != "1" {
			t.Fatal("missing fixed execution environment")
		}
		// The production constructor and environment selection have run. Keep
		// all I/O local: use the signed fixture store and fake box operations.
		a.openStore = func(context.Context) (release.Store, ed25519.PublicKey, error) {
			pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
			if !bytes.Equal(pub, f.pub) {
				t.Fatal("wrong configured verification key")
			}
			if os.Getenv("CARLOS_DEPLOYMENT_BUCKET") != env["CARLOS_DEPLOYMENT_BUCKET"] {
				t.Fatal("wrong configured bucket")
			}
			return f.store, pub, err
		}
		a.ops, a.platform, a.build, a.soak = fake.ops, fake.platform, fake.build, fake.soak
		a.floorHook, a.rootMoves, a.openRegistry = fake.floorHook, fake.rootMoves, fake.openRegistry
		a.participation, a.floor = fake.participation, fake.floor
		return nil
	}
	return &configured
}

func TestGroupMaintenanceConfiguredApply(t *testing.T) {
	for _, permit := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-permit", true: "permit"}[permit], func(t *testing.T) {
			f, p, cmd := maintenancePrepareFixture(t)
			configured := maintenanceProductionConfigure(t, f, cmd)
			t.Setenv("CARLOS_SYSTEM_CHANNEL", "canary")
			t.Setenv("CARLOS_OPT_DIR", t.TempDir())
			t.Setenv("CARLOS_DATA_DIR", t.TempDir())
			t.Setenv("CARLOS_RELEASE_PUBKEY", "wrong")
			t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "wrong")
			t.Setenv("AWS_PROFILE", "wrong")
			t.Setenv("INVOCATION_ID", "wrong")
			if _, err := runMaintenanceVerb(cmd, "prepare", nil); err != nil {
				t.Fatal(err)
			}
			if permit {
				b, _ := json.Marshal(p)
				if _, err := runMaintenanceVerb(cmd, "permit", b); err != nil {
					t.Fatal(err)
				}
			}
			// Model a new operator shell which has not sourced host.env.
			if err := os.Setenv("CARLOS_SYSTEM_CHANNEL", "canary"); err != nil {
				t.Fatal(err)
			}
			if err := os.Setenv("CARLOS_MAINTENANCE_TEST", "1"); err != nil {
				t.Fatal(err)
			}
			f.a.channel = "canary"
			_, err := runMaintenanceVerb(cmd, "apply", nil)
			if *configured != 2 {
				t.Fatalf("configure calls = %d; apply error = %v", *configured, err)
			}
			if !permit {
				if !errors.Is(err, errGroupMaintenance) || len(f.calls) != 0 || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) {
					t.Fatalf("unguarded apply: %v %v", err, f.calls)
				}
				if _, err := os.Stat(f.a.stagingDir()); !os.IsNotExist(err) {
					t.Fatalf("unguarded staging: %v", err)
				}
			} else if err != nil || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.NewSHA256) || f.result() == nil || f.result().Outcome != systemOutcomeApplied || f.result().Channel != "stable" || !f.called("systemctl restart carlos-edge") {
				t.Fatalf("configured apply: %v %+v %v", err, f.result(), f.calls)
			}
		})
	}
}

func TestGroupMaintenanceApplyEntry(t *testing.T) {
	verb, _, err := maintenanceArguments([]string{"apply"})
	if err != nil || verb != "apply" {
		t.Errorf("apply arguments: %q %v", verb, err)
	}
	if _, _, err := maintenanceArguments([]string{"apply", "extra"}); err == nil {
		t.Fatal("accepted apply arguments")
	}
	for _, bad := range []string{"fixed", "marker", "not-root", "busy", "config"} {
		t.Run(bad, func(t *testing.T) {
			f, p, cmd := maintenancePrepareFixture(t)
			switch bad {
			case "fixed":
				os.Remove(filepath.Join(f.a.etcDir, "carlos", "group.json"))
			case "marker":
				os.WriteFile(filepath.Join(f.a.etcDir, "carlos", "group.json"), []byte("{}"), 0644)
			case "not-root":
				cmd.euid = func() int { return 1 }
			case "config":
				os.Remove(filepath.Join(f.a.etcDir, "carlos", "host.env"))
			case "busy":
				lock, err := openMaintenanceLock(f.a.lockPath(), true)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if err := flockExclusiveNonblock(lock); err != nil {
					t.Fatal(err)
				}
			}
			cmd.configure = func(*systemApplier, map[string]string) error { t.Fatal("configured before local refusal"); return nil }
			if _, err := runMaintenanceVerb(cmd, "apply", nil); err == nil {
				t.Fatal("accepted " + bad)
			}
			if len(f.calls) != 0 || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) {
				t.Fatal("refusal changed box")
			}
		})
	}
	for _, phrase := range []string{"group-maintenance apply", "never bare", "five minutes", "previous_result", "a lower bound, up to two seconds early; compare with a generation at least two seconds later and check the edge identity has not changed"} {
		if !strings.Contains(groupMaintenanceHelp, phrase) {
			t.Errorf("help missing %q", phrase)
		}
	}
}

type maintenanceDeadlineStore struct {
	release.Store
	t        *testing.T
	deadline time.Time
	cancel   context.CancelFunc
	key      string
}

func (s *maintenanceDeadlineStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 5*time.Minute || time.Until(deadline) <= 0 {
		s.t.Fatal("prepare GET has no five-minute deadline")
	}
	if !s.deadline.IsZero() && !s.deadline.Equal(deadline) {
		s.t.Fatal("GET reset the total deadline")
	}
	s.deadline = deadline
	if strings.Contains(key, s.key) {
		s.cancel()
		<-ctx.Done()
		return nil, "", ctx.Err()
	}
	return s.Store.Get(ctx, key)
}

func TestGroupMaintenancePrepareDeadline(t *testing.T) {
	for _, phase := range []string{"pointer", "artifact"} {
		t.Run(phase, func(t *testing.T) {
			f, p, cmd := maintenancePrepareFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			key := release.SystemPointerKey("router", f.a.channel)
			if phase == "artifact" {
				key = release.SystemArtifactKey("v2.0.0", f.a.platform)
			}
			store := &maintenanceDeadlineStore{Store: f.store, t: t, cancel: cancel, key: key}
			f.a.openStore = func(ctx context.Context) (release.Store, ed25519.PublicKey, error) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Minute {
					t.Fatal("store open is unbounded")
				}
				return store, f.pub, nil
			}
			if err := cmd.run(ctx, "prepare", strings.NewReader(""), io.Discard); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			if len(f.calls) != 0 || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) {
				t.Fatal("canceled prepare changed system")
			}
			if _, err := os.Stat(systemRequestPath(f.a.dataDir)); !os.IsNotExist(err) {
				t.Fatalf("canceled request: %v", err)
			}
			if _, err := runMaintenanceVerb(cmd, "revoke", nil); err != nil {
				t.Fatalf("lock retained: %v", err)
			}
			entries, err := os.ReadDir(f.a.rootDir())
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".prepare-") {
					t.Fatal("scratch retained on cancellation")
				}
			}
		})
	}
}

func TestGroupMaintenancePreparePreviousResult(t *testing.T) {
	for _, mode := range []string{systemOutcomeApplied, systemOutcomeRolledBack, systemOutcomeRollbackFailed, "other-channel", "other-version", "other-promotion", systemOutcomeRefused, "corrupt"} {
		t.Run(mode, func(t *testing.T) {
			f, _, cmd := maintenancePrepareFixture(t)
			p, _, err := release.GetSystemPointer(t.Context(), f.store, f.pub, "router", f.a.channel)
			if err != nil {
				t.Fatal(err)
			}
			previous := systemResult{Channel: f.a.channel, Version: p.Current.Version, PromotedAt: p.PromotedAt, Outcome: systemOutcomeRolledBack, At: f.now}
			skip := false
			switch mode {
			case systemOutcomeApplied, systemOutcomeRolledBack, systemOutcomeRollbackFailed:
				previous.Outcome = mode
				skip = true
			case "other-channel":
				previous.Channel = "canary"
			case "other-version":
				previous.Version = "v1.5.0"
			case "other-promotion":
				previous.PromotedAt = previous.PromotedAt.Add(-time.Second)
			case systemOutcomeRefused:
				previous.Outcome = mode
			}
			if err := writeJSONDurable(f.a.file("result.json"), previous, 0644); err != nil {
				t.Fatal(err)
			}
			if mode == "corrupt" {
				if err := os.WriteFile(f.a.file("result.json"), []byte("{"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := runMaintenanceVerb(cmd, "prepare", nil)
			if mode == "corrupt" {
				if err == nil {
					t.Fatal("ignored unreadable result")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Previous *string `json:"previous_result"`
				Written  bool    `json:"request_written"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Written == skip {
				t.Fatalf("request_written: %s", raw)
			}
			if skip && (got.Previous == nil || *got.Previous != mode) {
				t.Fatalf("missing previous result: %s", raw)
			}
			if !skip && mode != systemOutcomeRefused && got.Previous != nil {
				t.Fatalf("unrelated previous result: %s", raw)
			}
			if skip {
				if _, err := os.Stat(systemRequestPath(f.a.dataDir)); !os.IsNotExist(err) {
					t.Fatalf("completed tuple request: %v", err)
				}
			}
			after, err := readSystemResult(f.a.optDir)
			if err != nil || !reflect.DeepEqual(after, &previous) {
				t.Fatalf("changed previous result: %+v %v", after, err)
			}
		})
	}
}

func TestGroupMaintenancePrepareStaleScratch(t *testing.T) {
	f, _, cmd := maintenancePrepareFixture(t)
	stale, err := os.MkdirTemp(f.a.rootDir(), ".prepare-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "partial"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(f.a.rootDir(), ".prepare-operator-notes")
	outside := t.TempDir()
	for _, dir := range []string{keep, filepath.Join(f.a.rootDir(), "staging")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.a.rootDir(), ".prepare-12345")); err != nil {
		t.Fatal(err)
	}
	f.a.openStore = func(context.Context) (release.Store, ed25519.PublicKey, error) {
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Fatal("stale scratch remains at store open")
		}
		return f.store, f.pub, nil
	}
	if _, err := runMaintenanceVerb(cmd, "prepare", nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{keep, filepath.Join(f.a.rootDir(), "staging"), filepath.Join(outside, "keep")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("removed unrelated file %s: %v", path, err)
		}
	}
}
