package provision

// Linked deployments slice 1, Task 2 (spec §6.2): a forward row placed on a
// link ("link/<id>") is the serving console's, written through the link's
// own doors. The instance pass's forward phase never retires one, on the hub
// or off it, never mints over one, and the instance pass never writes over
// one. registry.DeleteForward refusing link rows is the backstop; these
// tests pin the pass's own judgement (the retirement list, the dry-run
// line) as well as the row.

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

const fwdLinkID = "0123456789ab"

// linkRowSetup gives reg an active channel for fwdLinkID owned by acct and
// a link-placed forward row for app at host, and returns the stored row.
func linkRowSetup(t *testing.T, reg *registry.Registry, acct, app, host string) registry.Route {
	t.Helper()
	if _, err := reg.PutLinkChannel(registry.LinkChannel{LinkID: fwdLinkID, Account: acct,
		TokenHash: strings.Repeat("a", 64), Status: "active", Generation: 1}); err != nil {
		t.Fatal(err)
	}
	rt := registry.Route{Host: host, Kind: registry.KindForward, Slug: app, App: app, Account: acct,
		Region: registry.LinkPlacementPrefix + fwdLinkID, Channel: "production"}
	if err := reg.PutForward(rt); err != nil {
		t.Fatalf("PutForward(link row): %v", err)
	}
	return *getRow(t, reg, host)
}

// wantLinkRowUnchanged fails unless host's row is still exactly before.
func wantLinkRowUnchanged(t *testing.T, reg *registry.Registry, before registry.Route, why string) {
	t.Helper()
	got := getRow(t, reg, before.Host)
	if got == nil {
		t.Fatalf("%s: the link row at %s is gone", why, before.Host)
	}
	if *got != before {
		t.Fatalf("%s: the link row changed:\nbefore %+v\nafter  %+v", why, before, *got)
	}
}

// wantNoLinkRetirement checks step 5's list over every row of reg leaves the
// link host out, whatever the view holds.
func wantNoLinkRetirement(t *testing.T, reg *registry.Registry, linkHost string, hub bool, owners map[string]string) {
	t.Helper()
	rows, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	v := forwardView{fleet: map[string]Record{}, disputed: map[string]bool{},
		trashFor: func(string, string) trashState { return trashState{} }}
	if why, listed := v.retirements(rows, hub, owners)[linkHost]; listed {
		t.Errorf("hub %v: step 5 lists the link row %s for retirement (%s)", hub, linkHost, why)
	}
}

// TestHubReconcileKeepsLinkRows: on the hub, a whole pass keeps a link row
// that no record names, while a fleet row whose record is gone is retired
// and a fleet record's row is minted. A fleet record naming the link host
// mints nothing over it and reports the host held.
func TestHubReconcileKeepsLinkRows(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	shop := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	mustCreate(t, s, shop)
	reg := regWith(t)
	link := linkRowSetup(t, reg, bah, "blog", "blog.example.com")
	gone := forwardRowFor(fwdRecord(bah, "x", "gone.example.com", "fleet/home"))
	if err := reg.PutForward(gone); err != nil {
		t.Fatal(err)
	}
	owners := map[string]string{"home": bah}
	cfg := hubCfg(owners)

	wantNoLinkRetirement(t, reg, link.Host, true, owners)

	dry := cfg
	dry.DryRun = true
	logs := fwdLog(t)
	mustPass(t, s, reg, dry)
	out := logs.take()
	if strings.Contains(out, "would retire forward row "+link.Host) {
		t.Errorf("dry run: the pass would retire the link row:\n%s", out)
	}
	if !strings.Contains(out, "would retire forward row "+gone.Host) {
		t.Errorf("dry run: the gone fleet row is not judged (positive control):\n%s", out)
	}

	mustPass(t, s, reg, cfg)
	out = logs.take()
	wantLinkRowUnchanged(t, reg, link, "a whole hub pass")
	wantNoRow(t, reg, gone.Host, "a fleet row whose record is gone")
	wantForward(t, reg, shop)
	if strings.Contains(out, link.Host) {
		t.Errorf("the pass acted on the link row:\n%s", out)
	}

	t.Run("a fleet record names the link host", func(t *testing.T) {
		mustCreate(t, s, fwdRecord(bah, "blog", link.Host, "fleet/home"))
		for pass := 1; pass <= 2; pass++ {
			mustPass(t, s, reg, cfg)
			out := logs.take()
			wantLinkRowUnchanged(t, reg, link, "a fleet record names the link host")
			line := "provision: forward " + link.Host + ": not minted: another row holds the host (the forward row of link " + fwdLinkID
			if n := strings.Count(out, line); n != 1 {
				t.Errorf("pass %d: %q logged %d times, want once; log:\n%s", pass, line, n, out)
			}
		}
	})
}

// TestNonHubReconcileKeepsLinkRows: off the hub every forward row is retired
// on a whole pass, except a link's. An in-scope record naming the link host
// is not applied, and the log does not promise a retirement that never
// comes.
func TestNonHubReconcileKeepsLinkRows(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	reg := regWith(t)
	link := linkRowSetup(t, reg, bah, "blog", "blog.example.com")
	gone := forwardRowFor(fwdRecord(bah, "x", "gone.example.com", "fleet/home"))
	if err := reg.PutForward(gone); err != nil {
		t.Fatal(err)
	}
	cfg := ReconcileConfig{Region: "uk", DataDir: "/data"}

	wantNoLinkRetirement(t, reg, link.Host, false, nil)

	dry := cfg
	dry.DryRun = true
	logs := fwdLog(t)
	mustPass(t, s, reg, dry)
	out := logs.take()
	if strings.Contains(out, "would retire forward row "+link.Host) {
		t.Errorf("dry run: the pass would retire the link row:\n%s", out)
	}
	if !strings.Contains(out, "would retire forward row "+gone.Host) {
		t.Errorf("dry run: the fleet row is not judged (positive control):\n%s", out)
	}

	mustPass(t, s, reg, cfg)
	logs.take()
	wantLinkRowUnchanged(t, reg, link, "a whole pass off the hub")
	wantNoRow(t, reg, gone.Host, "a fleet forward row off the hub")

	t.Run("an in-scope record names the link host", func(t *testing.T) {
		mustCreate(t, s, fwdRecord(bah, "blog", link.Host, "uk"))
		for pass := 1; pass <= 2; pass++ {
			mustPass(t, s, reg, cfg)
			out := logs.take()
			wantLinkRowUnchanged(t, reg, link, "an in-scope record names the link host")
			want := "provision: " + link.Host + ": link " + fwdLinkID + "'s forward row holds the host"
			if !strings.Contains(out, want) {
				t.Errorf("pass %d: %q not logged; log:\n%s", pass, want, out)
			}
			if strings.Contains(out, "the forward phase retires it") {
				t.Errorf("pass %d: the log promises a retirement of a link row:\n%s", pass, out)
			}
		}
	})
}
