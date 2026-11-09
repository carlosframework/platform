package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func fixtureSandboxEnvironment(t *testing.T, f *applyFixture, raw string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("host.env no-follow opener is Linux-only")
	}
	path := filepath.Join(f.a.etcDir, "carlos", "host.env")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	// Match a file systemd accepts: non-root owner, group write, two links,
	// and a group-writable parent. Exercise the real production opener.
	if err := os.Chmod(path, 0660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0770); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, 65534, -1); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(path, path+".alias"); err != nil {
		t.Fatal(err)
	}
	f.a.sandboxEnvironment = func() (func(string) string, error) { return sandboxHostEnvironmentAt(path) }

}

func TestExecSandboxEnvironmentSyntax(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"; comment\n# comment\n\nNOT AN ASSIGNMENT\nOTHER=first\nOTHER=second\nCARLOS_EXEC_SANDBOX=systemd\n", "systemd"},
		{"CARLOS_EXEC_SANDBOX=gvisor\nCARLOS_EXEC_SANDBOX=systemd\n", "systemd"},
		{"CARLOS_EXEC_SANDBOX=systemd\nCARLOS_EXEC_SANDBOX=gvisor\n", "gvisor"},
		{" CARLOS_EXEC_SANDBOX = \"systemd\" \t\n", "systemd"},
		{"CARLOS_EXEC_SANDBOX='systemd'\n", "systemd"},
		{"CARLOS_EXEC_SANDBOX=sys\\\ntemd\n", "systemd"},
		{"CARLOS_EXEC_SANDBOX=\"sys\\\ntemd\"\n", "systemd"},
		{"OTHER='multi\nCARLOS_EXEC_SANDBOX=gvisor\nline'\nCARLOS_EXEC_SANDBOX=systemd\n", "systemd"},
		{"OTHER=abc\"def\nCARLOS_EXEC_SANDBOX=systemd\n", "systemd"},
		{"CARLOS_EXEC_SANDBOX=systemd # literal\n", "systemd # literal"},
		{"CARLOS_EXEC_SANDBOX=\"systemd\n\"\n", "systemd\n"},
		{"CARLOS_EXEC_SANDBOX=systemd\nCARLOS_EXEC_SANDBOX=\n", ""},
	} {
		getenv := sandboxEnvironmentValues([]byte(tc.raw))
		if tc.want == "systemd" {
			if err := ensureRunsc(context.Background(), getenv, nil, nil); err != nil {
				t.Fatalf("ordinary installer: %v", err)
			}
		}
		if got := getenv("CARLOS_EXEC_SANDBOX"); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.raw, got, tc.want)
		}
	}
}

func TestExecSandboxHandEditedEnvironment(t *testing.T) {
	for _, mode := range []string{"systemd", "gvisor"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := applyHappy(t)
			fixtureSandboxEnvironment(t, f, "; edited by hand\nBARE LINE\nOTHER=one\nOTHER=two\nCARLOS_EXEC_SANDBOX=gvisor\nCARLOS_EXEC_SANDBOX="+mode+"\n")
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			r := f.result()
			if mode == "systemd" {
				if r == nil || r.Outcome != systemOutcomeApplied {
					t.Fatalf("apply: %+v", r)
				}
			} else if r == nil || !strings.Contains(r.Reason, "exec-sandbox floor") {
				t.Fatalf("gvisor apply: %+v", r)
			}
			getenv, readErr := f.a.sandboxEnvironment()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "systemd" {
				if err := ensureRunsc(context.Background(), getenv, nil, nil); err != nil {
					t.Fatalf("installer did not exit successfully: %v", err)
				}
			}
			os.WriteFile(systemPrevPath(f.a.optDir), []byte("#!/bin/sh\necho carlos v1\n"), 0755)
			gateErr := sandboxAllowsPrev(f.a.sandboxEnvironment, systemPrevPath(f.a.optDir))
			if (gateErr != nil) != (mode == "gvisor") {
				t.Fatalf("recovery gate: %v", gateErr)
			}
			writeJSONDurable(f.a.file("journal.json"), systemJournal{Phase: systemPhaseUnits, Target: "v2", PrevBuild: "v1", StartedAt: f.now}, 0600)
			f.edgeStartedThisBoot = false
			err := f.a.Run(context.Background(), true)
			if mode == "systemd" {
				if err != nil {
					t.Fatal(err)
				}
				if j, _ := readSystemJournal(f.a.optDir); j != nil {
					t.Fatal("journal remains")
				}
				current, err := os.ReadFile(systemBinaryPath(f.a.optDir))
				if err != nil || string(current) != "#!/bin/sh\necho carlos v1\n" {
					t.Fatalf("unaware prev not restored: %q %v", current, err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "exec-sandbox floor") {
					t.Fatalf("gvisor recovery: %v", err)
				}
			}
		})
	}
}

