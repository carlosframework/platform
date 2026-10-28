// End-to-end acceptance for rootfs apps Plan 4 Task 6: `carlos instances
// create` says a rootfs instance is always on, and `carlos instances list`
// shows its RUNTIME and WORKERS, through a real console with `carlos auth
// login` alone. TestE2EInstancesThroughConsole's shape, but a rootfs create
// needs a fleet in the registry, so this test registers its box there and
// does not guard against registry use [pf 4.23].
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
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func TestE2ERootfsInstanceThroughConsole(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)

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

	regPath := filepath.Join(tmp, "registry.db")
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin:     ts.URL,
		Keymail:    "http://keymail.invalid", // never dialled: see e2eDeviceLogin
		Registry:   regPath,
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
	token, expiresAt := e2eDeviceLogin(t, ts.URL, cst, addr, "e2e@laptop")
	credFile, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	credFile.put(credential{Console: ts.URL, Address: addr, Token: token, ExpiresAt: expiresAt})
	if err := credFile.save(); err != nil {
		t.Fatal(err)
	}
	buf := captureStdout(t)

	// --- fleet home through the console, and its box in the registry ------
	runFleetsCreate([]string{"-bucket", "home-fleet-data", "-account", "ops", "home"})
	if want := "created fleet home"; !strings.Contains(buf.String(), want) {
		t.Fatalf("fleets create stdout = %q, want %q", buf.String(), want)
	}
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: "pi-1",
		TokenHash: strings.Repeat("a", 64), Status: "active", AddedAt: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}

	// --- shop, placed on home at create, with instances on edge -----------
	buf.Reset()
	runAppsCreate([]string{"-app", "shop", "-place", "fleet/home", "-account", "ops"})
	if want := "placed on fleet/home"; !strings.Contains(buf.String(), want) {
		t.Fatalf("apps create stdout = %q, want %q", buf.String(), want)
	}
	buf.Reset()
	runInstancesEnable([]string{"-app", "shop", "-account", "ops", "-channel", "edge"})
	const domain = "bab.oncarlos.test"
	if want := "enabled instances for shop under " + domain; !strings.Contains(buf.String(), want) {
		t.Fatalf("enable stdout = %q, want %q", buf.String(), want)
	}

	// --- a rootfs release r1, always on, promoted onto edge ----------------
	m := release.Manifest{
		Schema: 1, App: "shop", Version: "r1", Kind: release.KindRootfs, BuiltAt: "2026-10-24T10:00:00Z",
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}},
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/rails/bin/web"}}},
	}
	if err := release.Ship(context.Background(), relStore, release.OpsAccount, m,
		map[string][]byte{release.RootfsArtifactKey: []byte("hsqsr1")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(context.Background(), relStore, priv, release.OpsAccount, "shop", "edge", "r1"); err != nil {
		t.Fatal(err)
	}

	// --- one heartbeat from pi-1: ready, on the floor, and reporting the
	// host about to be created with one running worker -----------------------
	host := "shop." + domain
	box := status.Box{GeneratedAt: time.Now(), Label: "pi-1",
		Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: true,
			Release: "v" + release.RootfsLifecycleFloor.String(),
			Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
				host: {Account: release.OpsAccount, App: "shop", Installed: "r1", Serving: "r1", Awake: true,
					Workers: []status.WorkerState{{Name: "worker", State: "running"}}},
			}}}}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(relStore, "fleets/home/"), box); err != nil {
		t.Fatal(err)
	}

	// --- create: the rootfs line (RFS-4-C18) -------------------------------
	buf.Reset()
	runInstancesCreate([]string{"-app", "shop", "-account", "ops", "-host", host})
	out := buf.String()
	if !strings.Contains(out, "created instance "+host) {
		t.Fatalf("create stdout = %q, want created instance %s", out, host)
	}
	if want := "  rootfs, always on. it starts as soon as its box picks it up, and does not wait for a request\n"; !strings.Contains(out, want) {
		t.Fatalf("create stdout = %q, want the line %q", out, want)
	}
	rec, err := provision.GetRecord(context.Background(), relStore, release.OpsAccount, "shop", host)
	if err != nil {
		t.Fatalf("record after create: %v", err)
	}
	if rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || *rec.Hibernate || rec.Region != "fleet/home" {
		t.Fatalf("record = %+v, want rootfs-v1, always on, on fleet/home", rec)
	}

	// --- list: RUNTIME rootfs, WORKERS 1/1 ---------------------------------
	buf.Reset()
	runInstancesList([]string{"-app", "shop", "-account", "ops"})
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	head := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "HOST ") {
			head = i
			break
		}
	}
	if head < 0 {
		t.Fatalf("list stdout = %q, want the table", buf.String())
	}
	from, to := strings.Index(lines[head], "RUNTIME"), strings.Index(lines[head], "WORKERS")
	if from < 0 || to < from {
		t.Fatalf("list heading = %q, want RUNTIME then WORKERS", lines[head])
	}
	found := false
	for _, l := range lines[head+1:] {
		if !strings.HasPrefix(l, host+" ") {
			continue
		}
		found = true
		if got := strings.TrimSpace(l[from:to]); got != "rootfs" {
			t.Errorf("RUNTIME = %q, want rootfs\n%s", got, buf.String())
		}
		if got := strings.TrimSpace(l[to:]); got != "1/1" {
			t.Errorf("WORKERS = %q, want 1/1\n%s", got, buf.String())
		}
	}
	if !found {
		t.Fatalf("list stdout = %q, want a row for %s", buf.String(), host)
	}
}
