package registry

import (
	"errors"
	"testing"
)

const (
	secretsPubA = "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"
	secretsFPA  = "fp-aaaaaaaaaaaaaaaa"
	secretsFPB  = "fp-bbbbbbbbbbbbbbbb"
)

func TestFleetSecretsKeyRoundTrips(t *testing.T) {
	reg := openTestRegistry(t)
	if _, err := reg.CreateFleet(Fleet{Name: "home", Account: "bab", Bucket: "home-data", CreatedAt: 1700000000}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPA, "paul@example.com", 1700000100); err != nil {
		t.Fatal(err)
	}
	want := Fleet{
		Name: "home", Account: "bab", Bucket: "home-data", CreatedAt: 1700000000,
		SecretsPub: secretsPubA, SecretsKeyFP: secretsFPA, SecretsKeySetAt: 1700000100, SecretsKeySetBy: "paul@example.com",
	}
	got, err := reg.GetFleet("home")
	if err != nil || got == nil || *got != want {
		t.Fatalf("GetFleet = %+v, %v; want %+v", got, err, want)
	}
	list, err := reg.ListFleets()
	if err != nil || len(list) != 1 || list[0] != want {
		t.Fatalf("ListFleets = %+v, %v; want [%+v]", list, err, want)
	}
	// A fleet's own writers never clear the key.
	if err := reg.UpsertFleet(Fleet{Name: "home", Account: "bab", Bucket: "home-data2"}); err != nil {
		t.Fatal(err)
	}
	if created, err := reg.CreateFleet(Fleet{Name: "home", Account: "bab", Bucket: "x"}); err != nil || created {
		t.Fatalf("CreateFleet over an existing fleet = %v, %v", created, err)
	}
	got, _ = reg.GetFleet("home")
	if got == nil || got.SecretsPub != secretsPubA || got.SecretsKeyFP != secretsFPA || got.SecretsKeySetAt != 1700000100 || got.SecretsKeySetBy != "paul@example.com" {
		t.Fatalf("key columns after UpsertFleet/CreateFleet = %+v", got)
	}
	if err := reg.SetFleetSecretsKey("nope", secretsPubA, secretsFPB, "p", 1); err == nil {
		t.Fatal("SetFleetSecretsKey on a missing fleet: want error")
	}
}

func TestFleetSecretsKeyIsUniqueAcrossFleets(t *testing.T) {
	reg := openTestRegistry(t)
	for _, f := range []Fleet{
		{Name: "home", Account: "bab", Bucket: "home-data"},
		{Name: "away", Account: "zzz", Bucket: "away-data"},
	} {
		if _, err := reg.CreateFleet(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPA, "p", 1); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetSecretsKey("away", secretsPubA, secretsFPA, "p", 2); !errors.Is(err, ErrFleetKeyInUse) {
		t.Fatalf("same fingerprint on another fleet = %v, want ErrFleetKeyInUse", err)
	}
	if got, _ := reg.GetFleet("away"); got == nil || got.SecretsKeyFP != "" || got.SecretsPub != "" {
		t.Fatalf("the refused fleet took the key: %+v", got)
	}
	// The same fingerprint on its own fleet is a re-set, not a clash.
	if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPA, "q", 3); err != nil {
		t.Fatalf("re-set on the owning fleet: %v", err)
	}
	// Fleets without a key never collide on the empty fingerprint.
	if _, err := reg.CreateFleet(Fleet{Name: "third", Account: "bab", Bucket: "third-data"}); err != nil {
		t.Fatal(err)
	}
}

