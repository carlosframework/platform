package objstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/release"
)

// Regional stores (region.go): a store's bucket in a region other than the
// deployment's own. The fakes for the two regions are separate provisioners
// with separate buckets AND separate users, so any call a walk sends to the
// wrong region finds nothing there and shows up here.

func regionDeployment() Deployment {
	return Deployment{Backend: "aws", Region: "eu-west-1", BucketPrefix: "carlos-"}
}

// twoRegions is a home fake in eu-west-1 and a second region, eu-west-2.
func twoRegions() (home, uk *MemProvisioner) {
	home = NewMemProvisioner("eu-west-1")
	return home, home.AddRegion("eu-west-2")
}

func declareRegion(t *testing.T, s release.Store, app, env, prefix, region string) {
	t.Helper()
	rec := &Record{Declared: &Declared{EnvPrefix: prefix, At: time.Now().UTC(), By: "member@example.com", Region: region}}
	if _, err := PutIn(context.Background(), s, "bab", app, env, rec, ""); err != nil {
		t.Fatal(err)
	}
}

func regionGrant(t *testing.T, s release.Store, p Provisioner, env, region string) (*Record, error) {
	t.Helper()
	_, pub := testSealKeypair(t)
	return GrantInRegion(context.Background(), s, p, regionDeployment(), storeTestSealer(pub, "bab", "shop"),
		"bab", "shop", env, GrantPlace{Region: region, Unscanned: true, Named: true}, "op@example.com", GrantSourceOperator, "", "", time.Now().UTC())
}

// A grant naming another region makes the bucket and its principal through
// that region's provisioner, records the region on the grant, and delivers
// it as <PREFIX>_REGION into the environment's bundle. The home region's
// backend is never called.
func TestGrantInAnotherRegionMakesTheBucketThere(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	home, uk := twoRegions()
	declareRegion(t, s, "shop", "uk", "SHOP_S3", "eu-west-2")

	rec, err := regionGrant(t, s, home, "uk", "eu-west-2")
	if err != nil {
		t.Fatal(err)
	}
	const bucket = "carlos-bab-shop-uk"
	if _, ok := uk.Buckets[bucket]; !ok {
		t.Fatalf("eu-west-2 buckets = %v, want %s", uk.Buckets, bucket)
	}
	if _, ok := uk.Users[UserNameIn("bab", "shop", "uk")]; !ok {
		t.Fatalf("eu-west-2 users = %v, want the store's principal", uk.Users)
	}
	if len(home.Buckets) != 0 || len(home.Users) != 0 {
		t.Fatalf("the home region was touched: buckets %v, users %v", home.Buckets, home.Users)
	}
	if rec.Grant.Region != "eu-west-2" || rec.Provisioned.Region != "eu-west-2" {
		t.Fatalf("recorded grant %+v, provisioned %+v, want eu-west-2 on both", rec.Grant, rec.Provisioned)
	}
	vars := envVars(t, s, "bab", "shop", "uk")
	if v := vars["SHOP_S3_REGION"]; v.Kind != "env" || v.Value != "eu-west-2" {
		t.Fatalf("SHOP_S3_REGION = %+v, want eu-west-2", v)
	}
	if v := vars["SHOP_S3_BUCKET"]; v.Value != bucket {
		t.Fatalf("SHOP_S3_BUCKET = %+v", v)
	}
}

// A store in the deployment's own region is recorded exactly as before
// regions existed: no region on the grant block, the backend's answer on
// the provisioned one. Naming the deployment's own region changes nothing.
func TestGrantInTheDeploymentsRegionRecordsNoRegion(t *testing.T) {
	for _, want := range []string{"", "eu-west-1"} {
		s := release.NewDirStore(t.TempDir())
		home, uk := twoRegions()
		declareRegion(t, s, "shop", "", "SHOP_S3", "")
		rec, err := regionGrant(t, s, home, "", want)
		if err != nil {
			t.Fatalf("grant naming %q: %v", want, err)
		}
		if rec.Grant.Region != "" || rec.Provisioned.Region != "eu-west-1" {
			t.Fatalf("grant naming %q recorded grant region %q, provisioned %q", want, rec.Grant.Region, rec.Provisioned.Region)
		}
		if len(uk.Buckets) != 0 || len(home.Buckets) != 1 {
			t.Fatalf("grant naming %q: home buckets %v, eu-west-2 buckets %v", want, home.Buckets, uk.Buckets)
		}
	}
}

