package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/release"
)

// H4-M11 round 2: the whole minting path, through the real CLI. `carlos
// accounts create --owner` writes the manifest and the console materialises
// the owner membership from it. A mixed-case owner names the canonical
// Keymail identity end to end; a Kelvin-sign or long-s owner is refused
// BEFORE anything is written, so it can never become kim@ or sam@ in the
// manifest and then in the console.
func TestAccountsCreateOwnerFollowsTheIdentityContract(t *testing.T) {
	bin := buildCarlos(t)
	for _, tc := range []struct {
		owner, want string // want "" means refused
	}{
		{"  Kim@Keymail.dev ", "kim@keymail.dev"},
		{"Kim@keymail.dev", ""},
		{"ſam@keymail.dev", ""},
	} {
		t.Run(tc.owner, func(t *testing.T) {
			tmp := t.TempDir()
			storeDir := filepath.Join(tmp, "store")
			cmd := exec.Command(bin, "accounts", "create", "-name", "kass", "-owner", tc.owner)
			cmd.Env = carlosTestEnv(t,
				"CARLOS_DEPLOYMENT_BUCKET=",
				"AWS_PROFILE=",
				"CARLOS_DEPLOYMENT_DIR="+storeDir,
				"CARLOS_CREDENTIALS="+filepath.Join(tmp, "credentials"),
				"CARLOS_DATA_DIR="+tmp,
				"HOME="+tmp,
			)
			cmd.Dir = tmp
			out, err := cmd.CombinedOutput()
			store := release.NewDirStore(storeDir)
			keys, lerr := store.List(t.Context(), "accounts/")
			if tc.want == "" {
				if err == nil {
					t.Fatalf("create with owner %q succeeded:\n%s", tc.owner, out)
				}
				if !strings.Contains(string(out), "not a keymail address") {
					t.Errorf("refusal does not say why:\n%s", out)
				}
				if lerr != nil || len(keys) != 0 {
					t.Fatalf("a refused create left %v behind (%v)", keys, lerr)
				}
				return
			}
			if err != nil {
				t.Fatalf("create: %v\n%s", err, out)
			}
			st, err := console.Open(filepath.Join(tmp, "console.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if n, err := console.MaterializeAccounts(t.Context(), store, st); err != nil || n != 1 {
				t.Fatalf("materialized %d (%v), want 1", n, err)
			}
			accts, err := st.AccountsFor(tc.want)
			if err != nil || len(accts) != 1 || accts[0].Role != console.RoleOwner {
				t.Fatalf("AccountsFor(%s) = %+v (%v), want the new account as owner", tc.want, accts, err)
			}
		})
	}
}
