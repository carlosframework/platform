package objstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/release"
)

// #1653 Step 0: a private-storage create's timing. These pin what the
// trace says and that it says nothing it must not.

func TestTraceIsSafeWithNoTrace(t *testing.T) {
	t.Parallel()
	var tr *Trace
	tr.Step("x")()
	tr.Pages(3)
	tr.Fail("walk", errors.New("boom"))
	tr.Done()
	tr.Arm("a/b/c", nil)
	if tr.Line(time.Now()) != "" || tr.Outcome() != "" || tr.Label() != "" {
		t.Fatal("a nil trace said something")
	}
	if TraceFrom(context.Background()) != nil {
		t.Fatal("a context with no trace carries one")
	}
}

func TestTraceOutcome(t *testing.T) {
	t.Parallel()
	tr := NewTrace(time.Now())
	if got := tr.Outcome(); got != "stopped" {
		t.Fatalf("outcome before the end = %q, want stopped", got)
	}
	tr.Done()
	if got := tr.Outcome(); got != "ok" {
		t.Fatalf("outcome at the end = %q, want ok", got)
	}
	tr.Fail("walk", fmt.Errorf("objstore: arn:aws:iam::1234:user/x: %w", ErrStoreNameTaken))
	tr.Fail("record", release.ErrCASConflict)
	if got := tr.Outcome(); got != "walk:name-taken" {
		t.Fatalf("outcome = %q, want the first failure's class, walk:name-taken", got)
	}
	if line := tr.Line(time.Now()); strings.Contains(line, "arn:") || strings.Contains(line, "1234") {
		t.Fatalf("the line carries the error's text: %s", line)
	}
}

func TestTraceStepsAddUpInOrder(t *testing.T) {
	t.Parallel()
	tr := NewTrace(time.Now())
	var spans []string
	tr.Arm("bab/shop/eu", func(name string) func() {
		spans = append(spans, "start "+name)
		return func() { spans = append(spans, "end "+name) }
	})
	end := tr.Step("ceiling")
	tr.Pages(2)
	end()
	end() // a second end changes nothing
	for i := 0; i < 2; i++ {
		tr.Step("iam.listkeys")()
	}
	tr.Pages(5) // no step open: dropped
	line := tr.Line(time.Now())
	for _, want := range []string{"outcome=stopped", " ceiling=", "(pages 2)", " iam.listkeys=", "(2 calls)"} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q lacks %q", line, want)
		}
	}
	if strings.Index(line, "ceiling=") > strings.Index(line, "iam.listkeys=") {
		t.Errorf("steps out of order: %s", line)
	}
	if got := strings.Join(spans, ","); got != "start ceiling,end ceiling,start iam.listkeys,end iam.listkeys,start iam.listkeys,end iam.listkeys" {
		t.Errorf("spans = %s", got)
	}
}

