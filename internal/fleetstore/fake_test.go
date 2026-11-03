package fleetstore

import (
	"context"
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
	other, _ := f.RotateFleetCredentials(ctx, "other", "")
	first, err := f.RotateFleetCredentials(ctx, "fleet", "")
	if err != nil || first.ID == "" || len(first.Secret) == 0 {
		t.Fatal(first, err)
	}
	got, err := f.FleetCredentials(ctx, "fleet")
	if err != nil || got.ID != first.ID || len(got.Secret) != 0 {
		t.Fatal(got, err)
	}
	second, err := f.RotateFleetCredentials(ctx, "fleet", first.ID)
	if err != nil || second.ID == first.ID || reflect.DeepEqual(second.Secret, first.Secret) {
		t.Fatal(second, err)
	}
	third, err := f.RotateFleetCredentials(ctx, "fleet", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.keys["fleet"]) != 2 || !f.keys["fleet"][first.ID] || !f.keys["fleet"][third.ID] || f.keys["fleet"][second.ID] {
		t.Fatal(f.keys)
	}
	if len(f.keys["other"]) != 1 || !f.keys["other"][other.ID] {
		t.Fatal(f.keys)
	}
	if _, err = f.RotateFleetCredentials(ctx, "fleet", "unknown"); err == nil {
		t.Fatal("unknown keep accepted")
	}
	if len(f.keys["fleet"]) != 2 || !f.keys["fleet"][first.ID] {
		t.Fatal(f.keys)
	}
}
func TestFleetCredentialsDoubleLostRotation(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	delivered, _ := f.RotateFleetCredentials(ctx, "fleet", "")
	for i := 0; i < 2; i++ {
		if _, err := f.RotateFleetCredentials(ctx, "fleet", delivered.ID); err != nil {
			t.Fatal(err)
		}
		if len(f.keys["fleet"]) > 2 || !f.keys["fleet"][delivered.ID] {
			t.Fatal(f.keys)
		}
	}
	got, _ := f.FleetCredentials(ctx, "fleet")
	if len(got.Secret) != 0 {
		t.Fatal("secret recovered")
	}
}