// A grant repeats the declared region exactly: naming none, or another one,
// is refused with nothing written, and nothing is inherited.
func TestGrantRepeatsTheDeclaredRegion(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	home, uk := twoRegions()
	declareRegion(t, s, "shop", "", "SHOP_S3", "eu-west-2")

	for named, want := range map[string]error{"eu-west-1": ErrStoreRegionConflict, "": ErrStoreRegionUnnamed} {
		if _, err := regionGrant(t, s, home, "", named); !errors.Is(err, want) {
			t.Fatalf("grant naming %q on an eu-west-2 declaration = %v, want %v", named, err, want)
		}
		if rec, _, _ := Get(context.Background(), s, "bab", "shop"); rec.Grant != nil {
			t.Fatalf("a refused grant wrote its block: %+v", rec.Grant)
		}
		if len(home.Buckets)+len(uk.Buckets)+len(home.Users)+len(uk.Users) != 0 {
			t.Fatal("a refused grant touched a backend")
		}
	}
	rec, err := regionGrant(t, s, home, "", "eu-west-2")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Grant.Region != "eu-west-2" || len(uk.Buckets) != 1 || len(home.Buckets) != 0 {
		t.Fatalf("grant naming its region: grant %+v, eu-west-2 buckets %v, home %v", rec.Grant, uk.Buckets, home.Buckets)
	}
}

// A region the deployment does not make stores in, or a word that is not a
// region, is refused before any claim, block or backend call.
func TestGrantInAnUnconfiguredRegionIsRefused(t *testing.T) {
	for _, region := range []string{"us-east-1", "not a region", "EU-WEST-2"} {
		s := release.NewDirStore(t.TempDir())
		home, uk := twoRegions()
		declareRegion(t, s, "shop", "", "SHOP_S3", region)
		if _, err := regionGrant(t, s, home, "", region); !errors.Is(err, ErrRegionNotConfigured) {
			t.Fatalf("grant in %q = %v, want ErrRegionNotConfigured", region, err)
		}
		rec, _, _ := Get(context.Background(), s, "bab", "shop")
		if rec.Grant != nil {
			t.Fatalf("grant in %q wrote its block", region)
		}
		if keys, _ := s.List(context.Background(), nameClaimsPrefix); len(keys) != 0 {
			t.Fatalf("grant in %q left claims: %v", region, keys)
		}
		if len(home.Buckets)+len(uk.Buckets)+len(home.Users)+len(uk.Users) != 0 {
			t.Fatalf("grant in %q touched a backend", region)
		}
	}
}

// A provisioner that is not regional (the host-claim console's guarded
// wrapper is one) acts in the deployment's region only: a grant elsewhere is
// refused, and so is any walk over a store recorded elsewhere, before a
// backend call.
func TestSingleRegionProvisionerRefusesOtherRegions(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	home, _ := twoRegions()
	declareRegion(t, s, "shop", "", "SHOP_S3", "eu-west-2")
	if _, err := regionGrant(t, s, singleRegion{home}, "", "eu-west-2"); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("grant through a single-region provisioner = %v, want ErrRegionNotConfigured", err)
	}

	// A store a regional console granted, reached by a console that is not.
	if _, err := regionGrant(t, s, home, "", "eu-west-2"); err != nil {
		t.Fatal(err)
	}
	_, pub := testSealKeypair(t)
	if _, err := RotateIn(context.Background(), s, singleRegion{home}, storeTestSealer(pub, "bab", "shop"), "bab", "shop", "", time.Now().UTC()); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("rotate through a single-region provisioner = %v, want ErrRegionNotConfigured", err)
	}
	if err := TeardownIn(context.Background(), s, singleRegion{home}, nil, "bab", "shop", ""); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("teardown through a single-region provisioner = %v, want ErrRegionNotConfigured", err)
	}
	if rec, _, _ := Get(context.Background(), s, "bab", "shop"); rec == nil || rec.Provisioned == nil {
		t.Fatal("a refused teardown touched the record")
	}
}

// singleRegion hides MemProvisioner's In and Regions.
type singleRegion struct{ Provisioner }

