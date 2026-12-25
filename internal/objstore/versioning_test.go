package objstore

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Store versioning (spec docs/superpowers/specs/2026-11-22-store-versioning-design.md).

func testVersioning(enabled bool, days int) *Versioning {
	return &Versioning{Enabled: enabled, KeepDays: days, At: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC), By: "member@example.com"}
}

// setVersioning writes a versioning block onto an existing record.
func setVersioning(t *testing.T, s release.Store, v *Versioning) {
	t.Helper()
	ctx := context.Background()
	rec, etag, err := Get(ctx, s, "bab", "titogo")
	if err != nil || rec == nil {
		t.Fatalf("read record: %+v, %v", rec, err)
	}
	rec.Versioning = v
	if _, err := Put(ctx, s, "bab", "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}
}

// assertHistoryDenied is the history property (spec §4.1), asserted about
// the policy document: every action that destroys a version or changes the
// bucket's versioning, lifecycle, policy, lock or replication is denied
// explicitly, on the right resource, and none of them is ever allowed.
// Neither are the two actions that would let the credential read old
// versions (§4.2), so an app cannot restore on its own either.
func assertHistoryDenied(t *testing.T, doc, bucketARN string) {
	t.Helper()
	var parsed policyDocument
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, doc)
	}
	wantObject := []string{"s3:DeleteObjectVersion", "s3:PutObjectRetention", "s3:PutObjectLegalHold", "s3:BypassGovernanceRetention"}
	wantBucket := []string{"s3:PutBucketVersioning", "s3:PutLifecycleConfiguration", "s3:PutBucketPolicy", "s3:DeleteBucketPolicy",
		"s3:PutBucketObjectLockConfiguration", "s3:PutReplicationConfiguration", "s3:DeleteBucket"}
	denied := map[string]string{}
	for _, st := range parsed.Statement {
		for _, a := range st.Action {
			if st.Effect == "Allow" && (slices.Contains(wantObject, a) || slices.Contains(wantBucket, a) ||
				a == "s3:GetObjectVersion" || a == "s3:ListBucketVersions" || strings.Contains(a, "*")) {
				t.Fatalf("the store credential is allowed %s:\n%s", a, doc)
			}
			if st.Effect == "Deny" && st.Condition == nil {
				denied[a] = st.Resource
			}
		}
	}
	for _, a := range wantObject {
		if denied[a] != bucketARN+"/*" {
			t.Errorf("%s is not denied unconditionally on %s/*:\n%s", a, bucketARN, doc)
		}
	}
	for _, a := range wantBucket {
		if denied[a] != bucketARN {
			t.Errorf("%s is not denied unconditionally on %s:\n%s", a, bucketARN, doc)
		}
	}
}

// Every shape of the policy carries the history Denys: they are not
// conditional on versioning, enforcement or the write deny.
func TestStorePolicyDeniesHistoryEveryShape(t *testing.T) {
	const arn = "arn:aws:s3:::b"
	for _, deny := range []*DenyTag{nil, {Key: TagVerdict, Value: string(VerdictInfected)}} {
		for _, writes := range []bool{false, true} {
			assertHistoryDenied(t, storePolicyJSON(arn, deny, map[bool]DenyMode{true: DenyWrites}[writes]), arn)
		}
	}
}

// IAM caps a user's inline policies at 2,048 characters, whitespace not
// counted. The longest document — every optional statement, the longest
// bucket name S3 allows — must fit.
func TestStorePolicyFitsInlineLimit(t *testing.T) {
	arn := "arn:aws:s3:::" + strings.Repeat("b", 63)
	doc := storePolicyJSON(arn, &DenyTag{Key: TagVerdict, Value: string(VerdictInfected)}, DenyWrites)
	if n := len(doc); n > 2048 {
		t.Fatalf("the store policy is %d characters, over IAM's 2,048:\n%s", n, doc)
	}
}

