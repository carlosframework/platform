package objstore

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The conversion block (media conversion spec §5.2, amendment A3).

func testConversionBlock() *Conversion {
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	return &Conversion{Incarnation: "0123456789abcdef0123456789abcdef", VerifiedAt: &at,
		Uploads: &Uploads{Origins: []string{"https://shop.example.com"}, CORSHash: "c0ffee", LifecycleHash: "beef",
			At: at, By: "member@example.com"}}
}

// The block's wire names are the brief's, and a record written before it
// existed decodes with none.
func TestConversionBlockWireNames(t *testing.T) {
	b, err := json.Marshal(testConversionBlock())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"incarnation":"0123456789abcdef0123456789abcdef","verified_at":"2026-11-17T09:00:00Z","uploads":{"origins":["https://shop.example.com"],"cors_hash":"c0ffee","lifecycle_hash":"beef","at":"2026-11-17T09:00:00Z","by":"member@example.com"}}`
	if string(b) != want {
		t.Fatalf("wire = %s\nwant   %s", b, want)
	}
	var rec Record
	if err := json.Unmarshal([]byte(`{"schema":1,"app":"titogo"}`), &rec); err != nil || rec.Conversion != nil {
		t.Fatalf("old record: %+v, %v", rec.Conversion, err)
	}
}

// The conversion block is additive: release.PurgeApp's local struct ignores
// it in both directions, exactly as TestPurgeGuardIgnoresScanningBlock asserts
// for the scanning block.
func TestPurgeGuardIgnoresConversionBlock(t *testing.T) {
	ctx := context.Background()
	_, pub := testSealKeypair(t)
	relPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	backdated := time.Now().Add(-2 * release.TrashCooloff)

	t.Run("provisioned-plus-conversion-still-blocks", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		p := NewMemProvisioner("eu-west-1")
		rotateFixture(t, s, pub, p)
		stored, etag, err := Get(ctx, s, "bab", "titogo")
		if err != nil || stored == nil {
			t.Fatalf("re-read: %+v, %v", stored, err)
		}
		stored.Conversion = testConversionBlock()
		if _, err := Put(ctx, s, "bab", "titogo", stored, etag); err != nil {
			t.Fatal(err)
		}
		if err := release.TrashApp(ctx, s, "bab", "titogo", "paul@keymail.dev", backdated); err != nil {
			t.Fatal(err)
		}
		err = release.PurgeApp(ctx, s, relPub, "bab", "titogo", time.Now())
		if !errors.Is(err, release.ErrStoreProvisioned) {
			t.Fatalf("PurgeApp over provisioned+conversion = %v, want release.ErrStoreProvisioned", err)
		}
	})

	t.Run("conversion-alone-names-no-estate", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		declare(t, s, "bab", "titogo", "TITO_S3")
		stored, etag, err := Get(ctx, s, "bab", "titogo")
		if err != nil || stored == nil {
			t.Fatalf("re-read: %+v, %v", stored, err)
		}
		stored.Conversion = testConversionBlock()
		if _, err := Put(ctx, s, "bab", "titogo", stored, etag); err != nil {
			t.Fatal(err)
		}
		if err := release.TrashApp(ctx, s, "bab", "titogo", "paul@keymail.dev", backdated); err != nil {
			t.Fatal(err)
		}
		if err := release.PurgeApp(ctx, s, relPub, "bab", "titogo", time.Now()); err != nil {
			t.Fatalf("PurgeApp over a declared+conversion record: %v", err)
		}
		if _, _, err := s.Get(ctx, Key("bab", "titogo")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("store.json survived the purge: %v", err)
		}
	})
}

// failingDeleteStore fails the FIRST Delete of failKeyOnce, then behaves
// normally: a teardown that dies after its destructive steps.
type failingDeleteStore struct {
	release.Store
	failKeyOnce string
}

func (f *failingDeleteStore) Delete(ctx context.Context, key string) error {
	if key != "" && key == f.failKeyOnce {
		f.failKeyOnce = ""
		return errors.New("injected: delete failed")
	}
	return f.Store.Delete(ctx, key)
}

// Fix round 2 (A3, Astra's P2): teardown never touches the conversion block.
// A teardown that destroys the bucket, the user and the delivered variables
// and then fails leaves the record standing; the uploads hashes in it are
// the only account of what the platform wrote, and they survive byte for
// byte. (The incarnation surviving is harmless under A3: the replacement
// bucket carries no tag, so the console verifies it afresh.)
func TestFailedTeardownKeepsTheConversionBlock(t *testing.T) {
	ctx := context.Background()
	_, pub := testSealKeypair(t)
	s := &failingDeleteStore{Store: release.NewDirStore(t.TempDir())}
	p := NewMemProvisioner("eu-west-1")
	rec := rotateFixture(t, s, pub, p)
	stored, etag, err := Get(ctx, s, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	stored.Conversion = testConversionBlock()
	if _, err := Put(ctx, s, "bab", "titogo", stored, etag); err != nil {
		t.Fatal(err)
	}

	s.failKeyOnce = ScanKey("bab", "titogo")
	if err := Teardown(ctx, s, p, nil, "bab", "titogo"); err == nil {
		t.Fatal("teardown: no error from the injected sidecar failure")
	}
	if _, ok := p.Buckets[rec.Provisioned.Bucket]; ok {
		t.Fatal("fixture: the bucket survived the teardown")
	}
	after, _, err := Get(ctx, s, "bab", "titogo")
	if err != nil || after == nil {
		t.Fatalf("record after the failed teardown: %+v, %v", after, err)
	}
	if !reflect.DeepEqual(after.Conversion, testConversionBlock()) {
		t.Fatalf("the failed teardown changed the conversion block:\n%+v\nwant\n%+v", after.Conversion, testConversionBlock())
	}
}
