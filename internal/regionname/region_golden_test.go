package regionname_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/regionname"
)

// The placement rules the console's create, regions and move doors and the
// box's offline move round share (claims cleanup R1 moved the callers off
// park). placementTable renders every rule over every combination of these
// inputs; its digest is pinned, and a few rows are pinned outright so a
// failure says which rule moved.
var placementHomes = []string{"", "ie", "@home", "Bad"}
var placementCodes = []string{"", "ie", "uk", "@home", "home", "Bad", "a-1", "abcdefghijklmnopq"}

type placementRules struct {
	region  func(string) string
	code    func(string, string) string
	same    func(string, string, string) bool
	matches func(string, string, string) bool
}

var placementImpls = map[string]placementRules{
	"regionname": {regionname.PlacementRegion, regionname.HomePlacementCode, regionname.SameRegion, regionname.PlacementMatches},
	// park's delegates, until claims cleanup deletes park.
	"park": {park.PlacementRegion, park.HomePlacementCode, park.SameRegion, park.PlacementMatches},
}

func placementTable(r placementRules) string {
	var b strings.Builder
	for _, c := range placementCodes {
		fmt.Fprintf(&b, "PR %q=%q\n", c, r.region(c))
	}
	for _, h := range placementHomes {
		for _, c := range placementCodes {
			fmt.Fprintf(&b, "HPC %q %q=%q\n", h, c, r.code(h, c))
			for _, e := range placementCodes {
				fmt.Fprintf(&b, "SR %q %q %q=%v PM=%v\n", h, c, e, r.same(h, c, e), r.matches(h, c, e))
			}
		}
	}
	return b.String()
}

const placementTableDigest = "c47389f9e56f7a07d074d825372bcf9fe858614fd52c28c4fd806cd73f922500"

func TestPlacementGoldenVectors(t *testing.T) {
	for name, r := range placementImpls {
		sum := sha256.Sum256([]byte(placementTable(r)))
		if got := hex.EncodeToString(sum[:]); got != placementTableDigest {
			t.Errorf("%s: placement table digest = %s, want %s", name, got, placementTableDigest)
		}
		for _, v := range []struct {
			got, want string
		}{
			{r.region(""), "@home"}, {r.region("ie"), "ie"}, {r.region("@home"), ""}, {r.region("Bad"), ""}, {r.region("abcdefghijklmnopq"), ""},
			{r.code("ie", "ie"), ""}, {r.code("ie", "uk"), "uk"}, {r.code("", "ie"), "ie"}, {r.code("ie", ""), ""},
		} {
			if v.got != v.want {
				t.Errorf("%s: got %q, want %q", name, v.got, v.want)
			}
		}
		for _, v := range []struct {
			got, want bool
		}{
			{r.same("ie", "ie", "@home"), true}, {r.same("", "ie", "@home"), false}, {r.same("ie", "", ""), false}, {r.same("@home", "@home", "@home"), true},
			{r.matches("ie", "", "ie"), true}, {r.matches("ie", "", "@home"), true}, {r.matches("", "", "ie"), false}, {r.matches("ie", "uk", "uk"), true}, {r.matches("ie", "Bad", "Bad"), false},
		} {
			if v.got != v.want {
				t.Errorf("%s: got %v, want %v", name, v.got, v.want)
			}
		}
	}
}