// A first grant with a trace on its context names every step of the walk,
// in the walk's order, and names no bucket, IAM user or key id.
func TestGrantTraceNamesEveryWalkStep(t *testing.T) {
	t.Parallel()
	dir := newTreeDir(t)
	writeScanTree(t, dir, 2, 2, 1)
	p := NewMemProvisioner("eu-west-1")
	declareIn(t, dir, "bab", "shop", "eu", "SHOP_S3")
	putVersioning(t, dir, "bab", "shop", "eu")

	tr := NewTrace(time.Now())
	ctx := WithTrace(context.Background(), tr)
	_, pub := testSealKeypair(t)
	got, err := GrantInFor(ctx, dir, p, testDeployment(), storeTestSealer(pub, "bab", "shop"),
		"bab", "shop", "eu", "op", GrantSourceAccountApproval, "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	tr.Done()
	line := tr.Line(time.Now())
	order := []string{"walkread", "colliders", "scan", "claims", "grantblock", "user", "health", "bucket", "versioning", "reap", "mint", "deliver", "provisioned"}
	at := -1
	for _, name := range order {
		i := strings.Index(line, " "+name+"=")
		if i < 0 {
			t.Fatalf("line lacks %s: %s", name, line)
		}
		if i < at {
			t.Errorf("%s out of the walk's order: %s", name, line)
		}
		at = i
	}
	for _, secret := range []string{got.Provisioned.Bucket, got.Provisioned.IAMUser, got.Provisioned.KeyID, got.Provisioned.UserARN} {
		if strings.Contains(line, secret) {
			t.Errorf("line names %q: %s", secret, line)
		}
	}
	if c := tr.Scan(); c.Result != "none" || c.Accounts != 3 || c.Apps != 5 {
		t.Errorf("scan counts = %+v, want no match over 3 accounts and 5 apps", c)
	}
}

// putVersioning asks for versioning on a declared store, as the console's
// declaration does for a manifest that wants it.
func putVersioning(t *testing.T, s release.Store, acct, app, env string) {
	t.Helper()
	ctx := context.Background()
	rec, etag, err := GetIn(ctx, s, acct, app, env)
	if err != nil {
		t.Fatal(err)
	}
	rec.Versioning = &Versioning{Enabled: true, KeepDays: DefaultKeepDays, At: time.Now().UTC(), By: "op"}
	if _, err := PutIn(ctx, s, acct, app, env, rec, etag); err != nil {
		t.Fatal(err)
	}
}

// The scan's counts are the requests it made: list pages by level, its own
// record reads, and on a strict store the validation reads, on a tree whose
// every listing is one page. The totals are §1.2's 1+A+2P+S and 1+A+2P+2S.
func TestScanCountsAreItsRequests(t *testing.T) {
	t.Parallel()
	for _, strict := range []bool{false, true} {
		t.Run(fmt.Sprintf("strict=%v", strict), func(t *testing.T) {
			t.Parallel()
			dir := newTreeDir(t)
			tree := writeScanTree(t, dir, 3, 4, 2)
			probe := newScanProbe(dir)
			var s release.Store = probe
			if strict {
				s = strictProbe{probe}
			}
			tr := NewTrace(time.Now())
			// A store the tree does not hold, so no read is skipped as the
			// grant's own.
			taken, err := storeNamingBucket(WithTrace(context.Background(), tr), s, "b-none", "zzz", "shop", "eu")
			if err != nil || taken {
				t.Fatalf("scan = %v, %v, want not taken", taken, err)
			}
			c := tr.Scan()
			A, P, S := tree.Accounts, tree.Apps, tree.Envs
			want := ScanCounts{Pages: [3]int{1, A, P}, Gets: P + S, Found: tree.AppStores + S, Absent: P - tree.AppStores,
				Accounts: A, Apps: P, Stores: S, Result: "none"}
			if strict {
				want.StrictGets, want.StrictFound = S, S
			}
			if c != want {
				t.Fatalf("counts = %+v\nwant     %+v", c, want)
			}
			if got := probe.count("dirs"); got != 1+A {
				t.Errorf("directory listings = %d, want %d", got, 1+A)
			}
			if got := probe.count("list"); got != P {
				t.Errorf("store listings = %d, want %d", got, P)
			}
			if got := probe.count("get"); got != c.Gets+c.StrictGets {
				t.Errorf("record reads = %d, the trace counted %d", got, c.Gets+c.StrictGets)
			}
			total := 1 + A + 2*P + S
			if strict {
				total = 1 + A + 2*P + 2*S
			}
			if got := int(probe.total.Load()); got != total {
				t.Errorf("requests = %d, want %d", got, total)
			}
		})
	}
}

// Finding 1's guard: the walk is untouched, so a healthy re-grant returns
// at the health check and never reaps or mints, and the key it delivered
// first still works. A call to either would consume its injected failure
// and fail the grant.
func TestHealthyRegrantNeverReapsOrMints(t *testing.T) {
	t.Parallel()
	dir := release.NewDirStore(t.TempDir())
	p := NewMemProvisioner("eu-west-1")
	declareIn(t, dir, "bab", "shop", "eu", "SHOP_S3")
	priv, pub := testSealKeypair(t)
	grant := func() (*Record, error) {
		return GrantInFor(WithTrace(context.Background(), NewTrace(time.Now())), dir, p, testDeployment(),
			storeTestSealer(pub, "bab", "shop"), "bab", "shop", "eu", "op", GrantSourceAccountApproval, "", "", time.Now())
	}
	first, err := grant()
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.FailNext["ReapKeys"] = errors.New("injected: a healthy re-grant reaped")
	p.FailNext["MintKey"] = errors.New("injected: a healthy re-grant minted")
	p.mu.Unlock()
	again, err := grant()
	if err != nil {
		t.Fatalf("healthy re-grant = %v", err)
	}
	p.mu.Lock()
	_, reapArmed := p.FailNext["ReapKeys"]
	_, mintArmed := p.FailNext["MintKey"]
	keys := p.Users[first.Provisioned.IAMUser].Keys
	p.mu.Unlock()
	if !reapArmed || !mintArmed {
		t.Fatal("a healthy re-grant called ReapKeys or MintKey")
	}
	if again.Provisioned.KeyID != first.Provisioned.KeyID {
		t.Fatalf("key = %s, want the first grant's %s", again.Provisioned.KeyID, first.Provisioned.KeyID)
	}
	if _, ok := keys[first.Provisioned.KeyID]; !ok || len(keys) != 1 {
		t.Fatalf("keys = %v, want only the delivered %s", keys, first.Provisioned.KeyID)
	}
	delivered, err := appconfigtest.Open(t, priv, appconfig.Binding{Account: "bab", App: "shop"},
		envVars(t, dir, "bab", "shop", "eu")["SHOP_S3_ACCESS_KEY"].Envelope)
	if err != nil || string(delivered) != first.Provisioned.KeyID {
		t.Fatalf("delivered key id = %q, %v, want %s", delivered, err, first.Provisioned.KeyID)
	}
}

// stepCounts is one step's counted requests on tr: pages, gets, puts.
func stepCounts(tr *Trace, name string) (pages, gets, puts int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, s := range tr.steps {
		if s.name == name {
			return s.pages, s.gets, s.puts
		}
	}
	return 0, 0, 0
}

// The colliders and claims steps count the requests they make, a claim's
// retry included, so the line can tell the claims' cost from the scan's.
// The counts are held to the requests the store saw.
func TestGrantTraceCountsColliderAndClaimRequests(t *testing.T) {
	t.Parallel()
	dir := newTreeDir(t)
	writeScanTree(t, dir, 2, 2, 1)
	// "shop" with environment "eu-west" collides with shop-eu/west and
	// shop-eu-west, whose records are read before any claim.
	declareIn(t, dir, "bab", "shop", "eu-west", "SHOP_S3")
	probe := newScanProbe(dir)
	// The bucket claim's first create-only write loses a race, as it does
	// when another walk wrote it first and then let it go: one retry.
	bucketKey := bucketClaimKey(MintedBucketIn(testDeployment(), "bab", "shop", "eu-west"))
	var lost bool
	var mu sync.Mutex
	probe.fail = func(op, key string) error {
		mu.Lock()
		defer mu.Unlock()
		if op == "put" && key == bucketKey && !lost {
			lost = true
			return fmt.Errorf("probe: %s: %w", key, release.ErrCASConflict)
		}
		return nil
	}
	tr := NewTrace(time.Now())
	_, pub := testSealKeypair(t)
	if _, err := GrantInFor(WithTrace(context.Background(), tr), probe, NewMemProvisioner("eu-west-1"), testDeployment(),
		storeTestSealer(pub, "bab", "shop"), "bab", "shop", "eu-west", "op", GrantSourceAccountApproval, "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if !lost {
		t.Fatal("the injected lost race never happened")
	}
	seen := probe.counts()
	colliderGets := 0
	for _, ref := range collidingStores("shop", "eu-west") {
		colliderGets += seen["get "+KeyIn("bab", ref.app, ref.env)]
	}
	claimGets, claimPuts := 0, 0
	for k, n := range seen {
		switch {
		case strings.HasPrefix(k, "get "+nameClaimsPrefix):
			claimGets += n
		case strings.HasPrefix(k, "put "+nameClaimsPrefix):
			claimPuts += n
		}
	}
	if colliderGets != 2 || claimGets != 5 || claimPuts != 3 {
		t.Fatalf("the store saw %d collider reads, %d claim reads and %d claim writes; want 2, 5 and 3 "+
			"(both claims read first, each claim's read and write, the bucket's again after its lost race)", colliderGets, claimGets, claimPuts)
	}
	if _, gets, _ := stepCounts(tr, "colliders"); gets != colliderGets {
		t.Errorf("colliders step counted %d reads, the store saw %d", gets, colliderGets)
	}
	if _, gets, puts := stepCounts(tr, "claims"); gets != claimGets || puts != claimPuts {
		t.Errorf("claims step counted %d reads and %d writes, the store saw %d and %d", gets, puts, claimGets, claimPuts)
	}
	line := tr.Line(time.Now())
	if !strings.Contains(line, " colliders=") || !strings.Contains(line, "(gets 2)") || !strings.Contains(line, "(gets 5, puts 3)") {
		t.Errorf("line lacks the colliders' and claims' counts: %s", line)
	}
}
