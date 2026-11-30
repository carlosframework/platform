package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/carlosframework/platform/internal/execsandbox"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecSandboxFloor(t *testing.T) {
	for _, mode := range []execsandbox.Effective{execsandbox.EffectiveSystemd, execsandbox.EffectiveGVisor, "invalid"} {
		for _, aware := range []bool{false, true} {
			b := []byte("binary")
			if aware {
				b = append(b, execsandbox.ProtocolMarker...)
			}
			got, err := verifiedSandboxCandidate(bytes.NewReader(b), int64(len(b)), fmt.Sprintf("%x", sha256.Sum256(b)), mode)
			allowed := mode == execsandbox.EffectiveSystemd || mode == execsandbox.EffectiveGVisor && aware
			if (err == nil) != allowed {
				t.Fatalf("%s aware=%v: %v", mode, aware, err)
			}
			if allowed && !bytes.Equal(got, b) {
				t.Fatal("changed bytes")
			}
			if _, err := verifiedSandboxCandidate(bytes.NewReader(b), int64(len(b)), strings.Repeat("0", 64), mode); err == nil {
				t.Fatal("bad hash accepted")
			}
		}
	}
}
func TestExecSandboxBaselinePresence(t *testing.T) {
	for _, name := range []string{"system/router/journal.json", "system/guard/carlos", "system/guard/moves", "census"} {
		for _, kind := range []string{"file", "directory", "symlink", "dangling"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				root := t.TempDir()
				opt := filepath.Join(root, "opt")
				units := filepath.Join(root, "units")
				census := filepath.Join(root, "census.json")
				os.MkdirAll(units, 0755)
				os.WriteFile(filepath.Join(units, systemRecoverUnit), []byte("exact"), 0644)
				path := filepath.Join(opt, name)
				if name == "census" {
					path = census
				}
				os.MkdirAll(filepath.Dir(path), 0755)
				switch kind {
				case "file":
					os.WriteFile(path, nil, 0600)
				case "directory":
					os.Mkdir(path, 0700)
				case "symlink":
					os.Symlink(units, path)
				case "dangling":
					os.Symlink(filepath.Join(root, "missing"), path)
				}
				err := checkExecSandboxBaselineAt(opt, units, census, []byte("exact"))
				if err == nil || !strings.Contains(err.Error(), "EXEC-SANDBOX-BASELINE") || !strings.Contains(err.Error(), path) {
					t.Fatalf("%v", err)
				}
			})
		}
	}
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, systemRecoverUnit), []byte("exact"), 0644)
	if err := checkExecSandboxBaselineAt(filepath.Join(root, "opt"), root, filepath.Join(root, "absent"), []byte("exact")); err != nil {
		t.Fatal(err)
	}
	if err := checkExecSandboxBaselineAt(filepath.Join(root, "opt"), root, filepath.Join(root, "absent"), []byte("exacT")); err == nil {
		t.Fatal("changed recovery accepted")
	}
}

