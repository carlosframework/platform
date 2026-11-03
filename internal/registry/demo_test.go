package registry

import (
	"path/filepath"
	"testing"
)

func TestDemoPolicyRoundTrip(t *testing.T) {
	for _, forward := range []bool{false, true} {
		r, err := Open(filepath.Join(t.TempDir(), "registry.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		rt := Route{Host: "shop.example.com", Kind: "instance", Account: "shop", App: "shop", Region: "fleet/demo", DemoID: "identity", DemoHost: "shop.example.com", DemoLifetime: "life", DemoExpiresAt: 1}
		write := r.Upsert
		if forward {
			rt.Kind = KindForward
			write = r.PutForward
		}
		if err := write(rt); err != nil {
			t.Fatal(err)
		}
		got, err := r.Get(rt.Host)
		if err != nil || got.DemoID != rt.DemoID || got.DemoHost != rt.DemoHost || got.DemoLifetime != rt.DemoLifetime || got.DemoExpiresAt != 1 {
			t.Fatalf("stored descriptor: %+v %v", got, err)
		}
		old, err := r.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.sql.Exec("UPDATE routes SET demo_expires_at=2 WHERE host=?", rt.Host); err != nil {
			t.Fatal(err)
		}
		next, err := r.Fingerprint()
		if err != nil || old == next {
			t.Fatal("demo metadata invisible to reload", err)
		}
		rt.DemoID = ""
		rt.DemoHost = ""
		rt.DemoLifetime = ""
		rt.DemoExpiresAt = 0
		if err := write(rt); err == nil {
			t.Fatal("downgrade succeeded")
		}
	}
}

func TestDemoPolicyPartialMarkerCannotDowngrade(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	rt := Route{Host: "shop.example.com", Kind: "instance", DemoHost: "shop.example.com"}
	if err := r.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	rt.DemoHost = ""
	if err := r.Upsert(rt); err == nil {
		t.Fatal("partial demo marker silently downgraded")
	}
}

func TestDemoSnapshotFingerprintFields(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Upsert(Route{Host: "shop.example.com", Kind: "instance"}); err != nil {
		t.Fatal(err)
	}
	base, err := r.SnapshotFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{base: true}
	for _, column := range []string{"demo_id", "demo_host", "demo_lifetime", "demo_expires_at"} {
		t.Run(column, func(t *testing.T) {
			// Equal values in distinct columns must still produce distinct digests.
			if _, err := r.sql.Exec("UPDATE routes SET " + column + "=1"); err != nil {
				t.Fatal(err)
			}
			got, err := r.SnapshotFingerprint()
			if err != nil {
				t.Fatal(err)
			}
			if seen[got] {
				t.Fatal("demo field missing or aliases another field")
			}
			seen[got] = true
			unset := "''"
			if column == "demo_expires_at" {
				unset = "0"
			}
			if _, err := r.sql.Exec("UPDATE routes SET " + column + "=" + unset); err != nil {
				t.Fatal(err)
			}
			got, err = r.SnapshotFingerprint()
			if err != nil || got != base {
				t.Fatalf("cleared fingerprint = %s, want %s: %v", got, base, err)
			}
		})
	}
}
