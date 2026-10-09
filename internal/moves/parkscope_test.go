package moves

import (
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
)

// Every scope helper's EvidenceAt is the bound it was handed, never the
// clock (claim rev 6.23 §2, INV-22): a bound years from now and one years
// ago, in a zone that is not UTC, both come back as the same instant in UTC.
// Each scope is a valid park for the host, names the incarnation it was
// given, and carries the staging request limit.
func TestScopeHelpersUseTheGenuineBound(t *testing.T) {
	const host = "shop.bab.example.com"
	inc := strings.Repeat("ab", 32)
	zone := time.FixedZone("plus-one", 3600)
	for _, bound := range []time.Time{
		time.Date(2031, 3, 4, 5, 6, 7, 8, zone),
		time.Date(2001, 9, 10, 11, 12, 13, 14, zone),
	} {
		for _, c := range []struct {
			name     string
			got      hostclaim.ParkScope
			location string
		}{
			{"source location, holder with a slash", SourceLocationScope(hostclaim.Holder{Location: "instances/" + host + "/" + inc + "/", Incarnation: inc}, bound), "instances/" + host + "/" + inc},
			{"source location, holder without one", SourceLocationScope(hostclaim.Holder{Location: "instances/" + host, Incarnation: inc}, bound), "instances/" + host},
			{"target location, holder with a slash", TargetLocationScope(hostclaim.Holder{Location: "instances/" + host + "/" + inc + "/", Incarnation: inc}, bound), "instances/" + host + "/" + inc},
			{"target location, holder without one", TargetLocationScope(hostclaim.Holder{Location: "instances/" + host, Incarnation: inc}, bound), "instances/" + host},
			{"residue, holder with a slash", ResidueScope(hostclaim.Holder{Location: "instances/" + host + "/" + inc + "/", Incarnation: inc}, bound), "instances/" + host + "/" + inc},
			{"residue, holder without one", ResidueScope(hostclaim.Holder{Location: "instances/" + host, Incarnation: inc}, bound), "instances/" + host},
			{"staging", StagingScope(host, "move-1", inc, bound), "moves/" + host + "/move-1"},
			{"abort", AbortScope(host, "move-1", inc, bound), "moves/" + host + "/move-1"},
			{"return lane", ReturnLaneScope(host, "rb-1", inc, bound), "moves/" + host + "/rb-1"},
		} {
			t.Run(c.name+"/"+bound.Format("2006"), func(t *testing.T) {
				if !c.got.EvidenceAt.Equal(bound) || c.got.EvidenceAt.Location() != time.UTC {
					t.Fatalf("EvidenceAt = %v, want %v in UTC", c.got.EvidenceAt, bound)
				}
				if c.got.RequestLimit != 120*time.Second {
					t.Fatalf("RequestLimit = %v, want 120s", c.got.RequestLimit)
				}
				if c.got.Location != c.location || c.got.Incarnation != inc {
					t.Fatalf("scope = %q/%q, want %q/%q", c.got.Location, c.got.Incarnation, c.location, inc)
				}
				if err := c.got.Validate(host); err != nil {
					t.Fatalf("Validate(%q): %v", host, err)
				}
			})
		}
	}
	if zero := StagingScope(host, "move-1", inc, time.Time{}); zero.Validate(host) == nil {
		t.Fatal("a zero bound made a valid scope; the helper must not fill one in")
	}
}