// Once granted, the region is fixed: a re-run naming the same one acts in
// the store's own region; naming another, or none, is refused.
func TestGrantRegionIsFixedOnceGranted(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	home, uk := twoRegions()
	declareRegion(t, s, "shop", "", "SHOP_S3", "eu-west-2")
	first, err := regionGrant(t, s, home, "", "eu-west-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := regionGrant(t, s, home, "", "eu-west-1"); !errors.Is(err, ErrStoreRegionFixed) {
		t.Fatalf("re-grant in another region = %v, want ErrStoreRegionFixed", err)
	}
	if _, err := regionGrant(t, s, home, "", ""); !errors.Is(err, ErrStoreRegionUnnamed) {
		t.Fatalf("re-grant naming no region = %v, want ErrStoreRegionUnnamed", err)
	}
	rec, err := regionGrant(t, s, home, "", "eu-west-2")
	if err != nil {
		t.Fatalf("re-grant naming eu-west-2: %v", err)
	}
	if rec.Provisioned.KeyID != first.Provisioned.KeyID {
		t.Fatal("a healthy re-grant minted a key")
	}
	// A store in the deployment's own region is fixed there too.
	// (A fresh pair of fakes: bucket names are global, as in S3.)
	s2 := release.NewDirStore(t.TempDir())
	home2, uk2 := twoRegions()
	declareRegion(t, s2, "shop", "", "SHOP_S3", "")
	if _, err := regionGrant(t, s2, home2, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := regionGrant(t, s2, home2, "", "eu-west-2"); !errors.Is(err, ErrStoreRegionFixed) {
		t.Fatalf("moving a home-region store = %v, want ErrStoreRegionFixed", err)
	}
	if len(uk.Buckets) != 1 || len(uk2.Buckets) != 0 {
		t.Fatalf("eu-west-2 buckets = %v and %v, want only the first store's", uk.Buckets, uk2.Buckets)
	}
}

// Every later walk over a regional store goes through its region: a repair
// grant after the delivered config is lost, a rotation and its finish, and
// the teardown, which empties and deletes the bucket where it is.
func TestRegionalStoreWalksStayInTheirRegion(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	home, uk := twoRegions()
	declareRegion(t, s, "shop", "uk", "SHOP_S3", "eu-west-2")
	if _, err := regionGrant(t, s, home, "uk", "eu-west-2"); err != nil {
		t.Fatal(err)
	}
	const bucket = "carlos-bab-shop-uk"
	uk.Buckets[bucket]["photo.jpg"] = []byte("x")

	_, pub := testSealKeypair(t)
	seal := storeTestSealer(pub, "bab", "shop")
	rot, err := RotateIn(ctx, s, home, seal, "bab", "shop", "uk", time.Now().UTC())
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if rot.Provisioned.PrevKeyID == "" {
		t.Fatal("rotate left no pending key")
	}
	if _, err := RotateFinishIn(ctx, s, home, "bab", "shop", "uk"); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if v := envVars(t, s, "bab", "shop", "uk")["SHOP_S3_REGION"]; v.Value != "eu-west-2" {
		t.Fatalf("SHOP_S3_REGION after rotate = %+v", v)
	}
	if _, err := ConvergePolicyIn(ctx, s, home, "bab", "shop", "uk"); err != nil {
		t.Fatalf("converge policy: %v", err)
	}
	if len(home.Buckets) != 0 || len(home.Users) != 0 {
		t.Fatalf("a walk reached the home region: buckets %v, users %v", home.Buckets, home.Users)
	}

	if err := TeardownIn(ctx, s, home, nil, "bab", "shop", "uk"); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	if _, ok := uk.Buckets[bucket]; ok {
		t.Fatal("teardown left the bucket in eu-west-2")
	}
	if len(uk.Users) != 0 {
		t.Fatalf("teardown left users in eu-west-2: %v", uk.Users)
	}
	if rec, _, _ := GetIn(ctx, s, "bab", "shop", "uk"); rec != nil {
		t.Fatalf("teardown left the record: %+v", rec)
	}

	// Re-created after the teardown, in the same region: a clean grant.
	declareRegion(t, s, "shop", "uk", "SHOP_S3", "eu-west-2")
	if _, err := regionGrant(t, s, home, "uk", "eu-west-2"); err != nil {
		t.Fatalf("re-grant after teardown: %v", err)
	}
	if _, ok := uk.Buckets[bucket]; !ok {
		t.Fatal("re-grant after teardown made no bucket in eu-west-2")
	}
}

// A versioned regional store is versioned in its own region, at the first
// grant and by the converge walk.
func TestRegionalStoreIsVersionedInItsRegion(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	home, uk := twoRegions()
	rec := &Record{
		Declared:   &Declared{EnvPrefix: "SHOP_S3", At: time.Now().UTC(), By: "member@example.com", Region: "eu-west-2"},
		Versioning: &Versioning{Enabled: true, KeepDays: 30, At: time.Now().UTC(), By: "member@example.com"},
	}
	if _, err := PutIn(ctx, s, "bab", "shop", "", rec, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := regionGrant(t, s, home, "", "eu-west-2"); err != nil {
		t.Fatal(err)
	}
	if v := uk.VersioningOf("carlos-bab-shop"); v.Status != "Enabled" {
		t.Fatalf("eu-west-2 bucket versioning = %+v, want Enabled", v)
	}
	if _, err := ConvergeVersioningIn(ctx, s, home, "bab", "shop", ""); err != nil {
		t.Fatalf("converge versioning: %v", err)
	}
	if len(home.Versioning) != 0 {
		t.Fatalf("versioning reached the home region: %v", home.Versioning)
	}
}

// A backend that answers another region than the one asked for is refused
// before any key is minted: the record and the app would disagree about
// where the data is.
func TestGrantRefusesABucketMadeInTheWrongRegion(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	home, uk := twoRegions()
	declareRegion(t, s, "shop", "", "SHOP_S3", "eu-west-2")
	_, err := regionGrant(t, s, liar{home, uk}, "", "eu-west-2")
	if err == nil {
		t.Fatal("a bucket made in the wrong region was accepted")
	}
	for _, u := range uk.Users {
		if len(u.Keys) != 0 {
			t.Fatalf("a key was minted for a bucket in the wrong region: %v", u.Keys)
		}
	}
	if _, present := mustVars(t, s, "bab", "shop")["SHOP_S3_REGION"]; present {
		t.Fatal("a region was delivered for a bucket in the wrong region")
	}
}

// liar is a regional provisioner whose second region answers that it made
// its buckets in the first.
type liar struct {
	*MemProvisioner
	other *MemProvisioner
}

func (l liar) In(region string) (Provisioner, error) {
	if region == "eu-west-2" {
		return wrongRegion{l.other}, nil
	}
	return l.MemProvisioner.In(region)
}

type wrongRegion struct{ *MemProvisioner }

func (w wrongRegion) EnsureBucket(ctx context.Context, name string) (string, error) {
	if _, err := w.MemProvisioner.EnsureBucket(ctx, name); err != nil {
		return "", err
	}
	return "eu-west-1", nil
}

func TestForeignRegion(t *testing.T) {
	d := regionDeployment()
	for _, c := range []struct {
		name    string
		rec     *Record
		region  string
		foreign bool
	}{
		{"nil", nil, "", false},
		{"declared nowhere", &Record{Declared: &Declared{}}, "", false},
		{"declared home", &Record{Declared: &Declared{Region: "eu-west-1"}}, "eu-west-1", false},
		{"declared elsewhere", &Record{Declared: &Declared{Region: "eu-west-2"}}, "eu-west-2", true},
		{"granted home", &Record{Declared: &Declared{Region: "eu-west-2"}, Grant: &GrantBlock{}}, "", false},
		{"granted elsewhere", &Record{Grant: &GrantBlock{Region: "eu-west-2"}}, "eu-west-2", true},
		// Granted before regions existed: the backend's answer counts for
		// nothing here, so a store whose provisioned region merely differs
		// from today's configuration is not treated as regional.
		{"legacy", &Record{Grant: &GrantBlock{}, Provisioned: &Provisioned{Region: "eu-central-1"}}, "", false},
	} {
		region, foreign := ForeignRegion(c.rec, d)
		if region != c.region || foreign != c.foreign {
			t.Errorf("%s: ForeignRegion = %q, %v; want %q, %v", c.name, region, foreign, c.region, c.foreign)
		}
	}
}

func TestStoreRegionsAndAllowed(t *testing.T) {
	d := regionDeployment()
	home, _ := twoRegions()
	if got := StoreRegions(home, d); len(got) != 2 || got[0] != "eu-west-1" || got[1] != "eu-west-2" {
		t.Fatalf("StoreRegions = %v", got)
	}
	if got := StoreRegions(singleRegion{home}, d); len(got) != 1 || got[0] != "eu-west-1" {
		t.Fatalf("StoreRegions of a single-region provisioner = %v", got)
	}
	if got := StoreRegions(nil, d); got != nil {
		t.Fatalf("StoreRegions with no backend = %v", got)
	}
	if !RegionAllowed(home, d, "eu-west-2") || RegionAllowed(home, d, "us-east-1") || RegionAllowed(nil, d, "") {
		t.Fatal("RegionAllowed answered wrongly")
	}
}

// The AWS provisioner built for several regions answers each through In,
// with an S3 client of that region's own and the IAM client, boundary and
// endpoint shared; any other region is refused. Construction only, offline.
func TestNewAWSProvisionerRegions(t *testing.T) {
	p, err := NewAWSProvisionerRegions(context.Background(), "eu-west-1", []string{"eu-west-2", "eu-west-1", "eu-west-2"}, "", "arn:aws:iam::123456789012:policy/b", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := p.(RegionalProvisioner)
	if !ok {
		t.Fatal("not a RegionalProvisioner")
	}
	if got := r.Regions(); len(got) != 2 || got[0] != "eu-west-1" || got[1] != "eu-west-2" {
		t.Fatalf("Regions = %v", got)
	}
	homeP := p.(*awsProvisioner)
	uk, err := r.In("eu-west-2")
	if err != nil {
		t.Fatal(err)
	}
	ukP := uk.(*awsProvisioner)
	if ukP.region != "eu-west-2" || ukP.s3 == homeP.s3 || ukP.iam != homeP.iam || ukP.boundary != homeP.boundary {
		t.Fatalf("eu-west-2 sibling: region %q, own s3 %v, shared iam %v, boundary %q",
			ukP.region, ukP.s3 != homeP.s3, ukP.iam == homeP.iam, ukP.boundary)
	}
	if back, err := ukP.In("eu-west-1"); err != nil || back != p {
		t.Fatalf("sibling In(home) = %v, %v; want the home provisioner", back, err)
	}
	if _, err := r.In("us-east-1"); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("In(us-east-1) = %v, want ErrRegionNotConfigured", err)
	}
	if _, err := NewAWSProvisionerRegions(context.Background(), "eu-west-1", []string{"nowhere"}, "", "b", nil, nil); err == nil {
		t.Fatal("a malformed region was accepted")
	}
	// A provisioner built for one region answers that region alone.
	one, err := NewAWSProvisioner(context.Background(), "eu-west-1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := one.(RegionalProvisioner).In("eu-west-2"); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("single-region In(eu-west-2) = %v", err)
	}
	if _, err := one.(RegionalProvisioner).Serving("eu-west-2"); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("single-region Serving(eu-west-2) = %v", err)
	}
}

// Invariant: an existing store is served in its recorded region whether or
// not that region is listed. Serving answers an unlisted region with a
// client of that region's own, shared by every later call, the IAM client
// and boundary shared with the home region's; In still refuses to place
// there. A malformed region, or any other region behind an S3-compatible
// endpoint, is refused. Construction only, offline.
func TestAWSServingReachesAnUnlistedRegion(t *testing.T) {
	p, err := NewAWSProvisionerRegions(context.Background(), "eu-west-1", []string{"eu-west-2"}, "", "arn:aws:iam::123456789012:policy/b", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := p.(RegionalProvisioner)
	homeP := p.(*awsProvisioner)
	if _, err := r.In("us-east-1"); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("In(us-east-1) = %v, want ErrRegionNotConfigured", err)
	}
	us, err := r.Serving("us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	usP := us.(*awsProvisioner)
	c, ok := usP.s3.(*awss3.Client)
	if !ok || c.Options().Region != "us-east-1" || usP.region != "us-east-1" || usP.iam != homeP.iam || usP.boundary != homeP.boundary {
		t.Fatalf("us-east-1 provisioner: region %q, client region %v, shared iam %v", usP.region, ok && c.Options().Region == "us-east-1", usP.iam == homeP.iam)
	}
	uk, _ := r.In("eu-west-2")
	if again, _ := uk.(RegionalProvisioner).Serving("us-east-1"); again != us {
		t.Fatal("a second Serving built another client, want the shared one")
	}
	if got := r.Regions(); len(got) != 2 {
		t.Fatalf("Serving listed its region: Regions = %v", got)
	}
	if ukC := uk.(*awsProvisioner).s3.(*awss3.Client); ukC.Options().Region != "eu-west-2" {
		t.Fatalf("eu-west-2 client region = %q", ukC.Options().Region)
	}
	if _, err := r.Serving("not a region"); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("Serving(not a region) = %v", err)
	}
	ep, err := NewAWSProvisionerRegions(context.Background(), "eu-west-1", nil, "https://s3.example.com", "b", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ep.(RegionalProvisioner).Serving("eu-west-2"); !errors.Is(err, ErrRegionNotConfigured) {
		t.Fatalf("Serving behind an endpoint = %v", err)
	}
}

// Invariant: a recorded region that is not a region code is refused before
// any client is built, naming the record to repair.
func TestMalformedRecordedRegionIsRefused(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	home, uk := twoRegions()
	declareRegion(t, s, "shop", "uk", "SHOP_S3", "eu-west-2")
	if _, err := regionGrant(t, s, home, "uk", "eu-west-2"); err != nil {
		t.Fatal(err)
	}
	rec, etag, _ := GetIn(ctx, s, "bab", "shop", "uk")
	rec.Grant.Region, rec.Provisioned.Region = "EU WEST 2", "EU WEST 2"
	if _, err := PutIn(ctx, s, "bab", "shop", "uk", rec, etag); err != nil {
		t.Fatal(err)
	}
	keys := len(uk.Users[UserNameIn("bab", "shop", "uk")].Keys)
	_, pub := testSealKeypair(t)
	_, err := RotateIn(ctx, s, home, storeTestSealer(pub, "bab", "shop"), "bab", "shop", "uk", time.Now().UTC())
	want := "store record " + KeyIn("bab", "shop", "uk") + ` names region "EU WEST 2", which is not a region code; repair the record`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("rotate over a malformed region = %v, want %q", err, want)
	}
	if err := TeardownIn(ctx, s, home, nil, "bab", "shop", "uk"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("teardown over a malformed region = %v", err)
	}
	if len(uk.Users[UserNameIn("bab", "shop", "uk")].Keys) != keys || len(uk.Buckets) != 1 {
		t.Fatal("a refused walk reached the backend")
	}
}

// Invariant: one validator checks both recorded region fields together.
// A grant region must be a region code, and a provisioned region beside
// it the same one; with no grant region, the provisioned region is the
// backend's own answer (the legacy home representation, or a compatible
// endpoint's configured region) and must be a label.
func TestCheckRecordedRegion(t *testing.T) {
	const none = "\x00" // no provisioned block at all
	for _, c := range []struct {
		granted, provisioned, want string
		bad                        string // the refusal's substring, "" for none
	}{
		{"", none, "", ""},
		{"", "eu-west-1", "eu-west-1", ""}, // a home store, as every store before regions
		{"", "auto", "auto", ""},           // compatible endpoints
		{"", "garage", "garage", ""},
		{"eu-west-2", none, "eu-west-2", ""}, // a grant interrupted before its bucket
		{"eu-west-2", "eu-west-2", "eu-west-2", ""},
		{"eu-west-2", "eu-west-1", "", `its grant says region eu-west-2 and its provisioned block "eu-west-1"`},
		{"eu-west-2", "EU WEST 2", "", `its grant says region eu-west-2 and its provisioned block "EU WEST 2"`},
		{"eu-west-2", "", "", `its grant says region eu-west-2 and its provisioned block ""`}, // present but empty
		{"EU WEST 2", "EU WEST 2", "", `names region "EU WEST 2", which is not a region code`},
		{"", "", "", `names region "", which is not a region code`}, // home, present but empty
		{"", "eu west 2", "", `names region "eu west 2", which is not a region code`},
		{"", "s3.example.com/x", "", `names region "s3.example.com/x", which is not a region code`},
	} {
		rec := &Record{Declared: &Declared{EnvPrefix: "S3"}, Grant: &GrantBlock{Bucket: "carlos-bab-shop", Region: c.granted}}
		if c.provisioned != none {
			rec.Provisioned = &Provisioned{Bucket: "carlos-bab-shop", Region: c.provisioned}
		}
		got, err := CheckRecordedRegion(rec, "bab", "shop", "")
		switch {
		case c.bad == "" && (err != nil || got != c.want):
			t.Errorf("grant %q provisioned %q = %q, %v; want %q", c.granted, c.provisioned, got, err, c.want)
		case c.bad != "" && (err == nil || !strings.Contains(err.Error(), c.bad) || !strings.Contains(err.Error(), "repair the record")):
			t.Errorf("grant %q provisioned %q = %q, %v; want a refusal saying %q", c.granted, c.provisioned, got, err, c.bad)
		}
	}
	if got, err := CheckRecordedRegion(&Record{Declared: &Declared{EnvPrefix: "S3"}}, "bab", "shop", ""); err != nil || got != "" {
		t.Errorf("a declaration alone = %q, %v; want nothing recorded", got, err)
	}
}

// A record whose provisioned region conflicts with its grant's, or a home
// store whose provisioned region is malformed, is refused by rotate,
// versioning and the write-credential mint before any backend call, so no
// client is built for one and no region is delivered from one.
func TestInconsistentRecordedRegionIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		env, region, provisioned string
	}{
		"conflicting":            {"uk", "eu-west-2", "eu-west-1"},
		"empty, another region":  {"uk", "eu-west-2", ""},
		"malformed, home region": {"home", "", "eu west 1"},
		"empty, the home region": {"home", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := release.NewDirStore(t.TempDir())
			home, uk := twoRegions()
			declareRegion(t, s, "shop", c.env, "SHOP_S3", c.region)
			place := GrantPlace{Region: c.region, Unscanned: true, Named: true}
			_, pub := testSealKeypair(t)
			if _, err := GrantInRegion(ctx, s, home, regionDeployment(), storeTestSealer(pub, "bab", "shop"),
				"bab", "shop", c.env, place, "op@example.com", GrantSourceOperator, "", "", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			rec, etag, _ := GetIn(ctx, s, "bab", "shop", c.env)
			rec.Provisioned.Region = c.provisioned
			rec.Versioning = &Versioning{Enabled: true}
			if _, err := PutIn(ctx, s, "bab", "shop", c.env, rec, etag); err != nil {
				t.Fatal(err)
			}
			user := UserNameIn("bab", "shop", c.env)
			fake := home
			if c.region != "" {
				fake = uk
			}
			keys, sessions := len(fake.Users[user].Keys), len(fake.Sessions)
			// Every IAM and bucket call fails if made, and stays armed if not:
			// a refused walk must make none.
			armed := errors.New("a refused walk reached the backend")
			iam := []string{"EnsureUser", "EnsureWriter", "MintKey", "ReapKeys", "DeleteKey", "MintSession", "EnsureVersioning", "ReadVersioning"}
			for _, f := range []*MemProvisioner{home, uk} {
				f.FailNext = map[string]error{}
				for _, m := range iam {
					f.FailNext[m] = armed
				}
			}
			for walk, run := range map[string]func() error{
				"rotate": func() error {
					_, err := RotateIn(ctx, s, home, storeTestSealer(pub, "bab", "shop"), "bab", "shop", c.env, time.Now().UTC())
					return err
				},
				"versioning": func() error { _, err := ConvergeVersioningIn(ctx, s, home, "bab", "shop", c.env); return err },
				"write credential": func() error {
					_, err := MintWriteCredentialIn(ctx, s, home, "bab", "shop", c.env, "member@example.com", "uploads/", time.Hour, time.Now().UTC())
					return err
				},
			} {
				if err := run(); err == nil || !strings.Contains(err.Error(), "repair the record") {
					t.Fatalf("%s over a %s record = %v, want the repair refusal", walk, name, err)
				}
			}
			if len(fake.Users[user].Keys) != keys || len(fake.Sessions) != sessions || len(fake.Versioning) != 0 {
				t.Fatal("a refused walk reached the backend")
			}
			for _, f := range []*MemProvisioner{home, uk} {
				if len(f.FailNext) != len(iam) {
					t.Fatalf("a refused walk made a backend call: armed failures left %v", f.FailNext)
				}
			}
		})
	}
}