func TestExecSandboxFloorNoMutation(t *testing.T) {
	for _, mode := range []string{"gvisor", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			f := newApplyFixture(t, "stable", "v1")
			f.a.sandboxEnvironment = func() (func(string) string, error) {
				return func(k string) string {
					if k == "CARLOS_EXEC_SANDBOX" {
						return mode
					}
					return ""
				}, nil
			}
			os.MkdirAll(f.a.stagingDir(), 0700)
			sentinel := filepath.Join(f.a.stagingDir(), "keep")
			os.WriteFile(sentinel, []byte("untouched"), 0600)
			req := f.promote("v2", []byte("#!/bin/sh\necho carlos v2\n"), false)
			p, err := f.a.verifyPointer(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.a.stageCandidate(context.Background(), p, req)
			if err == nil {
				t.Fatal("unaware accepted")
			}
			if b, _ := os.ReadFile(sentinel); string(b) != "untouched" {
				t.Fatal("staging changed")
			}
			runErr := f.a.Run(context.Background(), false)
			if mode == "gvisor" {
				if runErr != nil {
					t.Fatal(runErr)
				}
				r := f.result()
				if r == nil || r.Reason != "refused: exec-sandbox floor" {
					t.Fatalf("result %+v", r)
				}
			} else if runErr != nil || f.result() == nil || !strings.Contains(f.result().Reason, "EXEC-SANDBOX-CONFIG") {
				t.Fatalf("malformed setting refusal: %v %+v", runErr, f.result())
			}
			if b, _ := os.ReadFile(sentinel); string(b) != "untouched" {
				t.Fatal("Run removed staging after refusal")
			}
			if _, err := os.Stat(f.a.file("journal.json")); !os.IsNotExist(err) {
				t.Fatalf("journal mutated: %v", err)
			}
			before, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
			calls := len(f.calls)
			if _, err := f.a.restoreFiles(context.Background(), &systemJournal{}, false); err == nil {
				t.Fatal("restore allowed")
			}
			after, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
			if !bytes.Equal(before, after) || len(f.calls) != calls {
				t.Fatal("restore mutated box")
			}
		})
	}
}

