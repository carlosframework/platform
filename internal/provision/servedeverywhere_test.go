package provision

import "testing"

// TestServedEverywhereIsTheClassRule: the exported predicates are the
// reconciler's own, over the shapes reconcile_test.go's agreement test
// uses (region labels spec §10), so a label can never disagree with what
// the boxes mint.
func TestServedEverywhereIsTheClassRule(t *testing.T) {
	t.Parallel()
	off := false
	base := func(host string) Record {
		return Record{Schema: 1, Host: host, Slug: "s", App: "shop", Account: "bab",
			Pool: "shop", Region: "ie", Channel: "stable"}
	}
	with := func(host string, mut func(*Record)) Record {
		rec := base(host)
		mut(&rec)
		return rec
	}
	recs := []Record{
		base("exec.shop.example.com"),
		with("site.shop.example.com", func(r *Record) { r.Kind = "static" }),
		with("pub.shop.example.com", func(r *Record) { r.Kind, r.Addr = "service", "203.0.113.10:443" }),
		with("pubs.shop.example.com", func(r *Record) {
			r.Kind, r.Addrs = "service", []string{"203.0.113.11:443", "198.51.100.7:443"}
		}),
		with("awake.shop.example.com", func(r *Record) { r.Kind, r.Addr, r.Hibernate = "service", "203.0.113.13:443", &off }),
		with("loop.shop.example.com", func(r *Record) { r.Kind, r.Addr = "service", "127.0.0.1:8090" }),
		with("priv.shop.example.com", func(r *Record) { r.Kind, r.Addrs = "service", []string{"10.0.0.5:3000"} }),
		with("named.shop.example.com", func(r *Record) { r.Kind, r.Addr = "service", "backend.example.com:443" }),
		with("unit.shop.example.com", func(r *Record) { r.Addr, r.Unit = "203.0.113.20:8090", "shop.service" }),
		with("fleet-site.shop.example.com", func(r *Record) { r.Kind, r.Region = "static", "fleet/private" }),
	}
	for _, rec := range recs {
		if err := ValidateShape(rec); err != nil {
			t.Fatalf("%s: not a shape the pass ever sees: %v", rec.Host, err)
		}
		if got, want := ServedEverywhere(rec), everywhereClass(rec); got != want {
			t.Errorf("%s: ServedEverywhere = %v, everywhereClass = %v", rec.Host, got, want)
		}
		rt := RouteFor(rec, "/data", `["seed"]`, false, nil)
		if got, want := RouteServedEverywhere(rt), everywhereRoute(rt); got != want {
			t.Errorf("%s: RouteServedEverywhere = %v, everywhereRoute = %v", rec.Host, got, want)
		}
	}
	if !ServedEverywhere(recs[1]) || ServedEverywhere(recs[0]) {
		t.Fatal("a static record is served everywhere and a socket-backed one is not")
	}
}