func TestVersioningBlockWireNames(t *testing.T) {
	b, err := json.Marshal(testVersioning(true, 30))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"enabled":true,"keep_days":30,"at":"2026-11-22T09:00:00Z","by":"member@example.com"}`; string(b) != want {
		t.Fatalf("wire = %s\nwant   %s", b, want)
	}
	var rec Record
	if err := json.Unmarshal([]byte(`{"schema":1,"app":"titogo"}`), &rec); err != nil || rec.Versioning != nil {
		t.Fatalf("old record: %+v, %v", rec.Versioning, err)
	}
}

func TestValidKeepDays(t *testing.T) {
	for n, want := range map[int]bool{0: false, 1: false, 29: false, 30: true, 90: true, 365: true, 366: false, -30: false} {
		if ValidKeepDays(n) != want {
			t.Errorf("ValidKeepDays(%d) = %v, want %v", n, !want, want)
		}
	}
}

// A new store that asks for versioning has its bucket versioned before any
// key is minted: the first credential it delivers never opens an
// unversioned bucket. MintKey failing leaves the bucket versioned and no key.
func TestGrantVersionsNewBucketBeforeMinting(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	declare(t, s, "bab", "titogo", "TITO_S3")
	setVersioning(t, s, testVersioning(true, 30))
	p.FailNext["MintKey"] = errors.New("injected: mint failed")
	if _, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "op", GrantSourceOperator, "", time.Now().UTC()); err == nil {
		t.Fatal("grant: no error from the injected MintKey failure")
	}
	bucket := MintedBucket(testDeployment(), "bab", "titogo")
	if v := p.VersioningOf(bucket); v.Status != "Enabled" || v.KeepDays != 30 {
		t.Fatalf("bucket after the failed mint: %+v, want Enabled with 30 days kept", v)
	}
	if keys := p.Users[UserName("bab", "titogo")].Keys; len(keys) != 0 {
		t.Fatalf("keys minted: %v", keys)
	}
	rec, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "op", GrantSourceOperator, "", time.Now().UTC())
	if err != nil || rec.Provisioned == nil {
		t.Fatalf("re-run grant: %+v, %v", rec, err)
	}
	if rec.Versioning == nil || !rec.Versioning.Enabled {
		t.Fatalf("the grant lost the block: %+v", rec.Versioning)
	}
}

// A block added to a healthy, provisioned store is converged by a re-walk
// that otherwise short-circuits, without minting a key.
func TestGrantConvergesVersioningOnHealthyStore(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	first := rotateFixture(t, s, pub, p)
	setVersioning(t, s, testVersioning(true, 45))
	rec, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "op", GrantSourceOperator, "", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Provisioned.KeyID != first.Provisioned.KeyID {
		t.Fatalf("a healthy re-walk minted a key: %s, was %s", rec.Provisioned.KeyID, first.Provisioned.KeyID)
	}
	if v := p.VersioningOf(first.Provisioned.Bucket); v.Status != "Enabled" || v.KeepDays != 45 {
		t.Fatalf("bucket: %+v, want Enabled with 45 days kept", v)
	}
}

// notVersioner is a provisioner with no Versioner half.
type notVersioner struct{ Provisioner }

// A backend that cannot version a bucket is refused before the walk claims,
// creates or records anything.
func TestGrantRefusesVersioningWithoutVersioner(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	mem := NewMemProvisioner("eu-west-1")
	declare(t, s, "bab", "titogo", "TITO_S3")
	setVersioning(t, s, testVersioning(true, 30))
	_, err := Grant(ctx, s, notVersioner{mem}, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "op", GrantSourceOperator, "", time.Now().UTC())
	if !errors.Is(err, ErrVersioningUnsupported) {
		t.Fatalf("grant = %v, want ErrVersioningUnsupported", err)
	}
	if len(mem.Buckets) != 0 || len(mem.Users) != 0 {
		t.Fatalf("the refused grant created estate: buckets %v, users %v", mem.Buckets, mem.Users)
	}
	rec, _, err := Get(ctx, s, "bab", "titogo")
	if err != nil || rec.Grant != nil {
		t.Fatalf("the refused grant wrote its block: %+v, %v", rec, err)
	}
}

// A lifecycle rule the platform did not write is never replaced.
func TestGrantRefusesForeignLifecycleRule(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	first := rotateFixture(t, s, pub, p)
	p.SetForeignRule(first.Provisioned.Bucket, true)
	setVersioning(t, s, testVersioning(true, 30))
	_, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "op", GrantSourceOperator, "", time.Now().UTC())
	if !errors.Is(err, ErrLifecycleInUse) {
		t.Fatalf("grant = %v, want ErrLifecycleInUse", err)
	}
	if v := p.VersioningOf(first.Provisioned.Bucket); v.Status != "" || v.KeepDays != 0 {
		t.Fatalf("the refused grant changed the bucket: %+v", v)
	}
}

// ConvergeVersioningIn changes the bucket and nothing else: no key, no
// delivered config, no record write. It never suspends a bucket.
func TestConvergeVersioningInTouchesOnlyTheBucket(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	first := rotateFixture(t, s, pub, p)
	bucket := first.Provisioned.Bucket
	setVersioning(t, s, testVersioning(true, 30))
	before, beforeTag, _ := Get(ctx, s, "bab", "titogo")
	configBefore, _, _ := s.Get(ctx, release.AppPrefix("bab", "titogo")+"config.json")
	if _, err := ConvergeVersioningIn(ctx, s, p, "bab", "titogo", ""); err != nil {
		t.Fatal(err)
	}
	if v := p.VersioningOf(bucket); v.Status != "Enabled" || v.KeepDays != 30 {
		t.Fatalf("bucket: %+v", v)
	}
	after, afterTag, _ := Get(ctx, s, "bab", "titogo")
	configAfter, _, _ := s.Get(ctx, release.AppPrefix("bab", "titogo")+"config.json")
	if beforeTag != afterTag || after.Provisioned.KeyID != before.Provisioned.KeyID || string(configAfter) != string(configBefore) {
		t.Fatal("converging versioning wrote the record or the config")
	}
	if keys := p.Users[UserName("bab", "titogo")].Keys; len(keys) != 1 {
		t.Fatalf("keys = %v, want the one the grant minted", keys)
	}

	// A block that says off (hand-edited: no door writes one) is refused,
	// and the bucket stays versioned.
	setVersioning(t, s, testVersioning(false, 30))
	if _, err := ConvergeVersioningIn(ctx, s, p, "bab", "titogo", ""); !errors.Is(err, ErrVersioningPermanent) {
		t.Fatalf("converging an off block = %v, want ErrVersioningPermanent", err)
	}
	if v := p.VersioningOf(bucket); v.Status != "Enabled" {
		t.Fatalf("off: bucket %+v, want it still Enabled", v)
	}
}

// Why versioning cannot be turned off (Astra round 1 P1): an object written
// before versioning is its null version; with versioning Enabled an
// overwrite keeps it, but in a Suspended bucket the app's own next write
// replaces it for good. The fake behaves as S3 does, so the cut is pinned.
func TestMemSuspendedWriteReplacesTheNullVersion(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner("eu-west-1")
	if _, err := p.EnsureBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	p.PutObject("b", "k", []byte("written before versioning"))
	if err := p.EnsureVersioning(ctx, "b", VersioningWant{KeepDays: 30}); err != nil {
		t.Fatal(err)
	}
	p.PutObject("b", "k", []byte("overwrite"))
	if h := p.VersioningOf("b").History["k"]; len(h) != 2 || h[0].ID != "null" {
		t.Fatalf("enabled overwrite: history %+v, want the null version kept", h)
	}
	p.SetStatus("b", "Suspended")
	p.PutObject("b", "k", []byte("garbage"))
	for _, v := range p.VersioningOf("b").History["k"] {
		if string(v.Body) == "written before versioning" {
			t.Fatal("the fake kept a null version S3 would have replaced")
		}
	}
}

// StatVersion finds any version by id, past the listing's page size, and the
// listing pages with after/next.
func TestMemStatVersionAndPaging(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner("eu-west-1")
	if _, err := p.EnsureBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureVersioning(ctx, "b", VersioningWant{KeepDays: 30}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxListedVersions+5; i++ {
		p.PutObject("b", "k", []byte{byte(i)})
	}
	first := p.VersioningOf("b").History["k"][0]
	got, err := p.StatVersion(ctx, "b", "k", first.ID)
	if err != nil || got.Current || got.VersionID != first.ID {
		t.Fatalf("StatVersion of the oldest = %+v, %v", got, err)
	}
	if _, err := p.StatVersion(ctx, "b", "k", "nope"); !errors.Is(err, ErrNoSuchVersion) {
		t.Fatalf("unknown = %v", err)
	}
	page, next, _ := p.ListVersions(ctx, "b", "k", "", 0)
	if len(page) != MaxListedVersions || next == "" {
		t.Fatalf("first page: %d versions, next %q", len(page), next)
	}
	rest, next, _ := p.ListVersions(ctx, "b", "k", next, 0)
	if len(rest) != 5 || next != "" || rest[4].VersionID != first.ID {
		t.Fatalf("second page: %+v, next %q", rest, next)
	}
}

func TestConvergeVersioningInNeedsAProvisionedStore(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	declare(t, s, "bab", "titogo", "TITO_S3")
	if _, err := ConvergeVersioningIn(ctx, s, NewMemProvisioner("eu-west-1"), "bab", "titogo", ""); !errors.Is(err, ErrNotProvisioned) {
		t.Fatalf("converge = %v, want ErrNotProvisioned", err)
	}
}

// A block whose retention was hand-edited out of bounds is refused, not
// written.
func TestConvergeVersioningRefusesBadKeepDays(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	first := rotateFixture(t, s, pub, p)
	setVersioning(t, s, testVersioning(true, 1))
	if _, err := ConvergeVersioningIn(ctx, s, p, "bab", "titogo", ""); err == nil {
		t.Fatal("converged a 1-day retention")
	}
	if v := p.VersioningOf(first.Provisioned.Bucket); v.Status != "" {
		t.Fatalf("bucket changed: %+v", v)
	}
}

// Teardown of a versioned store deletes every version and delete marker,
// then the bucket; the old EmptyBucket alone would leave them and S3 would
// refuse the bucket.
func TestTeardownEmptiesEveryVersion(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	p := NewMemProvisioner("eu-west-1")
	first := rotateFixture(t, s, pub, p)
	bucket := first.Provisioned.Bucket
	setVersioning(t, s, testVersioning(true, 30))
	if _, err := ConvergeVersioningIn(ctx, s, p, "bab", "titogo", ""); err != nil {
		t.Fatal(err)
	}
	p.PutObject(bucket, "blob/a", []byte("one"))
	p.PutObject(bucket, "blob/a", []byte("two"))
	p.PutObject(bucket, "blob/b", []byte("three"))
	p.DeleteObject(bucket, "blob/b")
	if err := Teardown(ctx, s, p, nil, "bab", "titogo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Buckets[bucket]; ok {
		t.Fatal("the versioned bucket survived teardown")
	}
	if rec, _, err := Get(ctx, s, "bab", "titogo"); err != nil || rec != nil {
		t.Fatalf("record after teardown: %+v, %v", rec, err)
	}
}

// The fake refuses to delete a bucket that still holds versions, as S3 does,
// so the test above proves something: EmptyBucket alone is not enough.
func TestMemDeleteBucketRefusesVersions(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner("eu-west-1")
	if _, err := p.EnsureBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureVersioning(ctx, "b", VersioningWant{KeepDays: 30}); err != nil {
		t.Fatal(err)
	}
	p.PutObject("b", "k", []byte("x"))
	if err := p.EmptyBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteBucket(ctx, "b"); !errors.Is(err, errMemBucketNotEmpty) {
		t.Fatalf("DeleteBucket after EmptyBucket on a versioned bucket = %v, want BucketNotEmpty", err)
	}
}

// A versioned store on a backend with no Versioner is not torn down at all:
// the record that names its estate stays.
func TestTeardownVersionedWithoutVersionerRefuses(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	_, pub := testSealKeypair(t)
	mem := NewMemProvisioner("eu-west-1")
	first := rotateFixture(t, s, pub, mem)
	setVersioning(t, s, testVersioning(false, 30))
	if err := Teardown(ctx, s, notVersioner{mem}, nil, "bab", "titogo"); !errors.Is(err, ErrVersioningUnsupported) {
		t.Fatalf("teardown = %v, want ErrVersioningUnsupported", err)
	}
	if _, ok := mem.Buckets[first.Provisioned.Bucket]; !ok {
		t.Fatal("the bucket went")
	}
	if rec, _, err := Get(ctx, s, "bab", "titogo"); err != nil || rec == nil || rec.Versioning == nil {
		t.Fatalf("record after the refusal: %+v, %v", rec, err)
	}
}

// The fake's restore copies an old version into a new current one and keeps
// every version; a status read matches the record only when the bucket is
// exactly what it asks for.
func TestMemRestoreKeepsEveryVersion(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner("eu-west-1")
	if _, err := p.EnsureBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureVersioning(ctx, "b", VersioningWant{KeepDays: 30}); err != nil {
		t.Fatal(err)
	}
	p.PutObject("b", "k", []byte("good"))
	p.PutObject("b", "k", []byte("garbage"))
	vs, _, err := p.ListVersions(ctx, "b", "k", "", 0)
	if err != nil || len(vs) != 2 || !vs[0].Current || vs[1].Current {
		t.Fatalf("versions: %+v, %v", vs, err)
	}
	if _, err := p.RestoreVersion(ctx, "b", "k", vs[1].VersionID); err != nil {
		t.Fatal(err)
	}
	if got := string(p.Buckets["b"]["k"]); got != "good" {
		t.Fatalf("current after restore = %q", got)
	}
	if after, _, _ := p.ListVersions(ctx, "b", "k", "", 0); len(after) != 3 {
		t.Fatalf("restore changed the history: %+v", after)
	}
	got, _ := p.ReadVersioning(ctx, "b")
	if !got.Matches(testVersioning(true, 30)) || got.Matches(testVersioning(true, 31)) || got.Matches(testVersioning(false, 30)) || got.Matches(nil) {
		t.Fatalf("Matches is wrong for %+v", got)
	}
}

// The versioning block is additive: release.PurgeApp's local struct ignores
// it, as it ignores the scanning and conversion blocks.
func TestPurgeGuardIgnoresVersioningBlock(t *testing.T) {
	ctx := context.Background()
	_, pub := testSealKeypair(t)
	relPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	backdated := time.Now().Add(-2 * release.TrashCooloff)

	t.Run("provisioned-plus-versioning-still-blocks", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		rotateFixture(t, s, pub, NewMemProvisioner("eu-west-1"))
		setVersioning(t, s, testVersioning(true, 30))
		if err := release.TrashApp(ctx, s, "bab", "titogo", "paul@keymail.dev", backdated); err != nil {
			t.Fatal(err)
		}
		if err := release.PurgeApp(ctx, s, relPub, "bab", "titogo", time.Now()); !errors.Is(err, release.ErrStoreProvisioned) {
			t.Fatalf("PurgeApp over provisioned+versioning = %v, want release.ErrStoreProvisioned", err)
		}
	})

	t.Run("versioning-alone-names-no-estate", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		declare(t, s, "bab", "titogo", "TITO_S3")
		setVersioning(t, s, testVersioning(true, 30))
		if err := release.TrashApp(ctx, s, "bab", "titogo", "paul@keymail.dev", backdated); err != nil {
			t.Fatal(err)
		}
		if err := release.PurgeApp(ctx, s, relPub, "bab", "titogo", time.Now()); err != nil {
			t.Fatalf("PurgeApp over a declared+versioning record: %v", err)
		}
		if _, _, err := s.Get(ctx, Key("bab", "titogo")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("store.json survived the purge: %v", err)
		}
	})
}
