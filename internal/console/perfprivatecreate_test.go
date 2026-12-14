package console

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// A private-storage create on the write fixture (#1653): the store walk's
// name scan reads every store record in the deployment, so the tree it
// walks is part of the fixture. The tree is stable and holds no match: the
// accounts below, each with apps, each app with environment stores, none
// naming the bucket a create mints. The create's S3 requests are counted
// against the scan's own counts in its timing line (Step 0).
const (
	// perfPrivateCreateS3 is the first create's S3 requests (below), and
	// perfPrivateCreateOther those of them that are not the scan's.
	// 219 and 108 until edge image resize plan 1 Task 6: +1, the image key
	// state read under the app lock (spec §5).
	perfPrivateCreateS3    = 220
	perfPrivateCreateOther = 109
	perfPrivateAccounts    = 4
	perfPrivateApps        = 5
	perfPrivateEnvs        = 2
)

// perfPrivateTreeAccount is the tree's account i: valid account names are
// letters only.
func perfPrivateTreeAccount(i int) string { return "tree" + string(rune('a'+i)) }

// perfPrivateTree writes the tree straight into fx.rel, under the S3 fake,
// so none of it is counted.
func perfPrivateTree(t *testing.T, fx *consoleFixture) {
	t.Helper()
	ctx := context.Background()
	for a := 0; a < perfPrivateAccounts; a++ {
		acct := perfPrivateTreeAccount(a)
		for p := 0; p < perfPrivateApps; p++ {
			app := fmt.Sprintf("site%d", p)
			for e := 0; e < perfPrivateEnvs; e++ {
				env := fmt.Sprintf("e%d", e)
				rec := &objstore.Record{
					Declared: &objstore.Declared{EnvPrefix: "CARLOS_STORE", At: time.Now().UTC(), By: "op"},
					Grant: &objstore.GrantBlock{Backend: "mem", Bucket: "tree-" + acct + "-" + app + "-" + env,
						Source: objstore.GrantSourceOperator, At: time.Now().UTC(), By: "op"},
				}
				if _, err := objstore.PutIn(ctx, fx.rel, acct, app, env, rec, ""); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// scanLineRe reads the scan's counts out of a timing line.
var scanLineRe = regexp.MustCompile(`scan=([0-9.]+)(ms|s|µs|ns)\(pages (\d+)/(\d+)/(\d+), gets (\d+)/\d+/\d+, strict gets (\d+)/\d+/\d+, bad keys \d+, accounts (\d+), apps (\d+), stores (\d+), (\w+)\)`)

type perfScanCounts struct {
	took                                 time.Duration
	pages0, pages1, pages2, gets, strict int
	accounts, apps, stores               int
	result                               string
}

func (c perfScanCounts) requests() int { return c.pages0 + c.pages1 + c.pages2 + c.gets + c.strict }

func parseScanLine(t *testing.T, line string) perfScanCounts {
	t.Helper()
	m := scanLineRe.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("no scan counts in %s", line)
	}
	took, err := time.ParseDuration(m[1] + m[2])
	if err != nil {
		t.Fatal(err)
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	return perfScanCounts{took: took, pages0: n(3), pages1: n(4), pages2: n(5), gets: n(6), strict: n(7),
		accounts: n(8), apps: n(9), stores: n(10), result: m[11]}
}

// perfPrivateInstanceCreate is TestPerfWriteRoutesMeetTheBudget's private
// create, on w's fixture after the routes have run.
func perfPrivateInstanceCreate(t *testing.T, w perfWritesFx) {
	fx := w.fx
	pub, _, _ := sealedFor(t, "irrelevant")
	fx.srv.cfg.SecretsPub = pub
	fx.srv.cfg.StoreProvisioner = objstore.NewMemProvisioner("eu-west-1")
	fx.srv.cfg.StoreDeployment = objstore.Deployment{Backend: "mem", Region: "eu-west-1", BucketPrefix: "carlos-"}
	// The walk's seed applied for the account; approve that application.
	e, etag, err := objstore.GetEntitlement(context.Background(), fx.rel, fx.sqid)
	if err != nil || e == nil {
		t.Fatalf("the fixture's entitlement: %v, %v", e, err)
	}
	e.Decision = &objstore.Decision{Approved: true, By: "operator@keymail.dev", At: time.Now()}
	if _, err := objstore.PutEntitlement(context.Background(), fx.rel, fx.sqid, e, etag); err != nil {
		t.Fatal(err)
	}
	m, err := provision.GetManifest(context.Background(), fx.rel, release.OpsAccount, perfFlagshipApp)
	if err != nil {
		t.Fatal(err)
	}
	m.PrivateStorage = true
	enableInstances(t, fx, perfFlagshipApp, *m)
	perfPrivateTree(t, fx)
	lines := captureTimingLines(t)

	var creates, scans []time.Duration
	for n := 0; n < 4; n++ {
		w.lat.Enable(true)
		r := w.json(t, http.MethodPost, "/api/cli/apps/"+fx.sqid+"/"+perfFlagshipApp+"/instances",
			map[string]string{"host": fmt.Sprintf("p%d.shopfront.example.com", n), "region": "uk"})
		w.lat.Enable(false)
		if r.status != http.StatusCreated {
			t.Fatalf("private create #%d = %d, want 201:\n%s", n, r.status, r.body)
		}
		got := lines()
		if len(got) != n+1 {
			t.Fatalf("timing lines after create #%d = %d, want %d", n, len(got), n+1)
		}
		line := got[n]
		if !strings.Contains(line, " outcome=ok ") {
			t.Fatalf("create #%d: %s", n, line)
		}
		c := parseScanLine(t, line)
		if c.result != "none" {
			t.Fatalf("create #%d: the scan found %s on a tree with no match: %s", n, c.result, line)
		}
		// Loose store (no claims): §1.2's 1+A+2P+S, less the one read the
		// scan skips, the create's own store, which its listing names.
		if want := 1 + c.accounts + 2*c.apps + c.stores - 1; c.requests() != want {
			t.Errorf("create #%d: the scan counted %d requests, want 1+A+2P+S-1 = %d: %s", n, c.requests(), want, line)
		}
		perfCheckScanAgainstFake(t, n, c, r.reqs)
		// Pinned by Step 0 with the sequential scan (2026-12-02): 219 S3
		// requests on the first create, 111 of them the scan's, and one
		// more of each per create after it, for the store the one before
		// made. A-minimal reorders the scan's requests and must make the
		// same ones.
		if want := perfPrivateCreateS3 + n; len(r.reqs) != want {
			t.Errorf("create #%d: %d S3 requests, want %d", n, len(r.reqs), want)
		}
		if n > 0 {
			creates = append(creates, r.afterBody)
			scans = append(scans, c.took)
		}
	}
	slices.Sort(creates)
	slices.Sort(scans)
	create, scan := creates[len(creates)/2], scans[len(scans)/2]
	t.Logf("private instance create: median %s ms after the body, its scan's median %s ms", ms(create), ms(scan))
	// The scan's requests laid end to end take at least as many S3
	// delays as there are of them: Step 0 measured the sequential scan at
	// a 2,966 ms median of its 112 to 114 requests at 25 ms each, and the
	// create at 4,743 ms. Concurrent, its longest chain is a few requests
	// (A-minimal, design §3), so a quarter of the sequential floor is
	// already far over what it should take.
	floor := time.Duration(perfPrivateCreateS3-perfPrivateCreateOther) * w.lat.S3Delay
	if scan > floor/4 {
		if perfEnforce() {
			t.Errorf("private create: the scan's median is %s ms, over a quarter of its requests one after another (%s ms)", ms(scan), ms(floor))
		} else {
			t.Logf("(not enforced locally) private create: the scan's median is %s ms, over a quarter of its requests one after another (%s ms)", ms(scan), ms(floor))
		}
	}
}

// perfCheckScanAgainstFake holds the scan's counts to what the S3 fake
// answered under the prefixes only the scan reads: the apps/ listing, each
// account's listing, and the tree's accounts, which nothing else in a
// create touches.
func perfCheckScanAgainstFake(t *testing.T, n int, c perfScanCounts, reqs []s3Req) {
	t.Helper()
	acctListing := regexp.MustCompile(`^apps/[a-z]+/$`)
	var root, accts, treeLists, treeGets int
	for _, q := range reqs {
		switch {
		case q.Key == "" && q.Prefix == "apps/":
			root++
		case q.Key == "" && acctListing.MatchString(q.Prefix):
			accts++
		case q.Key == "" && strings.HasPrefix(q.Prefix, "apps/tree"):
			treeLists++
		case q.Method == http.MethodGet && strings.HasPrefix(q.Key, "apps/tree"):
			treeGets++
		}
	}
	if root != c.pages0 || accts != c.pages1 {
		t.Errorf("create #%d: the fake answered %d apps/ and %d account listings, the scan counted %d and %d", n, root, accts, c.pages0, c.pages1)
	}
	if want := perfPrivateAccounts * perfPrivateApps; treeLists != want {
		t.Errorf("create #%d: the fake answered %d store listings under the tree, want one per app, %d", n, treeLists, want)
	}
	if want := perfPrivateAccounts * perfPrivateApps * (1 + perfPrivateEnvs); treeGets != want {
		t.Errorf("create #%d: the fake answered %d record reads under the tree, want each app's own and its environments', %d", n, treeGets, want)
	}
}
