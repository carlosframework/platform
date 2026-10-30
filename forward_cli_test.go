package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// A forward row is the hub's forward phase's (fleet public routes spec §4.2):
// `carlos add`, `carlos route` (-host with any axis, and an --app batch that
// holds one) and `carlos remove` over a forward host print FPR-C01, exit 1
// and change nothing, the batch's ordinary rows included. The forward check
// comes first, before route's record-owned channel rail. add, route -tunnel
// and remove succeed on an ordinary host, so the refusal is the forward
// row's, not the fixture's. (route -channel on an ordinary host needs a
// release key to compare channels, so its control is a batch that stops at
// that check instead.)
func TestForwardHostRefusedByTheCLI(t *testing.T) {
	bin := buildCarlos(t)
	regPath := filepath.Join(t.TempDir(), "registry.db")
	scratch := t.TempDir()
	var runEnv []string
	run := func(args ...string) (string, int) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		// carlosTestEnv inherits the operator's shell; the deployment
		// variables are cleared first, and runEnv (the regional case's
		// store) is set after them.
		cmd.Env = carlosTestEnv(t, append([]string{
			"CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "CARLOS_RELEASE_PUBKEY=",
		}, runEnv...)...)
		// pick() walks cwd ancestors for .carlos/config, so the subprocess must not run from the real checkout.
		cmd.Dir = scratch
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return string(out), 0
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		}
		t.Fatalf("carlos %v: %v", args, err)
		return "", 0
	}

	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	const host = "shop.example.com"
	if err := reg.PutForward(registry.Route{Host: host, Kind: registry.KindForward, Slug: "shop", App: "shop",
		Account: "bah", Region: registry.PlacementTarget("home"), Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	before, err := reg.Get(host)
	if err != nil || before == nil || !before.InertForward() {
		t.Fatalf("fixture: %+v, %v", before, err)
	}

	// The verbs that reach a registry write.
	verbs := func(h string) [][]string {
		return [][]string{
			{"add", "-registry", regPath, "-app", "shop", h},
			{"route", "-registry", regPath, "-host", h, "-tunnel", "t1"},
			{"remove", "-registry", regPath, h},
		}
	}

	// Positive control: an ordinary host goes through all three.
	const other = "blog.example.com"
	for _, args := range verbs(other) {
		if out, code := run(args...); code != 0 {
			t.Fatalf("carlos %v on an ordinary host: exit %d\n%s", args, code, out)
		}
		if args[0] == "route" {
			if rt, err := reg.Get(other); err != nil || rt == nil || rt.Tunnel != "t1" {
				t.Fatalf("after carlos route on an ordinary host: %+v, %v", rt, err)
			}
		}
	}

	want := fleetRoutesC01(t, host, "shop", "home")

	// The --app batch: an ordinary row of app shop rides with the forward
	// one, and an app with no forward row (blog) shows the batch path runs
	// and does not answer C01 (it stops at the channel check, which needs a
	// release key here).
	const sibling, blog = "shop-b.example.com", "blog-b.example.com"
	for _, h := range [][]string{{sibling, "shop"}, {blog, "blog"}} {
		if out, code := run("add", "-registry", regPath, "-app", h[1], h[0]); code != 0 {
			t.Fatalf("add %s: exit %d\n%s", h[0], code, out)
		}
	}
	siblingBefore, err := reg.Get(sibling)
	if err != nil || siblingBefore == nil {
		t.Fatalf("sibling: %+v, %v", siblingBefore, err)
	}
	if out, code := run("route", "-registry", regPath, "-app", "blog", "-account", "all", "-channel", "x"); code != 1 || strings.Contains(out, "is app") {
		t.Fatalf("batch of app blog: exit %d, want 1 at the channel check, not C01\n%s", code, out)
	}

	// A platform-minted row of app shop: the batch's collection would print
	// a "skipped" diagnostic for it, and must not before C01.
	if err := reg.Upsert(registry.Route{Host: "shop.bah.apps.example.com", Kind: "instance", App: "shop",
		Account: "bah", Platform: true, Socket: "/run/carlos/shop-b.example.com.sock"}); err != nil {
		t.Fatal(err)
	}

	// C01 takes precedence on a forward target: each invocation below also
	// carries an input another check would refuse in its own words (named
	// beside it), and C01 must come first, with that other refusal absent.
	r := func(a ...string) []string { return append([]string{a[0], "-registry", regPath}, a[1:]...) }
	cases := []struct {
		args  []string
		other string // the other check's words, which must not appear
	}{
		{verbs(host)[0], ""},
		{verbs(host)[1], ""},
		{verbs(host)[2], ""},
		{r("route", "-host", host, "-channel", "x"), "provisioned route"},
		{r("route", "-app", "shop", "-account", "all", "-channel", "x"), "skipped"},
		{r("add", "-app", "shop", "-unit", "shop.service", "-socket", "/run/shop.sock", host), "needs --addr"},
		{r("add", "-app", "shop", "-backing", "bogus", host), "want \"\""},
		{r("add", "-app", "shop", "-kind", "sidecar", host), "does not mint sidecars"},
		{r("route", "-host", host, "-channel", "Not A Channel"), "is not a valid channel"},
		{r("route", "-host", host, "-environment", "default"), "--environment default is refused"},
		{r("route", "-host", host, "-grant", "doc-engine", "-revoke", "doc-engine"), "mutually exclusive"},
		{r("route", "-app", "shop", "-account", "all", "-channel", "Not A Channel"), "is not a valid channel"},
	}
	for _, c := range cases {
		args := c.args
		out, code := run(args...)
		if c.other != "" && strings.Contains(out, c.other) {
			t.Errorf("carlos %v over a forward row: another check (%q) answered before FPR-C01:\n%s", args, c.other, out)
		}
		if strings.Contains(out, "skipped") {
			t.Errorf("carlos %v over a forward row printed a skip diagnostic before FPR-C01:\n%s", args, out)
		}
		if code != 1 {
			t.Errorf("carlos %v over a forward row: exit %d, want 1\n%s", args, code, out)
		}
		if !strings.Contains(out, want) {
			t.Errorf("carlos %v over a forward row: output does not carry FPR-C01 %q:\n%s", args, want, out)
		}
		after, err := reg.Get(host)
		if err != nil || after == nil || *after != *before {
			t.Fatalf("carlos %v changed the forward row:\n before %+v\n after  %+v (%v)", args, before, after, err)
		}
		if got, err := reg.Get(sibling); err != nil || got == nil || *got != *siblingBefore {
			t.Fatalf("carlos %v changed the batch's ordinary row: %+v, %v", args, got, err)
		}
	}

	// The regional-domain check reads a stored claim; C01 comes before it.
	storeDir := t.TempDir()
	_, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := domains.SetClaimPlacements(context.Background(), release.NewDirStore(storeDir), domains.Claim{
		Schema: 2, Host: host, Account: "bah", App: "shop", Route: "shop-ie.example.net",
		CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
		Placements: []domains.Placement{{Region: "", Host: "shop-ie.example.net"}, {Region: "uk", Host: "shop-uk.example.net"}},
	}, nil, ""); err != nil {
		t.Fatal(err)
	}
	runEnv = []string{"CARLOS_DEPLOYMENT_DIR=" + storeDir, "CARLOS_RELEASE_PUBKEY=" + pubB64}
	// Control: an ordinary host under a claim of its own meets the regional
	// refusal, so the store is read.
	if out, code := run("add", "-registry", regPath, "-app", "shop", "shop-c.example.com"); code != 0 || strings.Contains(out, "regional") {
		t.Fatalf("control add without a claim: exit %d\n%s", code, out)
	}
	if _, err := domains.SetClaimPlacements(context.Background(), release.NewDirStore(storeDir), domains.Claim{
		Schema: 2, Host: "shop-d.example.com", Account: "bah", App: "shop", Route: "shop-ie.example.net",
		CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
		Placements: []domains.Placement{{Region: "", Host: "shop-ie.example.net"}, {Region: "uk", Host: "shop-uk.example.net"}},
	}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if out, _ := run("add", "-registry", regPath, "-app", "shop", "shop-d.example.com"); !strings.Contains(out, "belongs to a regional domain") {
		t.Fatalf("control: the regional check did not answer for a claimed ordinary host:\n%s", out)
	}
	out, code := run("add", "-registry", regPath, "-app", "shop", host)
	if code != 1 || !strings.Contains(out, want) || strings.Contains(out, "regional") {
		t.Errorf("carlos add over a forward row under a regional claim: exit %d, want 1 with FPR-C01 and no regional refusal:\n%s", code, out)
	}
	if after, err := reg.Get(host); err != nil || after == nil || *after != *before {
		t.Fatalf("the regional case changed the forward row: %+v, %v", after, err)
	}
}

// fleetRoutesC01 is FPR-C01 as the deck approved it, filled.
func fleetRoutesC01(t *testing.T, host, app, fleet string) string {
	t.Helper()
	for _, row := range mustParseFleetRoutesRecord(t) {
		if row.ID == "FPR-C01" {
			return fmt.Sprintf(fleetRoutesAppliedText(row.Text), host, app, fleet)
		}
	}
	t.Fatal("the deck has no FPR-C01")
	return ""
}
