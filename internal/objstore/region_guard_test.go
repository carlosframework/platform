package objstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Round 2 guards on regional stores. Each test names the invariant it holds.

func placeGrant(t *testing.T, s release.Store, p Provisioner, env, adopt string, place GrantPlace) (*Record, error) {
	t.Helper()
	_, pub := testSealKeypair(t)
	return GrantInRegion(context.Background(), s, p, regionDeployment(), storeTestSealer(pub, "bab", "shop"),
		"bab", "shop", env, place, "op@example.com", GrantSourceOperator, adopt, "", time.Now().UTC())
}

// nothingGranted fails unless the store has no grant block and no name
// claims: the shape a refusal before anything was written leaves.
func nothingGranted(t *testing.T, s release.Store, env string) {
	t.Helper()
	rec, _, err := GetIn(context.Background(), s, "bab", "shop", env)
	if err != nil {
		t.Fatal(err)
	}
	if rec != nil && (rec.Grant != nil || rec.Provisioned != nil) {
		t.Fatalf("the refusal wrote a grant: %+v", rec)
	}
	keys, err := s.List(context.Background(), nameClaimsPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("the refusal claimed names: %v", keys)
	}
}

// Invariant: a store that must be, or asked to be, scanned never becomes an
// unscanned store in another region; and a first grant there needs the
// caller's acknowledgement that it is unscanned. Each refusal is made from
// the record the walk read, before any claim or backend call.
func TestRegionalGrantScanningGuards(t *testing.T) {
	scanRequested := &ScanBlock{Requested: &ScanRequested{At: time.Now().UTC(), By: "member@example.com"}}
	for _, c := range []struct {
		name     string
		scanning *ScanBlock
		place    GrantPlace
		want     error
	}{
		{"no acknowledgement", nil, GrantPlace{Region: "eu-west-2", Named: true}, ErrRegionUnscanned},
		{"plan requires scanning", nil, GrantPlace{Region: "eu-west-2", Unscanned: true, ScanRequired: true, Named: true}, ErrRegionScanRequired},
		{"scan requested", scanRequested, GrantPlace{Region: "eu-west-2", Unscanned: true, Named: true}, ErrRegionScanning},
		{"the console's own grant, no acknowledgement", nil, GrantPlace{}, ErrRegionUnscanned},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			home, uk := twoRegions()
			declareRegion(t, s, "shop", "", "SHOP_S3", "eu-west-2")
			if c.scanning != nil {
				rec, etag, err := Get(context.Background(), s, "bab", "shop")
				if err != nil {
					t.Fatal(err)
				}
				rec.Scanning = c.scanning
				if _, err := Put(context.Background(), s, "bab", "shop", rec, etag); err != nil {
					t.Fatal(err)
				}
			}
			_, err := placeGrant(t, s, home, "", "", c.place)
			if !errors.Is(err, c.want) {
				t.Fatalf("grant: %v, want %v", err, c.want)
			}
			nothingGranted(t, s, "")
			if len(uk.Buckets) != 0 || len(uk.Users) != 0 || len(home.Buckets) != 0 || len(home.Users) != 0 {
				t.Fatalf("a refused grant reached a backend: uk %v %v, home %v %v", uk.Buckets, uk.Users, home.Buckets, home.Users)
			}
		})
	}
	// The home region is untouched by all of it: no acknowledgement, a scan
	// request and a plan that requires scanning grant exactly as before.
	s := release.NewDirStore(t.TempDir())
	home, _ := twoRegions()
	declareRegion(t, s, "shop", "", "SHOP_S3", "")
	if _, err := placeGrant(t, s, home, "", "", GrantPlace{ScanRequired: true, Named: true}); err != nil {
		t.Fatalf("home grant on a plan that requires scanning: %v", err)
	}
}

// Invariant: an explicit adoption grants the named bucket or refuses. A
// store already granted keeps its bucket, and naming another is refused
// rather than ignored; naming its own is the same grant again.
func TestGrantRefusesAnotherBucketOnceGranted(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	home, _ := twoRegions()
	declareRegion(t, s, "shop", "uk", "SHOP_S3", "")
	rec, err := placeGrant(t, s, home, "uk", "", GrantPlace{})
	if err != nil {
		t.Fatal(err)
	}
	minted := rec.Grant.Bucket
	if _, err := placeGrant(t, s, home, "uk", "shop-uploads-uk", GrantPlace{}); !errors.Is(err, ErrStoreBucketFixed) {
		t.Fatalf("adopting another bucket for a granted store: %v, want ErrStoreBucketFixed", err)
	}
	if _, ok := home.Buckets["shop-uploads-uk"]; ok {
		t.Fatal("the refused adoption made the bucket")
	}
	again, err := placeGrant(t, s, home, "uk", minted, GrantPlace{})
	if err != nil {
		t.Fatalf("naming the store's own bucket: %v", err)
	}
	if again.Grant.Bucket != minted {
		t.Fatalf("bucket = %s, want %s", again.Grant.Bucket, minted)
	}
}

