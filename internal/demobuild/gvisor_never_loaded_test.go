package demobuild

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

// cleanUnit stops both build families. On a systemd-mode box the gVisor
// build unit was never started, and naming it to systemctl makes systemd
// load its commandless template and log "Refusing". Unlisted, with no
// cgroup and no job drop-in, it is proven gone without its name.
func TestGVisorBuildNeverLoadedIsNotNamed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		listing   string
		listErr   error
		cgroup    bool
		dropIn    bool
		wantNamed bool
	}{
		{name: "unlisted", listing: "carlos-demo-build-gvisor@ff_1.service loaded inactive dead x\n"},
		{name: "listed", listing: "LISTED loaded active running x\n", wantNamed: true},
		{name: "cgroup present", cgroup: true, wantNamed: true},
		{name: "drop-in present", dropIn: true, wantNamed: true},
		{name: "listing error", listErr: errors.New("bus"), wantNamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeUnitController(t)
			w, j, _, _ := workerFixture(t)
			dir := filepath.Join(w.root, j.ID, "1")
			if err := os.MkdirAll(dir+"/work", 0o700); err != nil {
				t.Fatal(err)
			}
			native, err := layoutFor(w.root, dir, execsandbox.FamilySystemd)
			if err != nil {
				t.Fatal(err)
			}
			gvisor, err := layoutFor(w.root, dir, execsandbox.FamilyGVisor)
			if err != nil {
				t.Fatal(err)
			}
			if tc.cgroup {
				if err := os.Mkdir(filepath.Join(buildCgroupRoot, gvisor.unit), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(buildCgroupRoot, gvisor.unit, "cgroup.events"), []byte("populated 0\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.dropIn {
				if err := os.Mkdir(filepath.Join(unitRoot, gvisor.unit+".d"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			w.removeSandbox = func(string) error { return nil }
			systemctl = func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, strings.Join(args, " "))
				switch args[0] {
				case "list-units":
					return strings.ReplaceAll(tc.listing, "LISTED", gvisor.unit), tc.listErr
				case "show":
					return "LoadState=not-found\nActiveState=inactive\nMainPID=0\nControlPID=0\nSubState=dead\nJob=\n", nil
				}
				return "", nil
			}
			if err := w.cleanUnit(context.Background(), native); err != nil {
				t.Fatal(err)
			}
			named := false
			for _, c := range calls {
				if strings.HasPrefix(c, "list-units") {
					if !strings.HasSuffix(c, " carlos-demo-build-gvisor@*.service") {
						t.Fatalf("listing must ask the family glob: %q", c)
					}
					continue
				}
				if strings.Contains(c, gvisor.unit) {
					named = true
				}
			}
			if named != tc.wantNamed {
				t.Fatalf("gVisor build name passed to systemctl = %v, want %v\n%s", named, tc.wantNamed, strings.Join(calls, "\n"))
			}
			if !strings.Contains(strings.Join(calls, "\n"), "show "+native.unit) {
				t.Fatalf("native build not proven:\n%s", strings.Join(calls, "\n"))
			}
		})
	}
}

// R1 P2-3: the wrapper keeps only systemctlCaptureLimit bytes of output and
// reports success. A listing cut there is not an inventory: the target may
// sit past the cut, so the full proof runs.
func TestGVisorBuildTruncatedListingKeepsTheProof(t *testing.T) {
	fakeUnitController(t)
	w, j, _, _ := workerFixture(t)
	dir := filepath.Join(w.root, j.ID, "1")
	if err := os.MkdirAll(dir+"/work", 0o700); err != nil {
		t.Fatal(err)
	}
	gvisor, err := layoutFor(w.root, dir, execsandbox.FamilyGVisor)
	if err != nil {
		t.Fatal(err)
	}
	var full strings.Builder
	for i := 0; full.Len() <= systemctlCaptureLimit; i++ {
		fmt.Fprintf(&full, "carlos-demo-build-gvisor@%064x_%d.service loaded inactive dead carlos gVisor offline demo build\n", i, i)
	}
	full.WriteString(gvisor.unit + " loaded active running carlos gVisor offline demo build\n")
	var calls []string
	systemctl = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "list-units" {
			var captured limitedLog // what the production wrapper keeps
			captured.Write([]byte(full.String()))
			if strings.Contains(string(captured.b), gvisor.unit) {
				t.Fatal("fixture: target inside the captured part")
			}
			return string(captured.b), nil
		}
		return "LoadState=not-found\nActiveState=inactive\nMainPID=0\nControlPID=0\nSubState=dead\nJob=\n", nil
	}
	if err := stopBuildContext(context.Background(), gvisor); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "show "+gvisor.unit) }) {
		t.Fatalf("truncated listing taken as absence:\n%s", strings.Join(calls, "\n"))
	}
}
