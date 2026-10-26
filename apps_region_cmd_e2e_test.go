package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// newAppRegionE2E is a real console as newLabelsE2E builds it (HomeRegion
// ie, the ops account bab owning shop, a signed-in CLI), with the secrets
// key configured and both boxes publishing every eligibility fact and a
// fresh status snapshot: the create door can place an instance in uk with
// no region named, as on a production deployment.
func newAppRegionE2E(t *testing.T) *labelsE2E {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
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
	secrets, err := ecdh.P256().NewPrivateKey(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	fp := appconfig.KeyFingerprint(secrets.PublicKey())
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	regPath := filepath.Join(tmp, "registry.db")
	srv, err = console.NewServer(console.Config{
		Origin: ts.URL, Keymail: "http://keymail.invalid", Registry: regPath,
		Releases: rel, ReleasePub: pub, Key: priv, AppScheme: "http",
		AppsDomain: "oncarlos.test", HomeRegion: "ie",
		SecretsPub: base64.StdEncoding.EncodeToString(secrets.PublicKey().Bytes()),
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := cst.AddMember(console.OpsAccountID, labelsAddr, console.RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", labelsAddr, now); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, b := range []struct{ machine, placement, aws string }{{"ie-machine", "", "eu-west-1"}, {"uk-machine", "uk", "eu-west-2"}} {
		box := status.Label(b.machine)
		body, err := json.Marshal(map[string]any{
			"v": 1, "box": box, "box_id": box, "eip": "192.0.2.10", "region": b.aws, "placement": b.placement,
			"hibernation_configured": true, "serves_shared_pool": true, "accepts_inbound": true,
			"secrets_key_fp": fp, "hosts": map[string]any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rel.Put(ctx, edgesfile.Key(box), body, ""); err != nil {
			t.Fatal(err)
		}
		if err := status.WriteBox(ctx, rel, status.Box{Label: box, GeneratedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if !srv.LoadRegionNames(ctx) {
		t.Fatal("the console did not read its region names")
	}
	token, expiresAt := e2eDeviceLogin(t, ts.URL, cst, labelsAddr, "e2e@laptop")
	credFile, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	credFile.put(credential{Console: ts.URL, Address: labelsAddr, Token: token, ExpiresAt: expiresAt})
	if err := credFile.save(); err != nil {
		t.Fatal(err)
	}
	return &labelsE2E{rel: rel, cst: cst, srv: srv, regPath: regPath, buf: captureStdout(t)}
}

// carlos apps region through a real console: it shows the region, a change
// leaves the instance that already exists where it is, and the next
// instance created with no region starts in the new one.
func TestAppsRegionThroughTheConsole(t *testing.T) {
	e := newAppRegionE2E(t)
	ctx := context.Background()
	e.out(t, runInstancesEnable, "-app", "shop", "-account", "ops", "-channel", "beta")
	before := "home1." + labelsDomain
	e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", before)

	if got := e.out(t, runAppsRegion, "--app", "shop", "--account", "ops"); got != "shop's region is Dublin (IE). for apps not using a pool, new instances start there; pooled apps start new instances in the home region\n" {
		t.Fatalf("apps region:\n%q", got)
	}
	got := e.out(t, runAppsRegion, "--app", "shop", "--account", "ops", "--set", "uk")
	if !strings.HasSuffix(got, "shop's region changed from Dublin (IE) to London (UK). new instances start in London (UK). existing instances stay where they are.\n") {
		t.Fatalf("apps region --set:\n%q", got)
	}
	if got := e.out(t, runAppsRegion, "--app", "shop", "--account", "ops", "--set", "uk"); !strings.HasSuffix(got, "shop's region is already London (UK). nothing changed.\n") {
		t.Fatalf("apps region --set again:\n%q", got)
	}

	rec, err := provision.GetRecord(ctx, e.rel, release.OpsAccount, "shop", before)
	if err != nil || rec.Region != "" {
		t.Fatalf("the instance created before the change has region %q (%v), want the home still", rec.Region, err)
	}
	after := "new1." + labelsDomain
	if got := e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", after); !strings.Contains(got,
		"created instance "+after+" (channel beta, London (UK))") {
		t.Fatalf("instances create after the change:\n%s", got)
	}
	rec, err = provision.GetRecord(ctx, e.rel, release.OpsAccount, "shop", after)
	if err != nil || rec.Region != "uk" {
		t.Fatalf("the new instance has region %q (%v), want uk", rec.Region, err)
	}
	if apps := e.out(t, runAppsList, "--account", "ops"); !strings.Contains(apps, "London (UK)") {
		t.Fatalf("apps list after the change:\n%s", apps)
	}
}

// deploy --region after a change: naming the new region ships, naming the
// old one is refused before anything ships, as for any app. The app starts
// in uk and moves to the home, which needs no box evidence.
func TestDeployRegionAfterAppsRegionSet(t *testing.T) {
	for _, c := range []struct {
		asked string
		ships bool
	}{{"ie", true}, {"uk", false}} {
		t.Run(c.asked, func(t *testing.T) {
			e := regionE2EConsole(t, "uk")
			if out, err := e.run(t, "apps", "region", "--app", "titogo", "--account", "ops", "--console", e.url, "--set", "ie"); err != nil ||
				!strings.Contains(out, "titogo's region changed from uk to ie.") {
				t.Fatalf("apps region --set: %v\n%s", err, out)
			}
			e.writes.Store(0)
			out, err := e.deployAsking(t, c.asked)
			if c.ships {
				if strings.Contains(out, "already runs in") || e.releases(t) == 0 {
					t.Fatalf("deploy --region %s did not ship: %v\n%s", c.asked, err, out)
				}
				return
			}
			if err == nil || !strings.Contains(out, deployRegionMismatch("titogo", "ie")) || e.writes.Load() != 0 || e.releases(t) != 0 {
				t.Fatalf("deploy --region %s: err=%v writes=%d\n%s", c.asked, err, e.writes.Load(), out)
			}
		})
	}
}
