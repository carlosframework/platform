//go:build linux

package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/release"
)

func maintenancePrepareFixture(t *testing.T) (*applyFixture, groupMaintenancePermit, *groupMaintenanceCommand) {
	t.Helper()
	f, p, cmd := maintenanceVerbFixture(t)
	body := []byte("#!/bin/sh\necho carlos v2.0.0\n")
	f.promote("v2.0.0", body, false)
	p.NewSHA256, _ = maintenanceBinaryDigest(systemCachePath(f.a.dataDir, "v2.0.0"))
	cmd.sha256 = p.NewSHA256
	if err := os.RemoveAll(systemDataDir(f.a.dataDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := runMaintenanceVerb(cmd, "revoke", nil); err != nil {
		t.Fatal(err)
	}
	c, err := f.a.maintenanceConfig()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, k := range hostenv.Required {
		if !strings.HasPrefix(k, "CARLOS_HOST_CLAIM") {
			env[k] = "1"
		}
	}
	env["CARLOS_RELEASE_PUBKEY"] = base64.StdEncoding.EncodeToString(f.pub)
	env["CARLOS_SECRETS_KEY"] = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	env["CARLOS_DEPLOYMENT_BUCKET"] = c.Bucket
	env["CARLOS_REGION"] = *c.Placement
	env["AWS_REGION"] = c.DeploymentAWSRegion
	env["CARLOS_HIBERNATE_REGION"] = c.AWSRegion
	env["CARLOS_POOLS"] = strings.Join(c.Pools, ",")
	env["CARLOS_REGION_HA"] = "true"
	env["CARLOS_GROUP_ADMISSION"] = "1"
	env["CARLOS_CHANGE_INDEX"] = "read"
	env["CARLOS_TERMINATION_QUEUE_URL"] = c.QueueURL
	env["CARLOS_HIBERNATE_BUCKET"] = c.DataBucket
	env["CARLOS_SYSTEM_CHANNEL"] = f.a.channel
	env[hostenv.BoxReference] = hostenv.GroupReference
	b, err := hostenv.Render(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.a.etcDir, "carlos", "host.env"), b, 0600); err != nil {
		t.Fatal(err)
	}
	current := systemBinaryPath(f.a.optDir)
	delete(f.answer, "version:"+current)
	for _, binary := range []string{filepath.Join(f.a.stagingDir(), "carlos"), systemPrevPath(f.a.optDir)} {
		f.answer["plan:"+binary] = f.answer["plan:"+current]
		f.answer["units:"+binary] = f.answer["units:"+current]
	}
	return f, p, cmd
}

func TestGroupMaintenancePrepareApply(t *testing.T) {
	for _, permit := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-permit", true: "permit"}[permit], func(t *testing.T) {
			f, p, cmd := maintenancePrepareFixture(t)
			for i := 0; i < 2; i++ {
				raw, err := runMaintenanceVerb(cmd, "prepare", nil)
				if err != nil {
					t.Fatal(err)
				}
				var got struct {
					V        int    `json:"v"`
					Artifact string `json:"artifact_sha256"`
					Old      string `json:"old_binary_sha256"`
					Written  bool   `json:"request_written"`
					Config   string `json:"config_check"`
					Cache    string `json:"cache_state"`
				}
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				if got.V != 1 || got.Artifact != p.NewSHA256 || got.Old != p.OldSHA256 || !got.Written || got.Config != "valid" || got.Cache != "verified" || len(raw) > 8192 {
					t.Fatalf("result: %s", raw)
				}
				if !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) || len(f.calls) != 0 {
					t.Fatalf("prepare changed running system: %v", f.calls)
				}
				if _, err := os.Stat(f.a.stagingDir()); !os.IsNotExist(err) {
					t.Fatalf("prepare staged: %v", err)
				}
				if _, err := os.Stat(systemPrevPath(f.a.optDir)); !os.IsNotExist(err) {
					t.Fatalf("prepare made backup: %v", err)
				}
				req, err := f.a.readRequest()
				if err != nil || req.Version != "v2.0.0" || req.NoOp {
					t.Fatalf("request %+v: %v", req, err)
				}
			}
			if permit {
				b, _ := json.Marshal(p)
				if _, err := runMaintenanceVerb(cmd, "permit", b); err != nil {
					t.Fatal(err)
				}
			}
			err := f.a.Run(t.Context(), false)
			if !permit {
				if err == nil || len(f.calls) != 0 || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) {
					t.Fatalf("unguarded apply: %v %v", err, f.calls)
				}
				if _, err := os.Stat(f.a.stagingDir()); !os.IsNotExist(err) {
					t.Fatal("unguarded stage")
				}
			} else if err != nil || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.NewSHA256) || f.result().Outcome != systemOutcomeApplied {
				t.Fatalf("apply: %v %+v", err, f.result())
			}
		})
	}
}

