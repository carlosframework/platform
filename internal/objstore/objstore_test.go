package objstore

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestKey(t *testing.T) {
	if got := Key("bab", "titogo"); got != "apps/bab/titogo/store.json" {
		t.Fatalf("Key = %q", got)
	}
}

func TestValidEnvPrefix(t *testing.T) {
	for p, want := range map[string]bool{
		"TITO_S3": true, "CARLOS_STORE": true, "A": true,
		"tito": false, "1X": false, "": false, "_X": false,
		"TOO_LONG_" + string(make([]byte, 40)): false,
	} {
		if ValidEnvPrefix(p) != want {
			t.Errorf("ValidEnvPrefix(%q) != %v", p, want)
		}
	}
}

func TestEnvNames(t *testing.T) {
	b, r, e, ak, sk := EnvNames("TITO_S3")
	if b != "TITO_S3_BUCKET" || r != "TITO_S3_REGION" || e != "TITO_S3_ENDPOINT" ||
		ak != "TITO_S3_ACCESS_KEY" || sk != "TITO_S3_SECRET_KEY" {
		t.Fatalf("EnvNames = %q %q %q %q %q", b, r, e, ak, sk)
	}
}

func TestGetAbsentIsNilNil(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec, etag, err := Get(context.Background(), s, "bab", "titogo")
	if rec != nil || etag != "" || err != nil {
		t.Fatalf("absent: rec=%v etag=%q err=%v", rec, etag, err)
	}
}

func TestPutGetRoundTripAndCAS(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := &Record{App: "titogo", Declared: &Declared{EnvPrefix: "TITO_S3"}}
	etag, err := Put(ctx, s, "bab", "titogo", rec, "")
	if err != nil {
		t.Fatal(err)
	}
	got, gotTag, err := Get(ctx, s, "bab", "titogo")
	if err != nil || got == nil || got.Schema != Schema || got.Declared.EnvPrefix != "TITO_S3" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if gotTag != etag {
		t.Fatalf("etag mismatch %q vs %q", gotTag, etag)
	}
	// create-only Put on an existing record loses
	if _, err := Put(ctx, s, "bab", "titogo", rec, ""); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("create-only over existing: %v", err)
	}
	// stale etag loses
	rec.Grant = &GrantBlock{Backend: "aws"}
	if _, err := Put(ctx, s, "bab", "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := Put(ctx, s, "bab", "titogo", rec, etag); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("stale etag: %v", err)
	}
}
