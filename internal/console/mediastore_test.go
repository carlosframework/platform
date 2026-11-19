package console

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/storecfg"
)

const mediaTestAccountID = "123456789012"

// mediaStoreFixture is storeArmed plus a storecfg.Fake and the deployment's
// account id.
func mediaStoreFixture(t *testing.T, code string) (*consoleFixture, *objstore.MemProvisioner, *storecfg.Fake, string) {
	t.Helper()
	fx, prov, token, _ := storeArmed(t, code)
	buckets := storecfg.NewFake()
	fx.srv.cfg.StoreConversion = true
	fx.srv.cfg.StoreBuckets = buckets
	fx.srv.cfg.StoreAccountID = mediaTestAccountID
	return fx, prov, buckets, token
}

// grantedMediaStore is mediaStoreFixture with the app's store granted and a
// bucket that passes every check.
func grantedMediaStore(t *testing.T, code string) (*consoleFixture, *objstore.MemProvisioner, *storecfg.Fake, string) {
	t.Helper()
	fx, prov, buckets, token := mediaStoreFixture(t, code)
	grantStore(t, fx, token)
	buckets.Facts[mediaMintedName(fx)] = goodBucket()
	return fx, prov, buckets, token
}

func mediaMintedName(fx *consoleFixture) string {
	return objstore.MintedBucketIn(fx.srv.cfg.StoreDeployment, fx.sqid, "titogo", "")
}

func mediaAcct(fx *consoleFixture) *Account { return &Account{ID: OpsAccountID, Sqid: fx.sqid} }

// goodBucket is a bucket that passes every check.
func goodBucket() storecfg.Facts {
	return storecfg.Facts{Owner: mediaTestAccountID, Region: "eu-west-1", Encryption: "AES256"}
}

// rawStoreRecord is the record's exact bytes and ETag, to prove a refusal
// wrote nothing.
func rawStoreRecord(t *testing.T, fx *consoleFixture) ([]byte, string) {
	t.Helper()
	b, etag, err := fx.srv.cfg.Releases.Get(context.Background(), objstore.Key(fx.sqid, "titogo"))
	if err != nil {
		t.Fatalf("read store.json: %v", err)
	}
	return b, etag
}

func eligible(t *testing.T, fx *consoleFixture) (*objstore.Record, string, string, error) {
	t.Helper()
	defer fx.srv.storeWalks.lock(fx.sqid, "titogo", "")()
	return fx.srv.mediaStoreEligible(context.Background(), mediaAcct(fx), "titogo")
}

func bucketTag(fx *consoleFixture, buckets *storecfg.Fake) string {
	return buckets.Tags[mediaMintedName(fx)][storecfg.IncarnationTag]
}

func TestEligibleNoStore(t *testing.T) {
	fx, _, buckets, token := mediaStoreFixture(t, "code-media-nostore")
	if _, code, _, err := eligible(t, fx); err != nil || code != "no_store" {
		t.Fatalf("no record: code %q, %v; want no_store", code, err)
	}
	declareStore(t, fx, token)
	if _, code, _, err := eligible(t, fx); err != nil || code != "no_store" {
		t.Fatalf("declared only: code %q, %v; want no_store", code, err)
	}
	if len(buckets.Calls) != 0 {
		t.Fatalf("no_store touched the bucket: %v", buckets.Calls)
	}
}

