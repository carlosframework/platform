package registry

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"strings"
	"testing"
)

func wantProcessSizes(t *testing.T, got Route, want string) {
	t.Helper()
	if got.ProcessSizes != want {
		t.Fatalf("process_sizes = %q, want %q", got.ProcessSizes, want)
	}
}

// TestSetPolicyProcessSizes: the column rides SetPolicy with the other
// policy columns, locally and through the service-user child, both
// directions, and a forward row refuses it like every other policy column.
func TestSetPolicyProcessSizes(t *testing.T) {
	const col = "mail-jobs=8g,sidekiq=12g"
	local := openTestRegistry(t)
	remote, _ := remoteTestRegistry(t)
	for name, reg := range map[string]*Registry{"local": local, "remote": remote} {
		t.Run(name, func(t *testing.T) {
			if err := reg.Upsert(Route{Host: policyHost, Kind: "instance", Status: "ready", Account: "abc", App: "shop"}); err != nil {
				t.Fatal(err)
			}
			wantProcessSizes(t, policyRow(t, reg), "")
			f0, s0 := claimFingerprints(t, reg)

			if err := reg.SetPolicy(policyHost, "10.0.5.20", "large", col, "1900000000"); err != nil {
				t.Fatal(err)
			}
			got := policyRow(t, reg)
			wantPolicy(t, got, "10.0.5.20", "large", "1900000000")
			wantProcessSizes(t, got, col)
			if size, ok := got.ProcessSize("sidekiq"); !ok || size != "12g" {
				t.Fatalf("ProcessSize(sidekiq) = %q, %v", size, ok)
			}
			if size, ok := got.ProcessSize("web"); ok || size != "" {
				t.Fatalf("ProcessSize(web) = %q, %v", size, ok)
			}

			// A column-only change is its own write and its own restore.
			_, s1 := claimFingerprints(t, reg)
			if err := reg.SetPolicy(policyHost, "10.0.5.20", "large", "sidekiq=16g", "1900000000"); err != nil {
				t.Fatal(err)
			}
			wantProcessSizes(t, policyRow(t, reg), "sidekiq=16g")
			f2, s2 := claimFingerprints(t, reg)
			if f2 != f0 {
				t.Fatal("process sizes moved Fingerprint: the edge would reload for a change that does not touch what it serves")
			}
			if s2 == s1 || s2 == s0 {
				t.Fatal("process sizes are invisible to SnapshotFingerprint: a restore would drop them")
			}

			// A same-tenant Upsert that carries none keeps them.
			if err := reg.Upsert(Route{Host: policyHost, Kind: "instance", Status: "ready", Account: "abc", App: "shop"}); err != nil {
				t.Fatal(err)
			}
			wantProcessSizes(t, policyRow(t, reg), "sidekiq=16g")

			// Down to none: byte-identical digests to a row that never had any.
			if err := reg.SetPolicy(policyHost, "", "", "", ""); err != nil {
				t.Fatal(err)
			}
			wantProcessSizes(t, policyRow(t, reg), "")
			if f, s := claimFingerprints(t, reg); f != f0 || s != s0 {
				t.Fatal("cleared process sizes did not restore the digests of a row that never had any")
			}

			// A forward row refuses it and stays inert.
			fwd := validForward("shop.example.com", "home")
			if err := reg.PutForward(fwd); err != nil {
				t.Fatal(err)
			}
			if err := reg.SetPolicy(fwd.Host, "", "", col, ""); err == nil {
				t.Fatal("SetPolicy wrote process sizes to a forward row")
			}
			rt, err := reg.Get(fwd.Host)
			if err != nil || rt == nil {
				t.Fatalf("forward row: %v %v", rt, err)
			}
			if rt.ProcessSizes != "" || !rt.InertForward() {
				t.Fatalf("forward row after a refused SetPolicy: process_sizes %q inert %v", rt.ProcessSizes, rt.InertForward())
			}
		})
	}
}

// A tenant change never carries one tenant's process sizes to another.
func TestTenantChangeUpsertDropsProcessSizes(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.Upsert(Route{Host: policyHost, Kind: "instance", Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetPolicy(policyHost, "", "", "sidekiq=12g", "1900000000"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(Route{Host: policyHost, Kind: "instance", Account: "abc", App: "other"}); err != nil {
		t.Fatal(err)
	}
	wantProcessSizes(t, policyRow(t, reg), "")
}

// A registry written before the column existed gains it on open and reads
// as none, with the same snapshot digest.
func TestProcessSizesColumnMigratesOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Upsert(Route{Host: policyHost, Kind: "instance", Account: "abc", App: "shop", CreatedAt: 1700000000}); err != nil {
		t.Fatal(err)
	}
	_, before := claimFingerprints(t, r)
	if _, err := r.sql.Exec(`ALTER TABLE routes DROP COLUMN process_sizes`); err != nil {
		t.Fatal(err)
	}
	r.Close()
	reg, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	wantProcessSizes(t, policyRow(t, reg), "")
	if _, after := claimFingerprints(t, reg); after != before {
		t.Fatalf("SnapshotFingerprint moved across the upgrade: %s -> %s", before, after)
	}
}

func TestParseProcessSizes(t *testing.T) {
	t.Parallel()
	for col, want := range map[string]map[string]string{
		"sidekiq=12g":              {"sidekiq": "12g"},
		"mail-jobs=8g,sidekiq=12g": {"mail-jobs": "8g", "sidekiq": "12g"},
	} {
		if got := ParseProcessSizes(col); !maps.Equal(got, want) {
			t.Errorf("ParseProcessSizes(%q) = %v, want %v", col, got, want)
		}
	}
	for _, col := range []string{"", "sidekiq", "sidekiq=", "=12g", "sidekiq=12g,", ",sidekiq=12g",
		"sidekiq=12g,sidekiq=8g", "sidekiq=12g=1", "sidekiq=12g,,mail-jobs=8g"} {
		if got := ParseProcessSizes(col); got != nil {
			t.Errorf("ParseProcessSizes(%q) = %v, want nil", col, got)
		}
	}
	var rt Route
	if size, ok := rt.ProcessSize("sidekiq"); ok || size != "" {
		t.Fatalf("an empty column's ProcessSize = %q, %v", size, ok)
	}
	rt.ProcessSizes = "sidekiq"
	if size, ok := rt.ProcessSize("sidekiq"); ok || size != "" {
		t.Fatalf("a malformed column's ProcessSize = %q, %v", size, ok)
	}
}

// A Route travels as JSON to root (hostbox.RoleLaunchRequest), whose
// decoder refuses unknown fields: a row with no process sizes encodes
// exactly as before the field existed, and one with sizes round-trips
// (claimmoveaccess deep-copies a Route through JSON).
func TestRouteJSONOmitsEmptyProcessSizes(t *testing.T) {
	t.Parallel()
	for _, rt := range []Route{{}, {Host: policyHost, Kind: "instance", EgressAllow: "10.0.5.20", Size: "large", PolicyExpiresAt: "1900000000"}} {
		b, err := json.Marshal(rt)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "ProcessSizes") {
			t.Fatalf("a Route with no process sizes encodes the key: %s", b)
		}
	}
	want := Route{Host: policyHost, Kind: "instance", ProcessSizes: "mail-jobs=8g,sidekiq=12g"}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got Route
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("round trip %+v, want %+v", got, want)
	}
}
