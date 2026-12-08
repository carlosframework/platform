package registry

import (
	"path/filepath"
	"testing"
)

const policyHost = "shop-a.example.com"

func policyRow(t *testing.T, reg *Registry) Route {
	t.Helper()
	got, err := reg.Get(policyHost)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatalf("no row for %s", policyHost)
	}
	return *got
}

func wantPolicy(t *testing.T, got Route, allow, size, expires string) {
	t.Helper()
	if got.EgressAllow != allow || got.Size != size || got.PolicyExpiresAt != expires {
		t.Fatalf("policy = (%q, %q, %q), want (%q, %q, %q)",
			got.EgressAllow, got.Size, got.PolicyExpiresAt, allow, size, expires)
	}
}

func TestPolicyColumns(t *testing.T) {
	reg := openTestRegistry(t)
	row := Route{Host: policyHost, Kind: "instance", Account: "abc", App: "shop"}
	if err := reg.Upsert(row); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "", "", "")
	f0, s0 := claimFingerprints(t, reg)

	if err := reg.SetPolicy(policyHost, "10.0.5.20 fd00:5::20", "large", "", "1900000000"); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "10.0.5.20 fd00:5::20", "large", "1900000000")
	f1, s1 := claimFingerprints(t, reg)
	if f1 != f0 {
		t.Fatal("a policy moved Fingerprint: the edge would reload for a change that does not touch what it serves")
	}
	if s1 == s0 {
		t.Fatal("a policy is invisible to SnapshotFingerprint: a restore would drop it")
	}

	// A full-row Upsert by the same tenant that carries no policy keeps it.
	if err := reg.Upsert(row); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "10.0.5.20 fd00:5::20", "large", "1900000000")

	// An expiry-only change (the re-sign) is a different restore.
	if err := reg.SetPolicy(policyHost, "10.0.5.20 fd00:5::20", "large", "", "1900043200"); err != nil {
		t.Fatal(err)
	}
	if _, s2 := claimFingerprints(t, reg); s2 == s1 {
		t.Fatal("an expiry-only change did not move SnapshotFingerprint")
	}

	// SetPolicy is authoritative in both directions, down to none.
	if err := reg.SetPolicy(policyHost, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "", "", "")
	if f, s := claimFingerprints(t, reg); f != f0 || s != s0 {
		t.Fatal("a cleared policy did not restore the digests of a row that never had one")
	}

	if err := reg.SetPolicy("nobody.example.com", "10.0.5.20", "large", "", "1900000000"); err == nil {
		t.Fatal("SetPolicy on an unknown host succeeded")
	}
}

// Ruling PF-1: a row with no policy digests byte for byte as it did before
// the three columns existed, so upgrading does not force a snapshot on every
// box. The goldens were produced by this fixture on d3757ae7, the parent of
// the commit that added the columns.
// Fingerprint's golden was re-pinned once, when every row's identity (host,
// kind, account, app) joined its encoding (fleet public routes review R1,
// finding 1); the three columns still add nothing while unset.
// SnapshotFingerprint's is as produced.
func TestPolicyColumnsUnsetDigestsAsBefore(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.Upsert(Route{Host: policyHost, Kind: "instance", Socket: "/s", Account: "abc", App: "shop", CreatedAt: 1700000000}); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "", "", "")
	const wantF = "1:2d07eed81f95d5b97b3b8f0acf2bdd96039d99dc1bbfd4339028b8701de6768a"
	const wantS = "1:8246d576d9fbce7acc7e07ee2ecb17e59e828a0e0313cb467b515038e5f71a87"
	f, s := claimFingerprints(t, reg)
	if f != wantF {
		t.Fatalf("Fingerprint = %s, want %s", f, wantF)
	}
	if s != wantS {
		t.Fatalf("SnapshotFingerprint = %s, want %s", s, wantS)
	}
}