func TestExecSandboxUnreadableEnvironmentRecovery(t *testing.T) {
	for _, problem := range []string{"unreadable", "invalid"} {
		t.Run(problem, func(t *testing.T) {
			f, _ := applyHappy(t)
			f.a.sandboxEnvironment = func() (func(string) string, error) {
				if problem == "invalid" {
					return sandboxEnvironmentValues([]byte("CARLOS_EXEC_SANDBOX=invalid\n")), nil
				}
				return nil, fmt.Errorf("%s host.env", problem)
			}
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal("forward refusal not recorded:", err)
			}
			if r := f.result(); r == nil || r.Outcome != systemOutcomeRefused || !strings.Contains(r.Reason, "exec-sandbox floor") {
				t.Fatalf("refusal %+v", r)
			}
			// Backing-up recovery only discards an incomplete backup; it must run even
			// with unreadable configuration, without executing either binary.
			writeJSONDurable(f.a.file("journal.json"), systemJournal{Phase: systemPhaseBackingUp, Target: "v2", PrevBuild: "v1", StartedAt: f.now}, 0600)
			if err := f.a.Run(context.Background(), true); err != nil {
				t.Fatal("recovery returned configuration error:", err)
			}
			if j, _ := readSystemJournal(f.a.optDir); j != nil {
				t.Fatal("backing-up journal not recovered")
			}
			writeJSONDurable(f.a.file("journal.json"), systemJournal{Phase: systemPhaseUnits, Target: "v2", PrevBuild: "v1", StartedAt: f.now}, 0600)
			err := f.a.Run(context.Background(), true)
			if err == nil || !strings.Contains(err.Error(), "exec-sandbox floor") || strings.Contains(err.Error(), problem+" host.env") {
				t.Fatalf("strict prev check not reached: %v", err)
			}
		})
	}
}

func TestExecSandboxCandidateSize(t *testing.T) {
	b := []byte("binary")
	sha := fmt.Sprintf("%x", sha256.Sum256(b))
	for _, size := range []int64{-1, 0, 5, 7, systemArtifactLimit + 1} {
		if _, err := verifiedSandboxCandidate(bytes.NewReader(b), size, sha, execsandbox.EffectiveSystemd); err == nil {
			t.Fatalf("size %d accepted", size)
		}
	}
	got, err := verifiedSandboxCandidate(bytes.NewReader(b), int64(len(b)), sha, execsandbox.EffectiveSystemd)
	if err != nil || !bytes.Equal(got, b) || cap(got) != len(b) {
		t.Fatalf("buffer %d/%d %v", len(got), cap(got), err)
	}
	if _, err := verifiedSandboxCandidate(io.MultiReader(bytes.NewReader(b), errorReader{}), int64(len(b)), sha, execsandbox.EffectiveSystemd); err == nil {
		t.Fatal("EOF check failure accepted")
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("reader failed") }

func TestExecSandboxHostEnvironmentNoFollowAndCap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux opener")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "host.env")
	if err := os.WriteFile(path, []byte("CARLOS_EXEC_SANDBOX=systemd\n"), 0660); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(dir, "link.env")); err != nil {
		t.Fatal(err)
	}
	if _, err := sandboxHostEnvironmentAt(filepath.Join(dir, "link.env")); err == nil {
		t.Fatal("leaf symlink followed")
	}
	parent := filepath.Join(dir, "parent")
	if err := os.Symlink(dir, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := sandboxHostEnvironmentAt(filepath.Join(parent, "host.env")); err == nil {
		t.Fatal("ancestor symlink followed")
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte{'x'}, (1<<20)+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := sandboxHostEnvironmentAt(path); err == nil {
		t.Fatal("oversize env accepted")
	}
}

func TestExecSandboxInvalidDemoEnvironment(t *testing.T) {
	for _, setting := range []string{"", "auto", "systemd", "gvisor", "invalid"} {
		t.Run(setting, func(t *testing.T) {
			f, _ := applyHappy(t)
			fixtureSandboxEnvironment(t, f, "CARLOS_DEMO_BOX=0\nCARLOS_EXEC_SANDBOX="+setting+"\n")
			mode, err := f.a.sandboxMode()
			want := execsandbox.EffectiveSystemd
			if setting == "gvisor" || setting == "invalid" {
				want = execsandbox.EffectiveGVisor
			}
			if mode != want || (err != nil) != (setting == "invalid") {
				t.Fatalf("floor: %s %v", mode, err)
			}
			getenv, err := f.a.sandboxEnvironment()
			if err != nil {
				t.Fatal(err)
			}
			required, err := runscRequired(getenv)
			if required != (want == execsandbox.EffectiveGVisor) || (err != nil) != (setting == "invalid") {
				t.Fatalf("installer: %v %v", required, err)
			}
			if _, _, err := execSandboxConfig(getenv); err == nil {
				t.Fatal("control/agent accepted invalid demo box")
			}
			if want == execsandbox.EffectiveSystemd {
				if err := ensureRunsc(context.Background(), getenv, nil, nil); err != nil {
					t.Fatal(err)
				}
				if err := sandboxAllowsPrev(f.a.sandboxEnvironment, systemPrevPath(f.a.optDir)); err != nil {
					t.Fatalf("floor blocked prev: %v", err)
				}
				body := []byte("unaware candidate")
				if _, err := verifiedSandboxCandidate(bytes.NewReader(body), int64(len(body)), fmt.Sprintf("%x", sha256.Sum256(body)), mode); err != nil {
					t.Fatalf("candidate floor: %v", err)
				}
			}
		})
	}
}
