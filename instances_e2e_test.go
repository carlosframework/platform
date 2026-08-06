// End-to-end acceptance test for issue #66: `carlos instances
// enable/create/list/delete` working through the console API with `carlos
// auth login` alone — the last step between "promoted" and "reachable"
// without a box shell or bucket credentials.
//
// Follows TestE2ECLIThroughConsole's shape (auth_e2e_test.go): a REAL
// console.Server over a DirStore, a device-flow login landing a real bearer
// token in a temp credential file, then — with NO store env set — the real
// run* functions driven in-process. Ground truth is the DirStore's own
// manifest and record objects, plus the `stdout` seam's confirmation lines
// (these verbs print through cli.go's stdout var, so captureStdout reaches
// them).
package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestE2EInstancesThroughConsole(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	checkNoRegistry := requireNoRegistryTouch(t)

	tmp := t.TempDir()
	relStore := release.NewDirStore(filepath.Join(tmp, "store"))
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
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin:     ts.URL,
		Keymail:    "http://keymail.invalid", // never dialled — see e2eDeviceLogin
		Registry:   filepath.Join(tmp, "registry.db"),
		Releases:   relStore,
		ReleasePub: pub,
		Key:        priv,
		AppScheme:  "http",
		AppsDomain: "oncarlos.test",
	}, cst)
	if err != nil {
		t.Fatal(err)
	}

	const addr = "paul@keymail.dev"
	if err := cst.AddMember(console.OpsAccountID, addr, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "titogo", addr, time.Now()); err != nil {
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

	// --- enable: the console pins the domain to the account's platform
	// subdomain; no -domain crosses the wire ---------------------------------
	const domain = "bab.oncarlos.test"
	buf := captureStdout(t)
	runInstancesEnable([]string{"-app", "titogo", "-account", "ops", "-channel", "beta"})
	if want := "enabled instances for titogo under " + domain; !strings.Contains(buf.String(), want) {
		t.Fatalf("enable stdout = %q, want %q", buf.String(), want)
	}
	m, err := provision.GetManifest(context.Background(), relStore, release.OpsAccount, "titogo")
	if err != nil {
		t.Fatalf("manifest after enable: %v", err)
	}
	if m.Domain != domain || m.Channel != "beta" || m.Pool != "" {
		t.Fatalf("manifest = %+v, want %s on beta with the shared pool", m, domain)
	}

	// --- create: the app's own platform host, one label under the pin ------
	host := "titogo." + domain
	buf.Reset()
	runInstancesCreate([]string{"-app", "titogo", "-account", "ops", "-host", host})
	if want := "created instance " + host + " (channel beta)"; !strings.Contains(buf.String(), want) {
		t.Fatalf("create stdout = %q, want %q", buf.String(), want)
	}
	rec, err := provision.GetRecord(context.Background(), relStore, release.OpsAccount, "titogo", host)
	if err != nil {
		t.Fatalf("record after create: %v", err)
	}
	if rec.Channel != "beta" || rec.Slug != "titogo" || rec.CreatedBy != addr {
		t.Fatalf("record = %+v, want beta/titogo created by %s", rec, addr)
	}

	// --- list ----------------------------------------------------------------
	buf.Reset()
	runInstancesList([]string{"-app", "titogo", "-account", "ops"})
	if out := buf.String(); !strings.Contains(out, host) || !strings.Contains(out, "beta") {
		t.Fatalf("list stdout = %q, want the record's host and channel", out)
	}

	// --- delete: idempotent record retirement -------------------------------
	buf.Reset()
	runInstancesDelete([]string{"-app", "titogo", "-account", "ops", "-host", host})
	if want := "deleted instance " + host; !strings.Contains(buf.String(), want) {
		t.Fatalf("delete stdout = %q, want %q", buf.String(), want)
	}
	if _, err := provision.GetRecord(context.Background(), relStore, release.OpsAccount, "titogo", host); err == nil {
		t.Fatalf("record survived delete")
	}

	// The whole flow ran through the console: nothing here may have touched
	// a local registry.
	checkNoRegistry()
}
