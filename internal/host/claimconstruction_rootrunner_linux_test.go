//go:build linux && rootrunner

package host

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootparticipation"
	"github.com/carlosframework/platform/internal/rootstate"
)

func init() {
	if len(os.Args) > 1 && os.Args[1] == registryChildCommand {
		if err := RunRegistryChild(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func TestRootFilesSeedInstanceControlConstruction(t *testing.T) {
	runServingParkPeerNamespace(t, false, false, "seed-construction")
}

func filesSeedInstanceControlChild(t *testing.T, binary, root string, listener *net.UnixListener) {
	t.Helper()
	for _, path := range []string{"/data", "/var/lib/carlos-claims"} {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal("refuse existing fixture path", path, err)
		}
		t.Cleanup(func() { os.RemoveAll(path) })
	}
	account, err := user.Lookup("carlos")
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.Atoi(account.Uid)
	gid, _ := strconv.Atoi(account.Gid)
	if err := os.Chown("/data", uid, gid); err != nil {
		t.Fatal(err)
	}
	file, err := listener.File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := os.Create(filepath.Join(root, "control.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestRootFilesSeedInstanceControlPayload$", "-test.v", "-test.timeout=90s")
	cmd.Env = append(os.Environ(), "FILES_SEED_CONTROL=1", "TMPDIR="+root)
	cmd.ExtraFiles = []*os.File{file}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		output.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		output.Close()
		body, _ := os.ReadFile(filepath.Join(root, "control.log"))
		t.Log(string(body))
	})
	// The inherited listener stays open while RunInstanceControl constructs its owners.
}

func TestRootFilesSeedInstanceControlPayload(t *testing.T) {
	if os.Getenv("FILES_SEED_CONTROL") != "1" {
		t.Fatal("invoke through construction witness")
	}
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	t.Setenv("CARLOS_HOST_CLAIM_ORIGINS", "1")
	t.Setenv("CARLOS_MOVES_PHASE1", "")
	t.Setenv("CARLOS_REGION_HA", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DATA_DIR", "/data")
	t.Setenv("LISTEN_FDS", "1")
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	store, resources, owners, _ := fix4JournalFixture(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
	t.Setenv("CARLOS_OPT_DIR", resources.OptDir)
	body, _, err := store.Get(t.Context(), hostactors.Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := release.NewDirStore(dir).Put(t.Context(), hostactors.Key, body, ""); err != nil {
		t.Fatal(err)
	}
	owners.Serving = plan9D5Fixture(t).owners.Sources
	owners.Controllers = productionStopControllers{}
	claimOwnerRegistration.Provider = seedConstructionOwners{owners}
	state, err := rootstate.Open(rootparticipation.Namespace, true, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rootparticipation.Census{Schema: 1, Box: "box", Enrollment: "en", Migration: 1, Revision: 1, LaunchRevision: 1, Complete: true})
	if err := state.Write("census.json", raw); err != nil {
		t.Fatal(err)
	}
	state.Close()
	if err := rootparticipation.RegisterLaunchVerifier(func(context.Context, uint64) error { return nil }); err != nil {
		t.Fatal(err)
	}
	RunInstanceControl(nil)
	t.Fatal("claims-on instance-control returned before serving")
}

type seedConstructionOwners struct{ fix4Owners }

func (o seedConstructionOwners) OpenClaimOwners(_ context.Context, store release.Store, _ ClaimRuntimeResources) (ClaimOwnerBindings, error) {
	owners := o.ClaimOwnerBindings
	authority := *owners.RetirementAuthority
	authority.Store = store
	authority.Directory.Store = store
	owners.RetirementAuthority = &authority
	return owners, nil
}
