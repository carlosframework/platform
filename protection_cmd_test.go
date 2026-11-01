package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

// protectionE2E is a real console whose ops account (bab) has the app shop,
// with its owner signed in to the CLI, and the built carlos binary.
type protectionE2E struct {
	bin, creds string
	rel        release.Store
}

func newProtectionE2E(t *testing.T) *protectionE2E {
	t.Helper()
	bin := buildCarlos(t) // first: useTempCredentials chdirs out of the module
	creds := useTempCredentials(t)
	clearDeploymentEnv(t)
	const addr = "paul@keymail.dev"
	tmp := t.TempDir()
	rel := release.NewDirStore(filepath.Join(tmp, "store"))
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin: ts.URL, Keymail: "http://keymail.invalid",
		Registry: filepath.Join(tmp, "registry.db"), Releases: rel,
		ReleasePub: pub, Key: priv, AppScheme: "http", AppsDomain: "oncarlos.test",
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.AddMember(console.OpsAccountID, addr, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", addr, time.Now()); err != nil {
		t.Fatal(err)
	}
	token, expiresAt := e2eDeviceLogin(t, ts.URL, cst, addr, "e2e@laptop")
	credFile, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	credFile.put(credential{Console: ts.URL, Address: addr, Token: token, ExpiresAt: expiresAt})
	if err := credFile.save(); err != nil {
		t.Fatal(err)
	}
	return &protectionE2E{bin: bin, creds: creds, rel: rel}
}

func (e *protectionE2E) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(e.bin, append([]string{"protection"}, args...)...)
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+e.creds)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// carlos protection through a real console: with no flag it shows the
// switch, --record-only on and off set it in the app's own settings, and
// each answer is the approved deck's (PB-C11, PB-C12).
func TestProtectionCmdSetsAndShows(t *testing.T) {
	e := newProtectionE2E(t)
	const on, off = "Protection records only on shop. Nothing is blocked.\n", "Protection can block on shop again.\n"
	recordOnly := func() bool {
		t.Helper()
		st, _, err := telemetry.Read(context.Background(), e.rel, telemetry.AppKey(release.OpsAccount, "shop"))
		if err != nil {
			t.Fatal(err)
		}
		return telemetry.RecordOnly(st)
	}
	for _, c := range []struct {
		args []string
		want string
		on   bool
	}{
		{nil, off, false},
		{[]string{"--record-only", "on"}, on, true},
		{nil, on, true},
		{[]string{"--record-only", "off"}, off, false},
		{nil, off, false},
	} {
		args := append([]string{"--app", "shop", "--account", "bab"}, c.args...)
		out, err := e.run(t, args...)
		if err != nil || out != c.want {
			t.Fatalf("carlos protection %v: %v\n%q, want %q", c.args, err, out, c.want)
		}
		if recordOnly() != c.on {
			t.Fatalf("after carlos protection %v the stored switch is %v, want %v", c.args, !c.on, c.on)
		}
	}
	// A value that is neither is refused before anything is sent.
	if out, err := e.run(t, "--app", "shop", "--account", "bab", "--record-only", "maybe"); err == nil || !strings.Contains(out, "--record-only") {
		t.Fatalf("--record-only maybe: %v\n%s", err, out)
	}
	if recordOnly() {
		t.Fatal("a refused value wrote")
	}
	// The help line is the deck's (PB-C10).
	out, _ := e.run(t, "-h")
	if !strings.Contains(out, "carlos protection [--account a] [--app x] [--record-only on|off]: show or set whether protection only records on this app") {
		t.Fatalf("help:\n%s", out)
	}
}