// A3: a store whose bucket the platform itself just created gets no
// shortcut. Its first media use verifies it, tags the bucket and records
// the incarnation; the next call reads the tag, finds it matches, and reads
// nothing else.
func TestEligibleVerifiesOnceAndRecords(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-verify")
	if rec := storedRecord(t, fx, "titogo"); rec.Conversion != nil {
		t.Fatalf("a grant recorded conversion provenance: %+v", rec.Conversion)
	}
	at := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	fx.srv.opNow = func() time.Time { return at }

	rec, code, check, err := eligible(t, fx)
	if err != nil || code != "" || check != "" {
		t.Fatalf("first check: %q %q %v", code, check, err)
	}
	c := rec.Conversion
	if c == nil || c.VerifiedAt == nil || !c.VerifiedAt.Equal(at) || !storecfg.ValidIncarnation(c.Incarnation) {
		t.Fatalf("conversion = %+v", c)
	}
	if got := bucketTag(fx, buckets); got != c.Incarnation {
		t.Fatalf("bucket tag = %q, record %q", got, c.Incarnation)
	}
	stored := storedRecord(t, fx, "titogo")
	if stored.Conversion == nil || stored.Conversion.Incarnation != c.Incarnation || stored.Provisioned == nil ||
		stored.Provisioned.KeyID != rec.Provisioned.KeyID {
		t.Fatalf("stored = %+v / %+v", stored.Conversion, stored.Provisioned)
	}

	// The next call trusts the record because the tag agrees: no Inspect,
	// same incarnation, even though the bucket's settings have since moved.
	buckets.Facts[mediaMintedName(fx)] = storecfg.Facts{Encryption: "aws:kms"}
	rec2, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("second call: %q %v", code, err)
	}
	if rec2.Conversion.Incarnation != c.Incarnation {
		t.Fatalf("incarnation changed on the second call: %q -> %q", c.Incarnation, rec2.Conversion.Incarnation)
	}
	if n := buckets.CallCount("Inspect"); n != 1 {
		t.Fatalf("Inspect calls = %d, want 1", n)
	}
	if n := buckets.CallCount("BucketTags"); n < 2 {
		t.Fatalf("BucketTags calls = %d: every call must read the tag", n)
	}
}

// A bucket made again under the same name carries no tag. The record still
// holds the old block (no teardown, nothing cleared), and the store is
// verified again with a new incarnation all the same.
func TestRecreatedBucketIsVerifiedAgain(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-recreated")
	first, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("first: %q %v", code, err)
	}
	name := mediaMintedName(fx)
	buckets.DropBucket(name)
	buckets.Facts[name] = goodBucket()
	if storedRecord(t, fx, "titogo").Conversion.Incarnation != first.Conversion.Incarnation {
		t.Fatal("fixture: the record's block changed")
	}

	second, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("recreated: %q %v", code, err)
	}
	if second.Conversion.Incarnation == first.Conversion.Incarnation {
		t.Fatalf("the recreated bucket inherited incarnation %q", first.Conversion.Incarnation)
	}
	if n := buckets.CallCount("Inspect"); n != 2 {
		t.Fatalf("Inspect calls = %d, want 2 (the recreated bucket is checked)", n)
	}
	if got := bucketTag(fx, buckets); got != second.Conversion.Incarnation {
		t.Fatalf("tag = %q, record %q", got, second.Conversion.Incarnation)
	}
}

// A tag that differs from the record is not trusted: the store is verified
// again and gets a fresh incarnation, neither the record's nor the tag's.
func TestTagMismatchVerifiesAgain(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-mismatch")
	first, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("first: %q %v", code, err)
	}
	const other = "fedcba9876543210fedcba9876543210"
	buckets.Tags[mediaMintedName(fx)][storecfg.IncarnationTag] = other

	second, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("mismatch: %q %v", code, err)
	}
	if inc := second.Conversion.Incarnation; inc == first.Conversion.Incarnation || inc == other {
		t.Fatalf("incarnation %q after a mismatch (record had %q, tag %q)", inc, first.Conversion.Incarnation, other)
	}
	if n := buckets.CallCount("Inspect"); n != 2 {
		t.Fatalf("Inspect calls = %d, want 2", n)
	}

	// A mismatching bucket that no longer passes is refused, and the old
	// record is not accepted in its place.
	buckets.Tags[mediaMintedName(fx)][storecfg.IncarnationTag] = other
	versioned := goodBucket()
	versioned.Versioning = "Enabled"
	buckets.Facts[mediaMintedName(fx)] = versioned
	if _, code, check, err := eligible(t, fx); err != nil || code != "store_unverified" || check != "versioning" {
		t.Fatalf("mismatch on a versioned bucket: %q %q %v", code, check, err)
	}
}

// The tag write keeps the bucket's other tags.
func TestEligibleKeepsTheBucketsOtherTags(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-tags")
	name := mediaMintedName(fx)
	buckets.Tags[name] = map[string]string{"cost-centre": "shop", "team": "web"}
	rec, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("eligible: %q %v", code, err)
	}
	got := buckets.Tags[name]
	if len(got) != 3 || got["cost-centre"] != "shop" || got["team"] != "web" || got[storecfg.IncarnationTag] != rec.Conversion.Incarnation {
		t.Fatalf("tags after verification = %v", got)
	}
}