// Invariant: a store's region is chosen once, at create, and every later
// call repeats it exactly. A door's grant naming no region, or any region
// but the record's, is refused before anything is claimed or made: a
// foreign declaration with no region named (nothing is inherited), a home
// declaration granted elsewhere, a foreign one granted at home, and a
// granted store asked to move.
func TestNamedGrantRepeatsTheRecordsRegion(t *testing.T) {
	for _, c := range []struct {
		name, declared, named string
		want                  error
	}{
		{"foreign declaration, none named", "eu-west-2", "", ErrStoreRegionUnnamed},
		{"home declaration, foreign named", "", "eu-west-2", ErrStoreRegionConflict},
		{"foreign declaration, home named", "eu-west-2", "eu-west-1", ErrStoreRegionConflict},
		{"foreign declaration, named", "eu-west-2", "eu-west-2", nil},
		{"home declaration, home named", "", "eu-west-1", nil},
		{"home declaration, none named", "", "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			home, uk := twoRegions()
			declareRegion(t, s, "shop", "", "SHOP_S3", c.declared)
			_, err := placeGrant(t, s, home, "", "", GrantPlace{Region: c.named, Unscanned: true, Named: true})
			if c.want == nil {
				if err != nil {
					t.Fatalf("grant: %v", err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("grant = %v, want %v", err, c.want)
			}
			nothingGranted(t, s, "")
			if len(uk.Buckets) != 0 || len(home.Buckets) != 0 || len(uk.Users) != 0 || len(home.Users) != 0 {
				t.Fatalf("a refused grant reached a backend: uk %v %v, home %v %v", uk.Buckets, uk.Users, home.Buckets, home.Users)
			}
		})
	}
	// Granted in eu-west-2: a re-run naming none, or the home region, is
	// refused, and naming eu-west-2 is the same grant again.
	s := release.NewDirStore(t.TempDir())
	home, _ := twoRegions()
	declareRegion(t, s, "shop", "", "SHOP_S3", "eu-west-2")
	first, err := placeGrant(t, s, home, "", "", GrantPlace{Region: "eu-west-2", Unscanned: true, Named: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := placeGrant(t, s, home, "", "", GrantPlace{Unscanned: true, Named: true}); !errors.Is(err, ErrStoreRegionUnnamed) {
		t.Fatalf("re-grant naming no region = %v, want ErrStoreRegionUnnamed", err)
	}
	if _, err := placeGrant(t, s, home, "", "", GrantPlace{Region: "eu-west-1", Named: true}); !errors.Is(err, ErrStoreRegionFixed) {
		t.Fatalf("re-grant at home = %v, want ErrStoreRegionFixed", err)
	}
	again, err := placeGrant(t, s, home, "", "", GrantPlace{Region: "eu-west-2", Named: true})
	if err != nil || again.Provisioned.KeyID != first.Provisioned.KeyID {
		t.Fatalf("re-grant naming its region = %v (key %v), want the same grant", err, again)
	}
}

// Invariant: a regional store's bucket is always minted. A grant adopting a
// bucket for a store in another region, declared there or granted there, is
// refused before anything is claimed or made; adoption at home is as
// before.
func TestRegionalGrantRefusesAdoption(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	home, uk := twoRegions()
	uk.Buckets["shop-uploads-uk"] = map[string][]byte{}
	declareRegion(t, s, "shop", "uk", "SHOP_S3", "eu-west-2")
	_, err := placeGrant(t, s, home, "uk", "shop-uploads-uk", GrantPlace{Region: "eu-west-2", Unscanned: true, Named: true})
	if !errors.Is(err, ErrRegionalAdoption) {
		t.Fatalf("regional adoption = %v, want ErrRegionalAdoption", err)
	}
	nothingGranted(t, s, "uk")
	if len(uk.Users) != 0 || len(uk.Buckets) != 1 || len(home.Buckets) != 0 {
		t.Fatalf("a refused adoption reached a backend: uk %v %v, home %v", uk.Users, uk.Buckets, home.Buckets)
	}
	// Minted instead: under the deployment's prefix, which the IAM
	// boundary covers.
	rec, err := placeGrant(t, s, home, "uk", "", GrantPlace{Region: "eu-west-2", Unscanned: true, Named: true})
	if err != nil {
		t.Fatal(err)
	}
	if b := rec.Grant.Bucket; !strings.HasPrefix(b, regionDeployment().BucketPrefix) {
		t.Fatalf("regional bucket %q is not under the deployment's prefix", b)
	}
	// Granted: naming a bucket is refused all the same, even its own.
	if _, err := placeGrant(t, s, home, "uk", rec.Grant.Bucket, GrantPlace{Region: "eu-west-2", Named: true}); !errors.Is(err, ErrRegionalAdoption) {
		t.Fatalf("re-grant naming a bucket = %v, want ErrRegionalAdoption", err)
	}
	// At home, adoption is as it was.
	s2 := release.NewDirStore(t.TempDir())
	home2, _ := twoRegions()
	declareRegion(t, s2, "shop", "", "SHOP_S3", "")
	if rec, err := placeGrant(t, s2, home2, "", "shop-uploads", GrantPlace{Named: true}); err != nil || rec.Grant.Bucket != "shop-uploads" {
		t.Fatalf("home adoption = %v, %v", rec, err)
	}
}
