package release

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Spec §8 "Evidence": a build promoted before the feature is accepted after
// `carlos releases authorize`.
func TestAuthorizeSignsTheShownDigest(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("one"))
	plan, err := PlanAuthorize(ctx, s, "bab", "km", "v1")
	if err != nil || plan.ManifestDigest != manifestDigestOf(t, s, "bab", "km", "v1") || plan.Artifacts[adoptPlatform].SHA256 == "" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if _, err := ReadPromotionRecord(ctx, s, pub, "bab", "km", "v1"); !errors.Is(err, ErrNoPromotionRecord) {
		t.Fatal("planning wrote a record")
	}
	already, err := RootSigner(priv).Authorize(ctx, s, plan, "ops@example.com")
	if err != nil || already {
		t.Fatalf("Authorize = %v, %v", already, err)
	}
	rec, err := ReadPromotionRecord(ctx, s, pub, "bab", "km", "v1")
	if err != nil || !rec.Authorized || rec.Channel != "" {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	if _, err := AuthorizedManifest(ctx, s, pub, "bab", "km", "v1"); err != nil {
		t.Fatal(err)
	}
}

// Review Focus 3.
func TestAuthorizeIsIdempotent(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, _ := testKeys(t)
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("one"))
	plan, _ := PlanAuthorize(ctx, s, "bab", "km", "v1")
	if _, err := RootSigner(priv).Authorize(ctx, s, plan, "a"); err != nil {
		t.Fatal(err)
	}
	already, err := RootSigner(priv).Authorize(ctx, s, plan, "a")
	if err != nil || !already {
		t.Fatalf("second authorize = %v, %v; want already", already, err)
	}
}

func TestAuthorizeRefusesAManifestThatChanged(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, _ := testKeys(t)
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("one"))
	plan, _ := PlanAuthorize(ctx, s, "bab", "km", "v1")
	if err := DeleteVersion(ctx, s, "bab", "km", "v1"); err != nil {
		t.Fatal(err)
	}
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("swapped"))
	if _, err := RootSigner(priv).Authorize(ctx, s, plan, "a"); !errors.Is(err, ErrAuthorizeChanged) {
		t.Fatalf("Authorize = %v; want ErrAuthorizeChanged", err)
	}
}

func TestAuthorizeIsRootOnly(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	root, pub := testKeys(t)
	seed, grant, _ := MintKeyGrant(root, "bab", "ci", []string{"canary"}, time.Hour)
	key, _ := ParseSigningKey(seed, "test")
	sg, err := ScopedSigner(key, grant, pub)
	if err != nil {
		t.Fatal(err)
	}
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("one"))
	plan, _ := PlanAuthorize(ctx, s, "bab", "km", "v1")
	if _, err := sg.Authorize(ctx, s, plan, "ci"); !errors.Is(err, ErrAuthorizeRootOnly) {
		t.Fatalf("scoped Authorize = %v; want ErrAuthorizeRootOnly", err)
	}
}

func TestAuthorizeReportsAStoreFailureAsItself(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("one"))
	plan, _ := PlanAuthorize(ctx, s, "bab", "km", "v1")

	// Wrap the store to fail on manifest Get only
	failStore := &failOnGetStore{Store: s, failKey: ManifestKey("bab", "km", "v1")}

	// Authorize should report the failure, not ErrAuthorizeChanged
	_, err := RootSigner(priv).Authorize(ctx, failStore, plan, "ops")
	if err == nil {
		t.Fatal("Authorize should fail when store Get fails")
	}
	if errors.Is(err, ErrAuthorizeChanged) {
		t.Fatal("Authorize should NOT wrap store failure as ErrAuthorizeChanged")
	}
	if !strings.Contains(err.Error(), "bucket unreachable") {
		t.Fatalf("error text should contain 'bucket unreachable', got: %v", err)
	}

	// Verify no record was written
	_, err = ReadPromotionRecord(ctx, s, pub, "bab", "km", "v1")
	if !errors.Is(err, ErrNoPromotionRecord) {
		t.Fatalf("record should not exist, got: %v", err)
	}
}

// failOnGetStore wraps a Store and returns an error for a specific key
type failOnGetStore struct {
	Store
	failKey string
}

func (fs *failOnGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == fs.failKey {
		return nil, "", errors.New("bucket unreachable")
	}
	return fs.Store.Get(ctx, key)
}