// A registry written before the columns existed gains them on open, and its
// rows read as no policy (”, not "0").
func TestPolicyColumnsMigrateOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Upsert(Route{Host: policyHost, Kind: "instance", Account: "abc", App: "shop", CreatedAt: 1700000000}); err != nil {
		t.Fatal(err)
	}
	_, before := claimFingerprints(t, r)
	for _, c := range []string{"egress_allow", "size", "policy_expires_at"} {
		if _, err := r.sql.Exec(`ALTER TABLE routes DROP COLUMN ` + c); err != nil {
			t.Fatal(err)
		}
	}
	r.Close()
	reg, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	wantPolicy(t, policyRow(t, reg), "", "", "")
	if _, after := claimFingerprints(t, reg); after != before {
		t.Fatalf("SnapshotFingerprint moved across the upgrade: %s -> %s", before, after)
	}
}

// One tenant's allow, size or expiry never carries into another's row.
func TestTenantChangeUpsertTakesTheNewTenantsPolicy(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.Upsert(Route{Host: policyHost, Kind: "instance", Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetPolicy(policyHost, "10.0.5.20", "xlarge", "", "1900000000"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(Route{Host: policyHost, Kind: "instance", Account: "abc", App: "other"}); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "", "", "")

	// And the account half of the tenant.
	if err := reg.SetPolicy(policyHost, "10.0.5.20", "xlarge", "", "1900000000"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(Route{Host: policyHost, Kind: "instance", Account: "zzz", App: "other"}); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "", "", "")
}

// SetPolicy goes through the service-user child like every other write a
// root or agent pass makes.
func TestRemoteSetPolicy(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	if err := r.Upsert(Route{Host: policyHost, Kind: "instance", Status: "ready", Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetPolicy(policyHost, "10.0.5.20 fd00:5::20", "large", "", "1900000000"); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, r), "10.0.5.20 fd00:5::20", "large", "1900000000")
	if err := r.SetPolicy("nobody.example.com", "", "", "", ""); err == nil {
		t.Fatal("remote SetPolicy on an unknown host succeeded")
	}
}

// Deferred T4 minor: an Upsert that carries policy values replaces the row's.
// The same tenant's values win field by field (an empty one keeps the row's);
// another tenant's row takes exactly the values it carries, so nothing of the
// old tenant's policy survives even where the new one sends a value for only
// some fields.
func TestUpsertReplacesThePolicyWithNonEmptyValues(t *testing.T) {
	reg := openTestRegistry(t)
	base := Route{Host: policyHost, Kind: "instance", Account: "abc", App: "shop"}
	if err := reg.Upsert(base); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetPolicy(policyHost, "10.0.5.20", "xlarge", "", "1900000000"); err != nil {
		t.Fatal(err)
	}

	// The same tenant, every field: all replaced.
	same := base
	same.EgressAllow, same.Size, same.PolicyExpiresAt = "10.0.5.21 fd00:5::20", "small", "1900043200"
	if err := reg.Upsert(same); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "10.0.5.21 fd00:5::20", "small", "1900043200")

	// The same tenant, one field: that one replaced, the others kept.
	one := base
	one.Size = "standard"
	if err := reg.Upsert(one); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "10.0.5.21 fd00:5::20", "standard", "1900043200")

	// Another app of the same account, with values: exactly its own.
	other := Route{Host: policyHost, Kind: "instance", Account: "abc", App: "other",
		EgressAllow: "10.0.5.22", Size: "large", PolicyExpiresAt: "1900086400"}
	if err := reg.Upsert(other); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "10.0.5.22", "large", "1900086400")

	// Another app, with a size only: no allow or expiry carries over.
	blog := Route{Host: policyHost, Kind: "instance", Account: "abc", App: "blog", Size: "small"}
	if err := reg.Upsert(blog); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "", "small", "")

	// Another account, with values: exactly its own.
	if err := reg.SetPolicy(policyHost, "10.0.5.20", "xlarge", "", "1900000000"); err != nil {
		t.Fatal(err)
	}
	foreign := Route{Host: policyHost, Kind: "instance", Account: "zzz", App: "blog",
		EgressAllow: "fd00:5::20", Size: "standard", PolicyExpiresAt: "1900129600"}
	if err := reg.Upsert(foreign); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, policyRow(t, reg), "fd00:5::20", "standard", "1900129600")
}