func TestGroupMaintenancePrepareRefuses(t *testing.T) {
	for _, bad := range []string{"digest", "signature", "config-missing", "config-parse", "config-mode", "fixed", "marker", "symlink-cache", "symlink-request"} {
		t.Run(bad, func(t *testing.T) {
			f, p, cmd := maintenancePrepareFixture(t)
			switch bad {
			case "digest":
				cmd.sha256 = strings.Repeat("b", 64)
			case "signature":
				_, priv, _ := ed25519.GenerateKey(nil)
				f.pub = priv.Public().(ed25519.PublicKey)
			case "config-missing":
				os.Remove(filepath.Join(f.a.etcDir, "carlos", "host.env"))
			case "config-parse":
				os.WriteFile(filepath.Join(f.a.etcDir, "carlos", "host.env"), []byte("not an assignment"), 0600)
			case "config-mode":
				os.Chmod(filepath.Join(f.a.etcDir, "carlos", "host.env"), 0644)
			case "fixed":
				os.Remove(filepath.Join(f.a.etcDir, "carlos", "group.json"))
			case "marker":
				os.WriteFile(filepath.Join(f.a.etcDir, "carlos", "group.json"), []byte("{}"), 0644)
			case "symlink-cache":
				if err := os.RemoveAll(filepath.Join(f.a.dataDir, "system")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), filepath.Join(f.a.dataDir, "system")); err != nil {
					t.Fatal(err)
				}
			case "symlink-request":
				os.MkdirAll(systemDataDir(f.a.dataDir), 0755)
				os.Symlink(t.TempDir(), filepath.Dir(systemCachePath(f.a.dataDir, "v2.0.0")))
			}
			if _, err := runMaintenanceVerb(cmd, "prepare", nil); err == nil {
				t.Fatal("accepted " + bad)
			}
			if len(f.calls) != 0 || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) {
				t.Fatalf("side effects: %v", f.calls)
			}
		})
	}
}