// A failed tag write, or tags that cannot be read, leave the store
// ineligible with the record unchanged; the next call checks again.
func TestFailedTagWriteLeavesStoreIneligible(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-tagfail")
	before, beforeTag := rawStoreRecord(t, fx)
	buckets.Fail["PutBucketTags"] = errors.New("injected: tagging denied")
	if _, code, _, err := eligible(t, fx); err == nil || code != "" {
		t.Fatalf("failed tag write: code %q, err %v; want an error and no code", code, err)
	}
	if after, afterTag := rawStoreRecord(t, fx); afterTag != beforeTag || !bytes.Equal(after, before) {
		t.Fatalf("a failed tag write changed the record:\n%s\n->\n%s", before, after)
	}
	if got := bucketTag(fx, buckets); got != "" {
		t.Fatalf("tag = %q after a failed write", got)
	}

	rec, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("retry: %q %v", code, err)
	}
	if n := buckets.CallCount("Inspect"); n != 2 {
		t.Fatalf("Inspect calls = %d, want 2", n)
	}

	// Verified now; tags that cannot be read are not an untagged bucket and
	// not a match either. The store is not eligible.
	buckets.Fail["BucketTags"] = errors.New("injected: throttled")
	if _, code, _, err := eligible(t, fx); err == nil || code != "" {
		t.Fatalf("unreadable tags: code %q, err %v", code, err)
	}
	buckets.Fail["BucketTags"] = storecfg.ErrTagsUnsupported
	if _, _, _, err := eligible(t, fx); !errors.Is(err, storecfg.ErrTagsUnsupported) {
		t.Fatalf("backend without tags: %v", err)
	}
	if storedRecord(t, fx, "titogo").Conversion.Incarnation != rec.Conversion.Incarnation {
		t.Fatal("a tag read failure changed the record")
	}
}

// A store that already carries the platform's own uploads rules (recorded
// in an Uploads block) passes, and the pass keeps that block.
func TestEligibleKeepsUploads(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-keep-uploads")
	origins := []string{"https://shop.example.com"}
	f := goodBucket()
	f.CORS, f.Lifecycle = storecfg.UploadsCORS(origins), storecfg.UploadsLifecycle()
	buckets.Facts[mediaMintedName(fx)] = f
	up := &objstore.Uploads{Origins: origins, CORSHash: storecfg.Hash(f.CORS), LifecycleHash: storecfg.Hash(f.Lifecycle),
		At: time.Now().UTC().Truncate(time.Second), By: "alice@keymail.dev"}
	rec, etag, err := objstore.Get(context.Background(), fx.srv.cfg.Releases, fx.sqid, "titogo")
	if err != nil {
		t.Fatal(err)
	}
	stale := "0123456789abcdef0123456789abcdef"
	at := time.Now().UTC()
	rec.Conversion = &objstore.Conversion{Incarnation: stale, VerifiedAt: &at, Uploads: up}
	if _, err := objstore.Put(context.Background(), fx.srv.cfg.Releases, fx.sqid, "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}

	got, code, check, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("store with our uploads rules: %q %q %v", code, check, err)
	}
	c := storedRecord(t, fx, "titogo").Conversion
	if c == nil || c.VerifiedAt == nil || c.Uploads == nil || c.Uploads.CORSHash != up.CORSHash ||
		c.Uploads.LifecycleHash != up.LifecycleHash || !c.Uploads.At.Equal(up.At) || c.Uploads.By != up.By {
		t.Fatalf("stored conversion = %+v", c)
	}
	if c.Incarnation == stale || c.Incarnation != got.Conversion.Incarnation {
		t.Fatalf("incarnation = %q, want a new one (the bucket carried no tag)", c.Incarnation)
	}
}

