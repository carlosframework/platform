package fleetstore

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestFleetStorageFake(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	a, err := f.EnsureFleetStorage(ctx, "fleet", "region")
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.EnsureFleetStorage(ctx, "fleet", "region")
	if err != nil || a != b {
		t.Fatal(b, err)
	}
	c, err := f.EnsureFleetStorage(ctx, "other", "region")
	if err != nil || a.Bucket == c.Bucket {
		t.Fatal(c, err)
	}
	if _, err = f.EnsureFleetStorage(ctx, "fleet", "other-region"); err == nil {
		t.Fatal("fleet region changed")
	}
	creds, err := f.FleetCredentials(ctx, "fleet")
	if err != nil || creds.ID != "" || len(creds.Secret) != 0 {
		t.Fatal(creds, err)
	}
	typ := reflect.TypeOf(a)
	if typ.NumField() != 2 {
		t.Fatal("storage metadata must contain only bucket and region")
	}
}
func TestFleetStorageFakeRotation(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	other, _ := f.RotateFleetCredentials(ctx, "other", "", nil)
	first, err := f.RotateFleetCredentials(ctx, "fleet", "", nil)
	if err != nil || first.ID == "" || len(first.Secret) == 0 {
		t.Fatal(first, err)
	}
	got, err := f.FleetCredentials(ctx, "fleet")
	if err != nil || got.ID != first.ID || len(got.Secret) != 0 {
		t.Fatal(got, err)
	}
	second, err := f.RotateFleetCredentials(ctx, "fleet", first.ID, []string{first.ID})
	if err != nil || second.ID == first.ID || reflect.DeepEqual(second.Secret, first.Secret) {
		t.Fatal(second, err)
	}
	f.DeleteKey("fleet", second.ID)
	third, err := f.RotateFleetCredentials(ctx, "fleet", first.ID, []string{first.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.keys["fleet"]) != 2 || !f.keys["fleet"][first.ID] || !f.keys["fleet"][third.ID] || f.keys["fleet"][second.ID] {
		t.Fatal(f.keys)
	}
	if len(f.keys["other"]) != 1 || !f.keys["other"][other.ID] {
		t.Fatal(f.keys)
	}
	if _, err = f.RotateFleetCredentials(ctx, "fleet", "unknown", []string{"unknown"}); err == nil {
		t.Fatal("unknown keep accepted")
	}
	if len(f.keys["fleet"]) != 2 || !f.keys["fleet"][first.ID] {
		t.Fatal(f.keys)
	}
}
func TestFleetCredentialsDoubleLostRotation(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	delivered, _ := f.RotateFleetCredentials(ctx, "fleet", "", nil)
	for i := 0; i < 2; i++ {
		lost, err := f.RotateFleetCredentials(ctx, "fleet", delivered.ID, []string{delivered.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.RotateFleetCredentials(ctx, "fleet", delivered.ID, []string{delivered.ID}); !errors.Is(err, ErrUnknownKeyLive) {
			t.Fatal("rotated past an unknown key", err)
		}
		f.DeleteKey("fleet", lost.ID)
		if len(f.keys["fleet"]) > 2 || !f.keys["fleet"][delivered.ID] {
			t.Fatal(f.keys)
		}
	}
	got, _ := f.FleetCredentials(ctx, "fleet")
	if len(got.Secret) != 0 {
		t.Fatal("secret recovered")
	}
}

// TestFleetCredentialsDeliveredGuard: a delivered key other than keep that is
// still live refuses rotation before anything is reaped or minted. Only
// its deletion (the operator's, in IAM) lets rotation continue.
func TestFleetCredentialsDeliveredGuard(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	k1, err := f.RotateFleetCredentials(ctx, "fleet", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := f.RotateFleetCredentials(ctx, "fleet", k1.ID, []string{k1.ID})
	if err != nil {
		t.Fatal(err)
	}
	minted := f.nextKey
	for _, delivered := range [][]string{{k1.ID, k2.ID}, {"gone-1", "gone-2", k2.ID, k1.ID}} {
		if _, err = f.RotateFleetCredentials(ctx, "fleet", k2.ID, delivered); !errors.Is(err, ErrDeliveredKeyStillLive) {
			t.Fatal("live delivered key not refused", delivered, err)
		}
		if f.nextKey != minted || len(f.keys["fleet"]) != 2 || !f.KeyLive("fleet", k1.ID) || !f.KeyLive("fleet", k2.ID) || f.latest["fleet"] != k2.ID {
			t.Fatal("refusal reaped or minted", f.keys)
		}
	}
	f.DeleteKey("fleet", k1.ID)
	k3, err := f.RotateFleetCredentials(ctx, "fleet", k2.ID, []string{k1.ID, k2.ID})
	if err != nil || k3.ID == k2.ID {
		t.Fatal(k3, err)
	}
	// A key nobody recorded delivering is kept too: no record proves that no
	// box holds it.
	if _, err := f.RotateFleetCredentials(ctx, "fleet", k2.ID, []string{k1.ID, k2.ID}); !errors.Is(err, ErrUnknownKeyLive) || !f.KeyLive("fleet", k3.ID) || !f.KeyLive("fleet", k2.ID) {
		t.Fatal("unknown key not refused", f.keys, err)
	}
}