func TestExecSandboxRecoveryUnit(t *testing.T) {
	raw, err := unitsFS.ReadFile("units/" + systemRecoverUnit)
	if err != nil {
		t.Fatal(err)
	}
	var command string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "ExecStart=") {
			command = strings.TrimSuffix(strings.TrimPrefix(line, "ExecStart=/bin/sh -c '"), "'")
		}
	}
	gate := " && /opt/carlos/carlos system exec-sandbox-allows-prev /opt/carlos/carlos.prev"
	if strings.Count(command, gate) != 1 || strings.ContainsAny(command, "%$") {
		t.Fatalf("bad recovery command %s", command)
	}
	// Preserve the old expression byte for byte except for the one gate
	// and, after it, the PROXY protocol gate (TestRecoverUnitGatesPrev) and
	// the storage generations floor gate
	// (TestRecoverUnitGatesPrevOnGenerations). The moves floor clause reads
	// floor.json and root's own copy of the floor too (hunt H2-M1).
	original := `if [ -x /opt/carlos/system/guard/carlos ] && { [ -e /var/lib/carlos-claims/authority/exec/census.json ] || [ -L /var/lib/carlos-claims/authority/exec/census.json ] || [ -e /opt/carlos/system/guard/moves ] || [ -L /opt/carlos/system/guard/moves ]; }; then exec /opt/carlos/system/guard/carlos system guard-exec recover; fi; if [ -f /opt/carlos/system/router/journal.json ] && [ -x /opt/carlos/carlos.prev ] && [ ! -L /data/.moves/floor.min-release ] && { [ ! -e /data/.moves/floor.min-release ] || [ -f /data/.moves/floor.min-release ]; } && { { ! [ -s /data/.moves/floor.min-release ] && ! [ -e /data/.moves/floor.json ] && ! [ -L /data/.moves/floor.json ]; } || /opt/carlos/carlos.prev system floor-allows-prev /data/.moves/floor.min-release /opt/carlos/carlos.prev.allowed; } && { ! [ -e /opt/carlos/moves-floor.min-release ] || /opt/carlos/carlos.prev system floor-allows-prev /opt/carlos/moves-floor.min-release /opt/carlos/carlos.prev.allowed; } && [ ! -L /data/.moves/seeds-floor.min-release ] && { [ ! -e /data/.moves/seeds-floor.min-release ] || [ -f /data/.moves/seeds-floor.min-release ]; } && { { ! [ -s /data/.moves/seeds-floor.min-release ] && ! [ -e /data/.moves/seeds-floor.json ] && ! [ -L /data/.moves/seeds-floor.json ]; } || /opt/carlos/carlos.prev system floor-allows-prev /data/.moves/seeds-floor.min-release /opt/carlos/carlos.prev.seeds-allowed; } && { ! [ -e /opt/carlos/seeds-floor.min-release ] || /opt/carlos/carlos.prev system floor-allows-prev /opt/carlos/seeds-floor.min-release /opt/carlos/carlos.prev.seeds-allowed; }; then exec /opt/carlos/carlos.prev system apply --recover; fi; exec /opt/carlos/carlos system apply --recover`
	if strings.Replace(strings.Replace(command, gate+proxyRecoveryGate+generationsRecoveryGate, gate, 1), gate, "", 1) != original {
		t.Fatal("recovery changed outside gate")
	}
	for _, gateBody := range []string{"exit 1\n", "missing"} {
		t.Run(gateBody, func(t *testing.T) {
			root := t.TempDir()
			current := filepath.Join(root, "current")
			prev := filepath.Join(root, "prev")
			receipt := filepath.Join(root, "receipt")
			body := "#!/bin/sh\ncase \"$1 $2\" in\n'system exec-sandbox-allows-prev') " + gateBody + ";;\n*) echo current > '" + receipt + "';;\nesac\n"
			os.WriteFile(current, []byte(body), 0755)
			os.WriteFile(prev, []byte("#!/bin/sh\necho prev > '"+receipt+"'\n"), 0755)
			// Execute the real expression with only fixed box paths relocated.
			cmd := strings.ReplaceAll(command, "/opt/carlos/carlos.prev", prev)
			cmd = strings.ReplaceAll(cmd, "/opt/carlos/carlos", current)
			for _, p := range []string{"/opt/carlos/system/guard/carlos", "/var/lib/carlos-claims/authority/exec/census.json", "/opt/carlos/system/guard/moves", "/data/.moves/floor.min-release", "/data/.moves/floor.json", "/opt/carlos/moves-floor.min-release", "/data/.moves/seeds-floor.min-release", "/data/.moves/seeds-floor.json", "/opt/carlos/seeds-floor.min-release"} {
				cmd = strings.ReplaceAll(cmd, p, filepath.Join(root, "absent", filepath.Base(p)))
			}
			journal := filepath.Join(root, "journal")
			os.WriteFile(journal, nil, 0600)
			cmd = strings.ReplaceAll(cmd, "/opt/carlos/system/router/journal.json", journal)
			if gateBody == "missing" {
				cmd = strings.Replace(cmd, current+" system exec-sandbox-allows-prev", filepath.Join(root, "missing-gate")+" system exec-sandbox-allows-prev", 1)
			}
			if out, err := exec.Command("/bin/sh", "-c", cmd).CombinedOutput(); err != nil {
				t.Fatalf("recovery: %v %s", err, out)
			}
			b, _ := os.ReadFile(receipt)
			if string(b) != "current\n" {
				t.Fatalf("recovery ran %q", b)
			}
		})
	}
}

func TestExecSandboxInstallChannelFloor(t *testing.T) {
	f := newChannelFixture(t, "v1.2.0")
	f.a.sandboxEnvironment = func() (func(string) string, error) {
		return func(k string) string {
			if k == "CARLOS_EXEC_SANDBOX" {
				return "gvisor"
			}
			return ""
		}, nil
	}
	os.MkdirAll(f.a.stagingDir(), 0700)
	sentinel := filepath.Join(f.a.stagingDir(), "keep")
	os.WriteFile(sentinel, []byte("untouched"), 0600)
	if _, err := f.in.install(context.Background()); err == nil || !strings.Contains(err.Error(), "exec-sandbox floor") {
		t.Fatalf("install result: %v", err)
	}
	if b, _ := os.ReadFile(sentinel); string(b) != "untouched" {
		t.Fatal("install-channel removed staging")
	}
	current, prev := f.slots(t)
	if len(current) != 0 || len(prev) != 0 {
		t.Fatal("install-channel populated executable slots")
	}
}