// Every refusal and every failure to find out leaves the record byte for
// byte as it was, tags nothing, and the next call checks again.
func TestEligibleRefusalWritesNothing(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-refuse")
	name := mediaMintedName(fx)
	before, beforeTag := rawStoreRecord(t, fx)
	unchanged := func(t *testing.T) {
		t.Helper()
		after, afterTag := rawStoreRecord(t, fx)
		if afterTag != beforeTag || !bytes.Equal(after, before) {
			t.Fatalf("the record changed:\n%s\n->\n%s", before, after)
		}
		if n := buckets.CallCount("PutBucketTags"); n != 0 {
			t.Fatalf("a refusal tagged the bucket (%d writes)", n)
		}
	}

	versioned := goodBucket()
	versioned.Versioning = "Enabled"
	buckets.Facts[name] = versioned
	for i := 0; i < 2; i++ {
		rec, code, check, err := eligible(t, fx)
		if err != nil || code != "store_unverified" || check != "versioning" {
			t.Fatalf("versioned bucket, call %d: %q %q %v", i, code, check, err)
		}
		if rec == nil || rec.Conversion != nil {
			t.Fatalf("refusal answered %+v", rec)
		}
		unchanged(t)
	}
	if n := buckets.CallCount("Inspect"); n != 2 {
		t.Fatalf("Inspect calls = %d, want 2 (a refusal is checked again)", n)
	}

	t.Run("unset-account", func(t *testing.T) {
		buckets.Facts[name] = goodBucket()
		fx.srv.cfg.StoreAccountID = ""
		defer func() { fx.srv.cfg.StoreAccountID = mediaTestAccountID }()
		if _, code, check, err := eligible(t, fx); err != nil || code != "store_unverified" || check != "owner" {
			t.Fatalf("no account id: %q %q %v", code, check, err)
		}
		unchanged(t)
	})

	t.Run("inspect-error", func(t *testing.T) {
		buckets.Facts[name] = goodBucket()
		buckets.Fail["Inspect"] = errors.New("injected: throttled")
		if _, code, _, err := eligible(t, fx); err == nil || code != "" {
			t.Fatalf("inspect error: code %q, err %v; want an error and no code", code, err)
		}
		unchanged(t)
	})

	t.Run("no-buckets", func(t *testing.T) {
		fx.srv.cfg.StoreBuckets = nil
		defer func() { fx.srv.cfg.StoreBuckets = buckets }()
		if _, _, _, err := eligible(t, fx); !errors.Is(err, errStoreBucketsUnset) {
			t.Fatalf("no StoreBuckets: %v", err)
		}
		unchanged(t)
	})

	t.Run("lost-record-write", func(t *testing.T) {
		buckets.Facts[name] = goodBucket()
		fx.srv.cfg.StoreBuckets = racingBuckets{Buckets: buckets, race: func() {
			// Another door writes the record while the bucket is inspected.
			rec, etag, err := objstore.Get(context.Background(), fx.srv.cfg.Releases, fx.sqid, "titogo")
			if err != nil {
				t.Fatal(err)
			}
			rec.Declared.By = "someone-else@example.com"
			if _, err := objstore.Put(context.Background(), fx.srv.cfg.Releases, fx.sqid, "titogo", rec, etag); err != nil {
				t.Fatal(err)
			}
		}}
		defer func() { fx.srv.cfg.StoreBuckets = buckets }()
		if _, code, _, err := eligible(t, fx); err == nil || code != "" {
			t.Fatalf("lost write: code %q, err %v; want an error", code, err)
		}
		if c := storedRecord(t, fx, "titogo"); c.Conversion != nil || c.Declared.By != "someone-else@example.com" {
			t.Fatalf("after a lost write: %+v, declared by %q", c.Conversion, c.Declared.By)
		}
		// The bucket was tagged before the record write lost; the next call
		// finds a tag the record does not hold, and checks again.
		if _, code, _, err := eligible(t, fx); err != nil || code != "" {
			t.Fatalf("after a lost write, retry: %q %v", code, err)
		}
	})
}

type racingBuckets struct {
	storecfg.Buckets
	race func()
}

func (r racingBuckets) Inspect(ctx context.Context, bucket string) (storecfg.Facts, error) {
	r.race()
	return r.Buckets.Inspect(ctx, bucket)
}

// The checks run in Verify's order through the console: SSE-KMS first, then,
// once that is fixed, a foreign policy, then eligible.
func TestEligibleRefusesKMSThenPolicy(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-kms-policy")
	name := mediaMintedName(fx)
	kms := goodBucket()
	kms.Encryption, kms.HasPolicy = "aws:kms", true
	buckets.Facts[name] = kms
	if _, code, check, err := eligible(t, fx); err != nil || code != "store_unverified" || check != "encryption" {
		t.Fatalf("SSE-KMS bucket: %q %q %v", code, check, err)
	}
	policy := goodBucket()
	policy.HasPolicy = true
	buckets.Facts[name] = policy
	if _, code, check, err := eligible(t, fx); err != nil || code != "store_unverified" || check != "policy" {
		t.Fatalf("foreign policy: %q %q %v", code, check, err)
	}
	if storedRecord(t, fx, "titogo").Conversion != nil {
		t.Fatal("a refused store recorded a verification")
	}
	buckets.Facts[name] = goodBucket()
	if _, code, check, err := eligible(t, fx); err != nil || code != "" {
		t.Fatalf("fixed bucket: %q %q %v", code, check, err)
	}
}

