// `carlos instances backups` against a REAL console.Server, through its
// route gates: the backups door admits an operate credential, but the
// instance list it would pick the only instance from does not.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/backupswords"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// An operate credential: with --instance the door answers it; without,
// listing the instances is refused by the list route's role gate, and the
// verb says the approved line and asks the door nothing. A deploy
// credential, which may list, still picks the app's only instance.
func TestInstancesBackupsOperateNeedsInstance(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	tmp := t.TempDir()
	const host = "acme.go.tito.io"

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
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin:     ts.URL,
		Keymail:    "http://keymail.invalid",
		Registry:   filepath.Join(tmp, "registry.db"),
		Releases:   relStore,
		ReleasePub: pub,
		Key:        priv,
		AppScheme:  "http",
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
	yes := true
	rec, _ := json.Marshal(provision.Record{Host: host, App: "titogo", Account: release.OpsAccount, Hibernate: &yes})
	if _, err := relStore.Put(context.Background(), provision.RecordKey(release.OpsAccount, "titogo", host), rec, ""); err != nil {
		t.Fatal(err)
	}
	operate, err := cst.NewServicePrincipal(console.OpsAccountID, "ops-bot", "titogo", svcrole.Operate, addr, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	deploy, err := cst.NewServicePrincipalScoped(console.OpsAccountID, "pipeline", "titogo", svcrole.Deploy, []string{"edge"}, nil, addr, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"--console", ts.URL, "--account", release.OpsAccount, "--app", "titogo"}
	door := "/api/cli/apps/" + release.OpsAccount + "/titogo/instances/" + host + "/backups"
	run := func(token string, args ...string) (int, string, string) {
		t.Helper()
		t.Setenv("CARLOS_SERVICE_TOKEN", token)
		paths = nil
		var out, errb bytes.Buffer
		code := instancesBackups(context.Background(), append(append([]string(nil), base...), args...), &out, &errb)
		return code, out.String(), errb.String()
	}

	code, out, errOut := run(operate, "--instance", host)
	if code != 0 || !strings.HasPrefix(out, "Backups for "+host+"\n") {
		t.Fatalf("operate --instance: exit %d\n%s%s", code, out, errOut)
	}

	code, out, errOut = run(operate)
	if code != 1 || out != "" || errOut != backupswords.CLINeedInstance+"\n" {
		t.Fatalf("operate, no --instance: exit %d stdout %q stderr %q, want 1 and the approved line", code, out, errOut)
	}
	for _, p := range paths {
		if p == door {
			t.Fatalf("operate, no --instance: asked the door anyway: %v", paths)
		}
	}

	code, out, errOut = run(deploy)
	if code != 0 || !strings.HasPrefix(out, "Backups for "+host+"\n") || paths[len(paths)-1] != door {
		t.Fatalf("deploy, no --instance: exit %d paths %v\n%s%s", code, paths, out, errOut)
	}
}