func TestGroupMaintenanceCompletedRollback(t *testing.T) {
	for _, mode := range []string{"success", "no-permit", "wrong-old", "apply-consumed", "consumed", "wrong-transaction"} {
		t.Run(mode, func(t *testing.T) {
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
			if mode != "apply-consumed" {
				if _, err := runMaintenanceVerb(cmd, "revoke", nil); err != nil {
					t.Fatal(err)
				}
				p.Action = "rollback"
				if mode == "wrong-transaction" {
					p.Transaction = "other-transaction"
				}
				if mode == "wrong-old" {
					p.OldSHA256 = strings.Repeat("c", 64)
				}
				if mode != "no-permit" {
					b, _ = json.Marshal(p)
					if _, err := runMaintenanceVerb(cmd, "permit", b); err != nil {
						t.Fatal(err)
					}
				}
			}
			if mode == "consumed" {
				if err := consumeGroupAction(f.a.maintenance().dir, "used-"+p.Transaction+"-rollback", f.a.maintenance().owner); err != nil {
					t.Fatal(err)
				}
			}
			f.calls = nil
			f.a.openStore = func(context.Context) (release.Store, ed25519.PublicKey, error) {
				t.Fatal("rollback opened cloud store")
				return nil, nil, nil
			}
			_, err := runMaintenanceVerb(cmd, "rollback", nil)
			if mode != "success" {
				if mode == "wrong-old" {
					if _, e := os.Lstat(filepath.Join(f.a.maintenance().dir, "used-"+p.Transaction+"-rollback")); !os.IsNotExist(e) {
						t.Fatalf("wrong old digest consumed action: %v", e)
					}
				}
				if err == nil || len(f.calls) != 0 || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.NewSHA256) {
					t.Fatalf("bad rollback: %v %v", err, f.calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) || !f.called("systemctl restart carlos-edge") {
				t.Fatalf("rollback not complete: %v", f.calls)
			}
			f.calls = nil
			if _, err := runMaintenanceVerb(cmd, "rollback", nil); err == nil || len(f.calls) != 0 {
				t.Fatalf("replayed rollback: %v %v", err, f.calls)
			}
		})
	}
}

func TestGroupMaintenanceStartedAt(t *testing.T) {
	for _, bad := range []string{"valid", "stat-missing", "auxv-missing", "ticks-missing", "ticks-zero", "stat-invalid", "overflow"} {
		t.Run(bad, func(t *testing.T) {
			root := t.TempDir()
			os.Mkdir(filepath.Join(root, "self"), 0700)
			stat := []byte("cpu 1 2 3\nbtime 1700000000\n")
			aux := make([]byte, 32)
			binary.NativeEndian.PutUint64(aux, 17)
			binary.NativeEndian.PutUint64(aux[8:], 250)
			start := "625"
			switch bad {
			case "ticks-missing":
				binary.NativeEndian.PutUint64(aux, 16)
			case "ticks-zero":
				binary.NativeEndian.PutUint64(aux[8:], 0)
			case "stat-invalid":
				stat = []byte("btime no\n")
			case "overflow":
				start = "18446744073709551615"
			}
			if bad != "stat-missing" {
				os.WriteFile(filepath.Join(root, "stat"), stat, 0600)
			}
			if bad != "auxv-missing" {
				os.WriteFile(filepath.Join(root, "self", "auxv"), aux, 0600)
			}
			got, err := maintenanceProcessStartedAt(root, start)
			if bad == "valid" {
				if err != nil || got != "2023-11-14T22:13:22Z" {
					t.Fatalf("%q %v", got, err)
				}
			} else if err == nil {
				t.Fatalf("accepted %s: %s", bad, got)
			}
			f, _, cmd := maintenanceVerbFixture(t)
			_ = f
			cmd.startedAt = func(string) (string, error) { return got, err }
			raw, e := runMaintenanceVerb(cmd, "status", nil)
			if e != nil {
				t.Fatal(e)
			}
			var s struct {
				Edge struct {
					Started    *string `json:"started_at"`
					Error      *string `json:"error"`
					ClockError *string `json:"started_at_error"`
				} `json:"edge"`
			}
			if json.Unmarshal(raw, &s) != nil {
				t.Fatal(string(raw))
			}
			if bad == "valid" {
				if s.Edge.Started == nil || *s.Edge.Started != got {
					t.Fatal(string(raw))
				}
			} else if s.Edge.Started != nil || s.Edge.ClockError == nil || s.Edge.Error != nil {
				t.Fatal(string(raw))
			}
		})
	}
}

func TestGroupMaintenanceStartedAtLowerBound(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "self"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("btime 1700000000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	aux := make([]byte, 32)
	binary.NativeEndian.PutUint64(aux, 17)
	binary.NativeEndian.PutUint64(aux[8:], 1000)
	if err := os.WriteFile(filepath.Join(root, "self", "auxv"), aux, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := maintenanceProcessStartedAt(root, "990")
	if err != nil {
		t.Fatal(err)
	}
	printed, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatal(err)
	}
	trueBoot := time.Unix(1700000000, 990000000)
	trueStart := trueBoot.Add(990 * time.Millisecond)
	if printed.After(trueStart) || printed.Before(trueStart.Add(-2*time.Second)) {
		t.Fatalf("started_at %s outside two-second lower bound of %s", got, trueStart)
	}
	if early := trueStart.Sub(printed); early != 1980*time.Millisecond {
		t.Fatalf("combined truncation = %s, want 1.98s", early)
	}
}

func TestGroupMaintenancePrepareArguments(t *testing.T) {
	for _, args := range [][]string{{"prepare"}, {"prepare", "--sha256", "bad"}, {"rollback", "extra"}} {
		var out bytes.Buffer
		if code := RunGroupMaintenance(args, strings.NewReader(""), io.Discard, &out); code != 2 {
			t.Fatalf("%v: %d", args, code)
		}
	}
	if !strings.Contains(groupMaintenanceHelp, "attended") || !strings.Contains(groupMaintenanceHelp, "prepare") || !strings.Contains(groupMaintenanceHelp, "accepted means") {
		t.Fatal("missing help")
	}
}

// Count store reads without giving the wrapper a streaming fast path.
type maintenanceCountingStore struct {
	release.Store
	gets map[string]int
}

func (s maintenanceCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets[key]++
	return s.Store.Get(ctx, key)
}

func TestGroupMaintenancePrepareCache(t *testing.T) {
	f, p, cmd := maintenancePrepareFixture(t)
	gets := map[string]int{}
	f.a.openStore = func(context.Context) (release.Store, ed25519.PublicKey, error) {
		return maintenanceCountingStore{f.store, gets}, f.pub, nil
	}
	artifactKey := release.SystemArtifactKey("v2.0.0", f.a.platform)
	for i := 0; i < 2; i++ {
		if _, err := runMaintenanceVerb(cmd, "prepare", nil); err != nil {
			t.Fatal(err)
		}
	}
	if gets[artifactKey] != 1 || gets[release.SystemPointerKey("router", f.a.channel)] != 2 {
		t.Fatalf("GETs: %v", gets)
	}
	// A later agent cache substitution is only input. Apply checks the signed
	// digest again before it executes anything from the cache.
	cache := systemCachePath(f.a.dataDir, "v2.0.0")
	if err := os.WriteFile(cache, []byte("changed cache"), 0644); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p)
	if _, err := runMaintenanceVerb(cmd, "permit", b); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if f.result() == nil || f.result().Outcome != systemOutcomeRefused || !groupArtifactHolds(systemBinaryPath(f.a.optDir), p.OldSHA256) || f.called("systemctl stop") || f.called("run carlos bootstrap") {
		t.Fatalf("cache trusted: %+v %v", f.result(), f.calls)
	}
}

func TestGroupMaintenancePrepareLocalChecksBeforeStore(t *testing.T) {
	for _, which := range []string{"missing-config", "wrong-bucket", "missing-secret", "invalid-secret", "wrong-queue", "claim-mode", "busy", "not-root"} {
		t.Run(which, func(t *testing.T) {
			f, _, cmd := maintenancePrepareFixture(t)
			path := filepath.Join(f.a.etcDir, "carlos", "host.env")
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			env, err := hostenv.Parse(b)
			if err != nil {
				t.Fatal(err)
			}
			switch which {
			case "missing-config":
				os.Remove(path)
			case "wrong-bucket":
				env["CARLOS_DEPLOYMENT_BUCKET"] = "other"
			case "invalid-secret":
				env["CARLOS_SECRETS_KEY"] = "invalid"
			case "missing-secret":
				delete(env, "CARLOS_SECRETS_KEY")
			case "wrong-queue":
				env["CARLOS_TERMINATION_QUEUE_URL"] = "other"
			case "claim-mode":
				env["CARLOS_HOST_CLAIM"] = "1"
			case "not-root":
				cmd.euid = func() int { return 123 }
			case "busy":
				held, e := openMaintenanceLock(f.a.lockPath(), true)
				if e != nil {
					t.Fatal(e)
				}
				defer held.Close()
				if e := flockExclusiveNonblock(held); e != nil {
					t.Fatal(e)
				}
			}
			if which != "missing-config" {
				b, err = hostenv.Render(env)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			f.a.openStore = func(context.Context) (release.Store, ed25519.PublicKey, error) {
				t.Fatal("store opened before local refusal")
				return nil, nil, nil
			}
			if _, err := runMaintenanceVerb(cmd, "prepare", nil); err == nil {
				t.Fatal("accepted " + which)
			}
		})
	}
}

func TestGroupMaintenancePreparePreservesLocalFiles(t *testing.T) {
	f, p, cmd := maintenancePrepareFixture(t)
	hostEnv := filepath.Join(f.a.etcDir, "carlos", "host.env")
	before, err := os.ReadFile(hostEnv)
	if err != nil {
		t.Fatal(err)
	}
	cert := filepath.Join(f.a.dataDir, "cert.pem")
	if err := os.WriteFile(cert, []byte("existing certificate"), 0600); err != nil {
		t.Fatal(err)
	}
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
	if _, err := runMaintenanceVerb(cmd, "revoke", nil); err != nil {
		t.Fatal(err)
	}
	p.Action = "rollback"
	b, _ = json.Marshal(p)
	if _, err := runMaintenanceVerb(cmd, "permit", b); err != nil {
		t.Fatal(err)
	}
	if _, err := runMaintenanceVerb(cmd, "rollback", nil); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string][]byte{hostEnv: before, cert: []byte("existing certificate")} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("local file changed: %s %v", path, err)
		}
	}
	entries, err := os.ReadDir(f.a.rootDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".prepare-") {
			t.Fatalf("scratch left: %s", entry.Name())
		}
	}
}