// The name check reaches the console: an operator adopts a bucket that is
// not the name this deployment mints; every other fact is good, and the
// store is refused for its name with nothing written.
func TestEligibleRefusesAnAdoptedName(t *testing.T) {
	fx, _, buckets, token := mediaStoreFixture(t, "code-media-adopted")
	declareStore(t, fx, token)
	const adopted = "shop-uploads"
	if status, out := postJSON(t, storeURL(fx, "titogo")+"/grant", map[string]any{"bucket": adopted}, token); status != http.StatusOK {
		t.Fatalf("grant with adopt = %d %v", status, out)
	}
	rec := storedRecord(t, fx, "titogo")
	if rec.Provisioned == nil || rec.Provisioned.Bucket != adopted || rec.Conversion != nil {
		t.Fatalf("fixture: provisioned %+v, conversion %+v", rec.Provisioned, rec.Conversion)
	}
	buckets.Facts[adopted] = goodBucket()
	before, beforeTag := rawStoreRecord(t, fx)
	if _, code, check, err := eligible(t, fx); err != nil || code != "store_unverified" || check != "name" {
		t.Fatalf("adopted bucket: %q %q %v; want store_unverified name", code, check, err)
	}
	if after, afterTag := rawStoreRecord(t, fx); afterTag != beforeTag || !bytes.Equal(after, before) {
		t.Fatalf("the refusal wrote the record:\n%s\n->\n%s", before, after)
	}
}

// Teardown deletes the record, so the store made again under the same app is
// a new incarnation.
func TestRecreatedStoreHasANewIncarnation(t *testing.T) {
	fx, prov, buckets, token := grantedMediaStore(t, "code-media-recreate")
	first, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("first store: %q %v", code, err)
	}
	func() {
		defer fx.srv.storeWalks.lock(fx.sqid, "titogo", "")()
		if err := objstore.Teardown(context.Background(), fx.srv.cfg.Releases, prov, nil, fx.sqid, "titogo"); err != nil {
			t.Fatalf("teardown: %v", err)
		}
	}()
	buckets.DropBucket(mediaMintedName(fx))
	if _, code, _, err := eligible(t, fx); err != nil || code != "no_store" {
		t.Fatalf("after teardown: %q %v", code, err)
	}
	grantStore(t, fx, token)
	buckets.Facts[mediaMintedName(fx)] = goodBucket()
	second, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("second store: %q %v", code, err)
	}
	if second.Conversion.Incarnation == first.Conversion.Incarnation {
		t.Fatalf("incarnation %q survived a teardown", first.Conversion.Incarnation)
	}
}

// failDeleteOnce fails the first Delete of key: a teardown that dies after
// its destructive steps (bucket, user and delivered variables gone).
type failDeleteOnce struct {
	release.Store
	key string
}

func (f *failDeleteOnce) Delete(ctx context.Context, key string) error {
	if key == f.key {
		f.key = ""
		return errors.New("injected: delete failed")
	}
	return f.Store.Delete(ctx, key)
}

