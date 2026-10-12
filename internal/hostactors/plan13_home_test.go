package hostactors

import "testing"

func TestPlan13SignedHomeAgreement(t *testing.T) {
	for _, home := range []string{"", "ie", "ca", "@home", "IE"} {
		r := Roster{HomeRegion: "ie"}
		if r.MatchesHome(home) != (home == "ie") {
			t.Fatal(home)
		}
	}
	if !(Roster{}).MatchesHome("") || (Roster{}).MatchesHome("ie") {
		t.Fatal("legacy roster grants alias")
	}
}

func TestPlan13HomeDesignationIsSignedAndOptional(t *testing.T) {
	d, sg, o := fixture(t)
	if _, err := d.Read(t.Context()); err != nil {
		t.Fatal("legacy roster", err)
	}
	next := Clone(o.Roster)
	next.HomeRegion = "ie"
	updated, err := d.Replace(t.Context(), sg, o, next)
	if err != nil {
		t.Fatal(err)
	}
	read, err := d.Read(t.Context())
	if err != nil || !read.Roster.MatchesHome("ie") {
		t.Fatal(read, err)
	}
	next = Clone(updated.Roster)
	next.HomeRegion = "@home"
	if _, err := d.Replace(t.Context(), sg, updated, next); err == nil {
		t.Fatal("engine token accepted as designation")
	}
}
