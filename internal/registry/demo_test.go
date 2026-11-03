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