func TestFleetSecretsKeyOverRemote(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	for _, f := range []Fleet{
		{Name: "home", Account: "bab", Bucket: "home-data"},
		{Name: "away", Account: "zzz", Bucket: "away-data"},
	} {
		if _, err := r.CreateFleet(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.SetFleetSecretsKey("home", secretsPubA, secretsFPA, "p", 1); err != nil {
		t.Fatal(err)
	}
	got, err := r.GetFleet("home")
	if err != nil || got == nil || got.SecretsPub != secretsPubA || got.SecretsKeyFP != secretsFPA || got.SecretsKeySetAt != 1 || got.SecretsKeySetBy != "p" {
		t.Fatalf("GetFleet over remote = %+v, %v", got, err)
	}
	if err := r.SetFleetSecretsKey("away", secretsPubA, secretsFPA, "p", 2); !errors.Is(err, ErrFleetKeyInUse) {
		t.Fatalf("duplicate fingerprint over remote = %v, want ErrFleetKeyInUse", err)
	}
}

// TestFleetSecretsKeyPubAndFPTravelTogether: a public key with no fingerprint,
// or a fingerprint with no key, is refused and changes nothing, locally and
// over the remote transport. Both empty is the one way to clear.
func TestFleetSecretsKeyPubAndFPTravelTogether(t *testing.T) {
	local := openTestRegistry(t)
	remote, _ := remoteTestRegistry(t)
	for name, reg := range map[string]*Registry{"local": local, "remote": remote} {
		if _, err := reg.CreateFleet(Fleet{Name: "home", Account: "bab", Bucket: "home-data"}); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPA, "p", 1); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, c := range []struct{ what, pub, fp string }{
			{"a key with no fingerprint", secretsPubA, ""},
			{"a fingerprint with no key", "", secretsFPB},
		} {
			if err := reg.SetFleetSecretsKey("home", c.pub, c.fp, "q", 2); err == nil {
				t.Errorf("%s: %s = nil, want an error", name, c.what)
			}
			got, _ := reg.GetFleet("home")
			if got == nil || got.SecretsPub != secretsPubA || got.SecretsKeyFP != secretsFPA || got.SecretsKeySetBy != "p" {
				t.Errorf("%s: after %s the row is %+v, want the first key untouched", name, c.what, got)
			}
		}
		if err := reg.SetFleetSecretsKey("home", "", "", "q", 3); err != nil {
			t.Errorf("%s: clearing both = %v, want nil", name, err)
		}
	}
}

// TestFleetSecretsKeyReplacedKeyStaysReserved: spec §2.1 I1. A fleet's boxes
// keep the private half of every key the fleet ever registered, so replacing
// a key must not release its fingerprint to another fleet: fleet home of bab
// registers K, replaces it with K2 (and clears it), and fleet away of another
// account registering K is still refused, locally and over the remote
// transport. home may take its own earlier key back.
func TestFleetSecretsKeyReplacedKeyStaysReserved(t *testing.T) {
	local := openTestRegistry(t)
	remote, _ := remoteTestRegistry(t)
	for name, reg := range map[string]*Registry{"local": local, "remote": remote} {
		for _, f := range []Fleet{
			{Name: "home", Account: "bab", Bucket: "home-data"},
			{Name: "away", Account: "zzz", Bucket: "away-data"},
		} {
			if _, err := reg.CreateFleet(f); err != nil {
				t.Fatal(err)
			}
		}
		if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPA, "p", 1); err != nil {
			t.Fatalf("%s: home registers K: %v", name, err)
		}
		if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPB, "p", 2); err != nil {
			t.Fatalf("%s: home replaces K with K2: %v", name, err)
		}
		if err := reg.SetFleetSecretsKey("away", secretsPubA, secretsFPA, "z", 3); !errors.Is(err, ErrFleetKeyInUse) {
			t.Fatalf("%s: away registers home's replaced key = %v, want ErrFleetKeyInUse", name, err)
		}
		if err := reg.SetFleetSecretsKey("home", "", "", "p", 4); err != nil {
			t.Fatalf("%s: home clears its key: %v", name, err)
		}
		if err := reg.SetFleetSecretsKey("away", secretsPubA, secretsFPB, "z", 5); !errors.Is(err, ErrFleetKeyInUse) {
			t.Fatalf("%s: away registers home's cleared key = %v, want ErrFleetKeyInUse", name, err)
		}
		if got, _ := reg.GetFleet("away"); got == nil || got.SecretsKeyFP != "" || got.SecretsPub != "" {
			t.Fatalf("%s: the refused fleet took a key: %+v", name, got)
		}
		// Its own earlier key is home's to take back.
		if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPA, "p", 6); err != nil {
			t.Fatalf("%s: home re-registers its own earlier key: %v", name, err)
		}
	}
}

// TestFleetSecretsKeyMigrationReservesExistingKeys: a registry whose fleets
// already hold keys when the reservation table first appears reserves them,
// so the first replacement after the upgrade is covered too. The migration
// runs again over the same file without error.
func TestFleetSecretsKeyMigrationReservesExistingKeys(t *testing.T) {
	reg := openTestRegistry(t)
	for _, f := range []Fleet{
		{Name: "home", Account: "bab", Bucket: "home-data"},
		{Name: "away", Account: "zzz", Bucket: "away-data"},
	} {
		if _, err := reg.CreateFleet(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPA, "p", 1); err != nil {
		t.Fatal(err)
	}
	// The registry as it was before the reservation table existed.
	if _, err := reg.sql.Exec(`DROP TABLE fleet_secrets_key_fps`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := reg.migrateFleets(); err != nil {
			t.Fatalf("migrateFleets pass %d: %v", i+1, err)
		}
	}
	if err := reg.SetFleetSecretsKey("home", secretsPubA, secretsFPB, "p", 2); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetSecretsKey("away", secretsPubA, secretsFPA, "z", 3); !errors.Is(err, ErrFleetKeyInUse) {
		t.Fatalf("away registers home's pre-upgrade key after its replacement = %v, want ErrFleetKeyInUse", err)
	}
}