// Astra's P1 and P2 together. A store with uploads enabled is torn down; the
// teardown fails at the scan sidecar, after the bucket is gone, and the
// record stands with its whole conversion block: the uploads hashes are
// kept. The grant that follows makes a replacement bucket, which carries no
// tag, so the console verifies it afresh with a new incarnation and still
// carries the hashes.
func TestFailedTeardownKeepsUploadsAndTheReplacementIsVerified(t *testing.T) {
	fx, prov, buckets, token := grantedMediaStore(t, "code-media-interrupted")
	origins := []string{"https://shop.example.com"}
	name := mediaMintedName(fx)
	f := goodBucket()
	f.CORS, f.Lifecycle = storecfg.UploadsCORS(origins), storecfg.UploadsLifecycle()
	buckets.Facts[name] = f
	rec, etag, err := objstore.Get(context.Background(), fx.srv.cfg.Releases, fx.sqid, "titogo")
	if err != nil {
		t.Fatal(err)
	}
	up := &objstore.Uploads{Origins: origins, CORSHash: storecfg.Hash(f.CORS), LifecycleHash: storecfg.Hash(f.Lifecycle),
		At: time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC), By: "alice@keymail.dev"}
	rec.Conversion = &objstore.Conversion{Incarnation: "0123456789abcdef0123456789abcdef", Uploads: up}
	if _, err := objstore.Put(context.Background(), fx.srv.cfg.Releases, fx.sqid, "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}
	first, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("fixture: %q %v", code, err)
	}

	func() {
		defer fx.srv.storeWalks.lock(fx.sqid, "titogo", "")()
		s := &failDeleteOnce{Store: fx.srv.cfg.Releases, key: objstore.ScanKey(fx.sqid, "titogo")}
		if err := objstore.Teardown(context.Background(), s, prov, nil, fx.sqid, "titogo"); err == nil {
			t.Fatal("teardown: no error from the injected failure")
		}
	}()
	buckets.DropBucket(name) // the teardown deleted it
	half := storedRecord(t, fx, "titogo")
	if half == nil || half.Provisioned == nil || half.Conversion == nil || half.Conversion.Uploads == nil ||
		half.Conversion.Uploads.CORSHash != up.CORSHash || half.Conversion.Uploads.LifecycleHash != up.LifecycleHash {
		t.Fatalf("after the failed teardown: %+v", half)
	}

	if status, out := postJSON(t, storeURL(fx, "titogo")+"/grant", map[string]any{}, token); status != http.StatusOK {
		t.Fatalf("regrant = %d %v", status, out)
	}
	buckets.Facts[name] = goodBucket()
	second, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("replacement store: %q %v", code, err)
	}
	c := second.Conversion
	if c.Incarnation == first.Conversion.Incarnation || c.VerifiedAt == nil || c.Uploads == nil || c.Uploads.CORSHash != up.CORSHash {
		t.Fatalf("replacement conversion = %+v, first incarnation %q", c, first.Conversion.Incarnation)
	}
	if got := bucketTag(fx, buckets); got != c.Incarnation {
		t.Fatalf("replacement tag = %q, record %q", got, c.Incarnation)
	}
}

// Dispatch's view (mediajobs.StoreGuard.Current, wired by Task 5) is the
// same check: it reads the tag, verifies a recreated bucket afresh, and
// answers no incarnation for a store that is not eligible.
func TestMediaStoreFactsIsTheSameCheck(t *testing.T) {
	fx, _, buckets, _ := grantedMediaStore(t, "code-media-facts")
	ctx := context.Background()
	facts := func() (string, bool, error) {
		defer fx.srv.storeWalks.lock(fx.sqid, "titogo", "")()
		f, err := fx.srv.mediaStoreFacts(ctx, fx.sqid, "titogo")
		return f.Incarnation, f.Exists, err
	}
	first, code, _, err := eligible(t, fx)
	if err != nil || code != "" {
		t.Fatalf("door: %q %v", code, err)
	}
	if inc, exists, err := facts(); err != nil || !exists || inc != first.Conversion.Incarnation {
		t.Fatalf("dispatch on a verified store: %q %v %v", inc, exists, err)
	}

	name := mediaMintedName(fx)
	buckets.DropBucket(name)
	buckets.Facts[name] = goodBucket()
	inc, exists, err := facts()
	if err != nil || !exists || inc == "" || inc == first.Conversion.Incarnation {
		t.Fatalf("dispatch on a recreated bucket: %q %v %v; want a fresh incarnation", inc, exists, err)
	}

	buckets.DropBucket(name)
	versioned := goodBucket()
	versioned.Versioning = "Enabled"
	buckets.Facts[name] = versioned
	if inc, exists, err := facts(); err != nil || !exists || inc != "" {
		t.Fatalf("dispatch on an unverifiable store: %q %v %v; want no incarnation", inc, exists, err)
	}

	buckets.Fail["BucketTags"] = errors.New("injected")
	if _, _, err := facts(); err == nil {
		t.Fatal("dispatch on unreadable tags answered no error")
	}
}
