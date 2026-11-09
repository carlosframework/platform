package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// labelsE2E is a real console (HomeRegion ie, apps domain oncarlos.test,
// the ops account bab owning app shop) over a DirStore holding two boxes'
// edges files, its region name map read, and a signed-in CLI.
type labelsE2E struct {
	rel     *release.DirStore
	cst     *console.Store
	srv     *console.Server
	regPath string
	buf     *bytes.Buffer
}

const (
	labelsAddr   = "paul@keymail.dev"
	labelsDomain = "bab.oncarlos.test"
)

var (
	labelsHomeBox = status.Label("ie-machine")
	labelsUKBox   = status.Label("uk-machine")
)

func newLabelsE2E(t *testing.T) *labelsE2E {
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
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	if err := cst.SetOperator(labelsAddr, true); err != nil {
		t.Fatal(err)
	}
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	regPath := filepath.Join(tmp, "registry.db")
	srv, err = console.NewServer(console.Config{
		Origin: ts.URL, Keymail: "http://keymail.invalid", Registry: regPath,
		Releases: rel, ReleasePub: pub, Key: priv, AppScheme: "http",
		AppsDomain: "oncarlos.test", HomeRegion: "ie",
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
	// The boxes as they publish themselves: the home box (placement "") in
	// eu-west-1, and a uk box in eu-west-2, each with a dial address.
	for _, f := range []struct{ box, placement, aws string }{
		{labelsHomeBox, "", "eu-west-1"}, {labelsUKBox, "uk", "eu-west-2"},
	} {
		body := fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.10","region":%q,"placement":%q,"hosts":{}}`, f.box, f.aws, f.placement)
		if _, err := rel.Put(context.Background(), edgesfile.Key(f.box), []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	if !srv.LoadRegionNames(context.Background()) {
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

// out runs one CLI verb in process and returns what it printed.
func (e *labelsE2E) out(t *testing.T, fn func([]string), args ...string) string {
	t.Helper()
	e.buf.Reset()
	fn(args)
	return e.buf.String()
}

// TestRegionLabelsCreateLinesThroughTheConsole: surfaces 17 and 18, and
// labels 9: carlos apps create against a switch-off console prints RC-8.
func TestRegionLabelsCreateLinesThroughTheConsole(t *testing.T) {
	e := newLabelsE2E(t)
	e.out(t, runInstancesEnable, "-app", "shop", "-account", "ops", "-channel", "beta")
	if got := e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", "uk1."+labelsDomain, "-region", "uk"); !strings.Contains(got,
		"created instance uk1."+labelsDomain+" (channel beta, London (UK))") {
		t.Fatalf("instances create:\n%s", got)
	}
	if got := e.out(t, runAppsCreate, "-app", "cart", "-account", "ops"); !strings.Contains(got,
		"Region: Dublin (IE), the platform default.\n") {
		t.Fatalf("apps create on a switch-off console:\n%s", got)
	}
}

func TestRegionLabelsListingsThroughTheConsole(t *testing.T) {
	e := newLabelsE2E(t)
	e.out(t, runInstancesEnable, "-app", "shop", "-account", "ops", "-channel", "beta")
	e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", "uk1."+labelsDomain, "-region", "uk")
	e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", "home1."+labelsDomain)

	list := e.out(t, runInstancesList, "-app", "shop", "-account", "ops")
	for _, want := range []string{"London (UK)", "Dublin (IE)"} {
		if !strings.Contains(list, want) {
			t.Fatalf("instances list lacks %q:\n%s", want, list)
		}
	}
	apps := e.out(t, runAppsList, "--account", "ops")
	if !strings.Contains(apps, "Dublin (IE)") {
		t.Fatalf("apps list:\n%s", apps)
	}

	// A route on the console's box, in uk.
	reg, err := registry.Open(e.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "www.shop.example.com", Kind: "instance", App: "shop",
		Account: release.OpsAccount, Region: "uk"}); err != nil {
		t.Fatal(err)
	}
	routes := e.out(t, runRoutes, "-app", "shop", "-account", "ops")
	if !strings.Contains(routes, "REGION") || !strings.Contains(routes, "London (UK)") {
		t.Fatalf("routes:\n%s", routes)
	}
}

func TestRegionLabelsStatusThroughTheConsole(t *testing.T) {
	e := newLabelsE2E(t)
	e.out(t, runInstancesEnable, "-app", "shop", "-account", "ops", "-channel", "beta")
	host := "uk1." + labelsDomain
	e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", host, "-region", "uk")
	ctx := context.Background()
	// The uk box's metrics chunk and its status snapshot with a layout
	// report, as its agent writes them.
	at := time.Now().UTC()
	if err := metrics.WriteRaw(ctx, e.rel, metrics.RawChunk{V: 1, Box: labelsUKBox, Hour: metrics.HourOf(at),
		Samples: []metrics.Sample{{At: at, Units: map[string]metrics.UnitSample{"carlos-exec@" + host: {}}}}}); err != nil {
		t.Fatal(err)
	}
	b := status.CollectBox(nil, status.Probes{MachineID: "uk-machine", Region: "uk", Layout: &status.LayoutReport{
		Mode: "flat", Rows: map[string]status.RowLayout{host: {Layout: "flat"}}}}, time.Now())
	if err := status.WriteBox(ctx, e.rel, b); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := statusInstances(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	// No reconcile ran, so the unit matches no route and reads as the
	// box's own: its REGION cell is the box's all the same.
	if !strings.Contains(out.String(), "REGION") || !strings.Contains(out.String(), "London (UK)") {
		t.Fatalf("status --instances:\n%s", out.String())
	}
	out.Reset()
	if err := statusLayout(&out, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "BOX  REGION  HOST  LAYOUT  INSTANCE-SANDBOX  SIZE  EGRESS  REASON") || !strings.Contains(out.String(), labelsUKBox+"  London (UK)  "+host) {
		t.Fatalf("status --layout:\n%s", out.String())
	}
}
