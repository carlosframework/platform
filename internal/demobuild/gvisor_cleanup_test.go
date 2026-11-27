//go:build linux

package demobuild

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorBuildCommandlessCleanup(t *testing.T) {
	for _, load := range []string{"not-found", "bad-setting", "loaded"} {
		t.Run(load, func(t *testing.T) {
			fakeUnitController(t)
			w, j, _, _ := workerFixture(t)
			l, err := layoutFor(w.root, filepath.Join(w.root, j.ID, "1"), execsandbox.FamilyGVisor)
			if err != nil {
				t.Fatal(err)
			}
			systemctl = func(_ context.Context, args ...string) (string, error) {
				if args[0] != "show" {
					return "", errors.New("commandless unit: exit status 5")
				}
				return "LoadState=" + load + "\nActiveState=inactive\nSubState=dead\nMainPID=0\nControlPID=0\nJob=\n", nil
			}
			if err := stopBuildContext(t.Context(), l); err != nil {
				t.Fatal(err)
			}
			// An error returned alongside an otherwise valid show is not proof.
			ctl := systemctl
			systemctl = func(ctx context.Context, args ...string) (string, error) {
				out, _ := ctl(ctx, args...)
				return strings.TrimSpace(out) + "\n", errors.New("bus error")
			}
			if err := stopBuildContext(t.Context(), l); err == nil {
				t.Fatal("ignored show error")
			}
		})
	}
}

func TestGVisorBuildExitDiagnosticsOnly(t *testing.T) {
	for _, fields := range []string{"ExecMainCode=0\nExecMainStatus=0", "ExecMainCode=\nExecMainStatus=", "", "ExecMainCode=2\nExecMainStatus=9"} {
		for _, fault := range []string{"", "result", "output", "termination"} {
			t.Run(fields+"/"+fault, func(t *testing.T) {
				fakeUnitController(t)
				dir := t.TempDir()
				if err := os.Mkdir(dir+"/out", 0700); err != nil {
					t.Fatal(err)
				}
				output := arm64ELF()
				if fault == "output" {
					output = []byte("invalid ELF")
				}
				if err := os.WriteFile(dir+"/out/app", output, 0600); err != nil {
					t.Fatal(err)
				}
				result := "success"
				if fault == "result" {
					result = "exit-code"
				}
				ctl := systemctl
				systemctl = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "list-units" && fault == "termination" {
						// A unit with a main process is loaded.
						return "carlos-demo-build-gvisor@test.service loaded active running x\n", nil
					}
					out, err := ctl(ctx, args...)
					if fault == "termination" {
						out = strings.ReplaceAll(out, "MainPID=0", "MainPID=12")
					}
					return out + fields + "\n", err
				}
				i := &runInvocation{family: execsandbox.FamilyGVisor, dir: dir,
					startWait: func(context.Context) error {
						return buildExitShown("Result="+result+"\n"+fields, execsandbox.FamilyGVisor)
					},
					stop: func() error {
						ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
						defer cancel()
						return stopBuildContext(ctx, buildLayout{unit: "carlos-demo-build-gvisor@test.service", family: execsandbox.FamilyGVisor})
					},
				}
				out, err := Run(context.WithValue(t.Context(), runContextKey{}, i), dir, testLock(t))
				out.Release()
				if (err == nil) != (fault == "") {
					t.Fatalf("fault=%s fields=%q: %v", fault, fields, err)
				}
			})
		}
	}
	if buildExitShown("Result=success\nExecMainStatus=1", execsandbox.FamilySystemd) == nil {
		t.Fatal("changed native exit handling")
	}
}
