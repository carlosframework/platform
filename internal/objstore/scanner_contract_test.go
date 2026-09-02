package objstore

import (
	"context"
	"testing"
)

// scannerContract is run against every Scanner implementation. Idempotence is
// the property under test: every method is called twice and the second call
// must be a success, because the sweep re-runs after a half-failure at any
// point and a walk that only works once is not re-runnable.
func scannerContract(t *testing.T, s Scanner, bucket string) {
	t.Helper()
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if err := s.EnsureEnabled(ctx, bucket); err != nil {
			t.Fatalf("EnsureEnabled call %d: %v", i+1, err)
		}
	}

	// An object nobody has scanned has no verdict, and that is a state rather
	// than an error — the same idiom Get uses for an absent record.
	v, err := s.Verdict(ctx, bucket, "absent.txt", "etag-1")
	if err != nil {
		t.Fatalf("Verdict on an unscanned object: %v", err)
	}
	if v != VerdictUnknown {
		t.Fatalf("Verdict on an unscanned object = %q, want %q", v, VerdictUnknown)
	}

	for i := 0; i < 2; i++ {
		if _, _, err := s.Scan(ctx, bucket, "a.txt", "etag-1", 10); err != nil {
			t.Fatalf("Scan call %d: %v", i+1, err)
		}
	}

	// A verdict is bound to the bytes it judged. The same key at a different
	// etag has no verdict, so the sweep rescans rather than letting a
	// re-uploaded object inherit its predecessor's result.
	if v, err := s.Verdict(ctx, bucket, "a.txt", "etag-2"); err != nil || v != VerdictUnknown {
		t.Fatalf("Verdict at a changed etag = (%q, %v), want (%q, nil)", v, err, VerdictUnknown)
	}

	for i := 0; i < 2; i++ {
		if err := s.EnsureDisabled(ctx, bucket); err != nil {
			t.Fatalf("EnsureDisabled call %d: %v", i+1, err)
		}
	}
}

func TestMemScannerContract(t *testing.T) {
	scannerContract(t, NewMemScanner(), "carlos-store-tito-bab-titogo")
}

// The seeded-verdict path gets the same etag treatment as the scanned one, so
// a fixture cannot accidentally set up a verdict that outlives its bytes.
func TestMemScannerSeededVerdictIsETagBound(t *testing.T) {
	ctx := context.Background()
	s := NewMemScanner()
	s.Put("b", "k", "etag-1", VerdictInfected)

	if v, _ := s.Verdict(ctx, "b", "k", "etag-1"); v != VerdictInfected {
		t.Fatalf("same etag = %q, want %q", v, VerdictInfected)
	}
	if v, _ := s.Verdict(ctx, "b", "k", "etag-2"); v != VerdictUnknown {
		t.Fatalf("changed etag = %q, want %q", v, VerdictUnknown)
	}
}

// The failure hook arms exactly one failure, so a walk test can prove the
// sweep survives a mid-flight engine error and does not retry forever.
func TestMemScannerFailureIsOneShot(t *testing.T) {
	ctx := context.Background()
	s := NewMemScanner()
	s.Fail("EnsureEnabled", context.DeadlineExceeded)

	if err := s.EnsureEnabled(ctx, "b"); err == nil {
		t.Fatal("armed failure did not fire")
	}
	if err := s.EnsureEnabled(ctx, "b"); err != nil {
		t.Fatalf("failure fired twice: %v", err)
	}
}
