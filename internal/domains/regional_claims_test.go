package domains

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// claimPutCounter counts the Puts that land on a claim key. Only claim keys:
// a journaled store may write its own objects around the mutation, and the
// property under test is that the claim itself is not rewritten.
type claimPutCounter struct {
	release.Store
	puts int
}

func (c *claimPutCounter) Put(ctx context.Context, key string, raw []byte, etag string) (string, error) {
	if strings.HasPrefix(key, ClaimsPrefix) {
		c.puts++
	}
	return c.Store.Put(ctx, key, raw, etag)
}

// regionalClaim is a valid two-region claim on shop.example.com: the home
// region bound to shop-ie.example.net and uk bound to shop-uk.example.net.
func regionalClaim() Claim {
	return Claim{
		Schema: 2, Host: "shop.example.com", Account: "bab", App: "shop",
		Route:     "shop-ie.example.net",
		CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
		Placements: []Placement{
			{Region: "", Host: "shop-ie.example.net"},
			{Region: "uk", Host: "shop-uk.example.net"},
		},
	}
}

// putRegional stores c through the real writer, create-only.
func putRegional(t *testing.T, s release.Store, c Claim) {
	t.Helper()
	changed, err := SetClaimPlacements(context.Background(), s, c, nil, "")
	if err != nil || !changed {
		t.Fatalf("SetClaimPlacements create: changed=%v err=%v", changed, err)
	}
}

func putRawClaim(t *testing.T, s release.Store, host, body string) {
	t.Helper()
	if _, err := s.Put(context.Background(), ClaimKey(host), []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

func rawClaim(t *testing.T, s release.Store, host string) ([]byte, string) {
	t.Helper()
	raw, etag, err := s.Get(context.Background(), ClaimKey(host))
	if err != nil {
		t.Fatal(err)
	}
	return raw, etag
}

func TestRegionalClaimRoundTrips(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	c := regionalClaim()
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"schema":2`,
		`"placements":[{"region":"","host":"shop-ie.example.net"},{"region":"uk","host":"shop-uk.example.net"}]`,
	} {
		if !bytes.Contains(body, []byte(want)) {
			t.Fatalf("marshalled claim %s lacks %s", body, want)
		}
	}
	putRegional(t, s, c)
	got, err := GetClaim(ctx, s, c.Host)
	if err != nil {
		t.Fatalf("GetClaim: %v", err)
	}
	if !reflect.DeepEqual(*got, c) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", *got, c)
	}
	if !got.Regional() {
		t.Fatal("Regional() = false on a claim with placements")
	}
	if h := got.PlacementFor("uk"); h != "shop-uk.example.net" {
		t.Fatalf(`PlacementFor("uk") = %q`, h)
	}
	if h := got.PlacementFor(""); h != "shop-ie.example.net" {
		t.Fatalf(`PlacementFor("") = %q`, h)
	}
	if h := got.PlacementFor("us"); h != "" {
		t.Fatalf(`PlacementFor("us") = %q, want ""`, h)
	}
	claims, err := ListClaims(ctx, s)
	if err != nil || len(claims) != 1 || !reflect.DeepEqual(claims[0], c) {
		t.Fatalf("ListClaims = %+v, %v", claims, err)
	}
	cur, etag, err := GetClaimETag(ctx, s, c.Host)
	if err != nil || etag == "" || !reflect.DeepEqual(*cur, c) {
		t.Fatalf("GetClaimETag = %+v %q %v", cur, etag, err)
	}
}

// TestTodaysReaderRuleSkipsSchema2 reads the bytes SetClaimPlacements stored
// RAW and applies the rule every binary before this change applies
// (getClaimETag and readClaimDetail: "schema > 1" is refused). It fails if the
// writer ever stamps schema 1 on a regional claim, which an old binary would
// then route as a plain alias of its Route.
func TestTodaysReaderRuleSkipsSchema2(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	c := regionalClaim()
	c.Schema = 1 // the writer stamps the schema, whatever the caller passed
	putRegional(t, s, c)
	raw, _ := rawClaim(t, s, c.Host)
	var old struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	if !(old.Schema > 1) {
		t.Fatalf("stored schema %d passes the pre-change reader rule (schema > 1 is skipped); body %s", old.Schema, raw)
	}
}

func TestSchema2WithoutValidPlacementsIsSkipped(t *testing.T) {
	ctx := context.Background()
	nine := make([]string, 9)
	for i := range nine {
		nine[i] = fmt.Sprintf(`{"region":"r%d","host":"shop-%d.example.net"}`, i, i)
	}
	cases := map[string]string{
		"no placements":    `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"t"}`,
		"nine placements":  `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"shop-0.example.net","created_at":"t","placements":[` + strings.Join(nine, ",") + `]}`,
		"duplicate region": `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"t","placements":[{"region":"uk","host":"shop-ie.example.net"},{"region":"uk","host":"shop-uk.example.net"}]}`,
		"duplicate host":   `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"t","placements":[{"region":"","host":"shop-ie.example.net"},{"region":"uk","host":"shop-ie.example.net"}]}`,
		"route not bound":  `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"other.example.net","created_at":"t","placements":[{"region":"","host":"shop-ie.example.net"},{"region":"uk","host":"shop-uk.example.net"}]}`,
		"with paths":       `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"t","paths":{"a":"shop-uk.example.net"},"placements":[{"region":"","host":"shop-ie.example.net"},{"region":"uk","host":"shop-uk.example.net"}]}`,
		"instances":        `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"t","instances":true,"placements":[{"region":"","host":"shop-ie.example.net"}]}`,
		"pending":          `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"t","pending":true,"pending_until":"2099-01-01T00:00:00Z","placements":[{"region":"","host":"shop-ie.example.net"}]}`,
		"unnormalised":     `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"Shop-IE.example.net","created_at":"t","placements":[{"region":"","host":"Shop-IE.example.net"}]}`,
		"sidecar host":     `{"schema":2,"host":"%s","account":"bab","app":"shop","route":"db.sidecar.internal","created_at":"t","placements":[{"region":"","host":"db.sidecar.internal"}]}`,
		"schema 3":         `{"schema":3,"host":"%s","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"t","placements":[{"region":"","host":"shop-ie.example.net"},{"region":"uk","host":"shop-uk.example.net"}]}`,
		"schema 1 placed":  `{"schema":1,"host":"%s","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"t","placements":[{"region":"","host":"shop-ie.example.net"}]}`,
	}
	for name, tmpl := range cases {
		t.Run(name, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			host := "shop.example.com"
			putRawClaim(t, s, host, fmt.Sprintf(tmpl, host))
			// A plain claim beside it proves the listing still works.
			putClaim(t, s, Claim{Host: "plain.example.com", Account: "bab", App: "shop", Route: "shop-ie.example.net"})
			if c, err := GetClaim(ctx, s, host); err == nil {
				t.Fatalf("GetClaim accepted %+v", c)
			}
			if _, _, err := GetClaimETag(ctx, s, host); err == nil {
				t.Fatal("GetClaimETag accepted it")
			}
			claims, err := ListClaims(ctx, s)
			if err != nil {
				t.Fatal(err)
			}
			if len(claims) != 1 || claims[0].Host != "plain.example.com" {
				t.Fatalf("ListClaims = %+v, want only plain.example.com", claims)
			}
			var cache ClaimCache
			listed, err := cache.List(ctx, s)
			if err != nil {
				t.Fatal(err)
			}
			if len(listed) != 1 || listed[0].Host != "plain.example.com" {
				t.Fatalf("ClaimCache.List = %+v, want only plain.example.com", listed)
			}
		})
	}
}

// TestSchema1ClaimRoundTripsByteStable: a schema-1 body as this binary writes
// it today, rewritten by SetClaimCapabilities, changes only the capability it
// was asked to change and gains no placements key.
func TestSchema1ClaimRoundTripsByteStable(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	const before = `{"schema":1,"host":"shop.example.com","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"2026-10-29T00:00:00Z","created_by":"owner@example.com","wildcard":true,"catchall":true,"paths":{"en":"shop-uk.example.net"}}`
	const after = `{"schema":1,"host":"shop.example.com","account":"bab","app":"shop","route":"shop-ie.example.net","created_at":"2026-10-29T00:00:00Z","created_by":"owner@example.com","wildcard":true,"paths":{"en":"shop-uk.example.net"}}`
	putRawClaim(t, s, "shop.example.com", before)
	changed, err := SetClaimCapabilities(ctx, s, "shop.example.com", "bab", "shop", true, false)
	if err != nil || !changed {
		t.Fatalf("SetClaimCapabilities: changed=%v err=%v", changed, err)
	}
	raw, _ := rawClaim(t, s, "shop.example.com")
	if string(raw) != after {
		t.Fatalf("rewritten body:\n got %s\nwant %s", raw, after)
	}
	if bytes.Contains(raw, []byte("placements")) {
		t.Fatalf("schema-1 rewrite gained a placements key: %s", raw)
	}
}

func TestSetClaimCapabilitiesRefusesARegionalClaim(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name           string
		have           [2]bool // the claim's wildcard, catchall
		changes        [][2]bool
		catchallNoWild bool
	}{
		{"neither", [2]bool{false, false}, [][2]bool{{true, false}, {true, true}}, true},
		{"both", [2]bool{true, true}, [][2]bool{{true, false}, {false, false}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &claimPutCounter{Store: release.NewDirStore(t.TempDir())}
			c := regionalClaim()
			c.Wildcard, c.Catchall = tc.have[0], tc.have[1]
			putRegional(t, s, c)
			s.puts = 0
			raw0, etag0 := rawClaim(t, s, c.Host)
			for _, ch := range tc.changes {
				changed, err := SetClaimCapabilities(ctx, s, c.Host, c.Account, c.App, ch[0], ch[1])
				if !errors.Is(err, ErrRegionalClaim) || changed {
					t.Fatalf("(%v,%v): changed=%v err=%v, want ErrRegionalClaim", ch[0], ch[1], changed, err)
				}
			}
			// catchall without wildcard is refused first, as for any claim.
			if _, err := SetClaimCapabilities(ctx, s, c.Host, c.Account, c.App, false, true); !errors.Is(err, ErrCatchallNeedsWildcard) {
				t.Fatalf("(false,true): err=%v, want ErrCatchallNeedsWildcard", err)
			}
			// The claim's own values are accepted and write nothing.
			changed, err := SetClaimCapabilities(ctx, s, c.Host, c.Account, c.App, tc.have[0], tc.have[1])
			if err != nil || changed {
				t.Fatalf("same values: changed=%v err=%v, want false nil", changed, err)
			}
			if s.puts != 0 {
				t.Fatalf("%d claim Put(s), want none", s.puts)
			}
			raw1, etag1 := rawClaim(t, s, c.Host)
			if !bytes.Equal(raw0, raw1) || etag0 != etag1 {
				t.Fatalf("claim changed:\n%s %s\n%s %s", raw0, etag0, raw1, etag1)
			}
		})
	}
	// Another owner still gets the neutral refusal, not the regional one.
	s := release.NewDirStore(t.TempDir())
	putRegional(t, s, regionalClaim())
	if _, err := SetClaimCapabilities(ctx, s, "shop.example.com", "zzz", "shop", true, false); !errors.Is(err, ErrHostUnavailable) {
		t.Fatalf("another owner: err=%v, want ErrHostUnavailable", err)
	}
}

func TestAttachClaimProvenOnARegionalClaim(t *testing.T) {
	ctx := context.Background()
	s := &claimPutCounter{Store: release.NewDirStore(t.TempDir())}
	c := regionalClaim()
	putRegional(t, s, c)
	s.puts = 0
	raw0, etag0 := rawClaim(t, s, c.Host)
	now := time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)
	for _, route := range []string{"shop-ie.example.net", "shop-uk.example.net"} {
		created, changed, pending, err := AttachClaimProven(ctx, s, Claim{Host: c.Host, Account: c.Account, App: c.App, Route: route}, now, nil)
		if err != nil || created || changed || pending {
			t.Fatalf("attach %s: created=%v changed=%v pending=%v err=%v, want a no-op", route, created, changed, pending, err)
		}
	}
	for _, route := range []string{"other.example.net", ""} {
		_, changed, _, err := AttachClaimProven(ctx, s, Claim{Host: c.Host, Account: c.Account, App: c.App, Route: route}, now, nil)
		if !errors.Is(err, ErrRegionalClaim) || changed {
			t.Fatalf("attach %q: changed=%v err=%v, want ErrRegionalClaim", route, changed, err)
		}
	}
	// Another owner gets the neutral refusal.
	if _, _, _, err := AttachClaimProven(ctx, s, Claim{Host: c.Host, Account: "zzz", App: "shop", Route: "shop-ie.example.net"}, now, nil); !errors.Is(err, ErrHostUnavailable) {
		t.Fatalf("another owner: err=%v, want ErrHostUnavailable", err)
	}
	if s.puts != 0 {
		t.Fatalf("%d claim Put(s), want none", s.puts)
	}
	raw1, etag1 := rawClaim(t, s, c.Host)
	if !bytes.Equal(raw0, raw1) || etag0 != etag1 {
		t.Fatalf("claim changed:\n%s\n%s", raw0, raw1)
	}
	got, err := GetClaim(ctx, s, c.Host)
	if err != nil || got.Schema != 2 || !got.Regional() {
		t.Fatalf("stored claim = %+v, %v; want schema 2, regional", got, err)
	}
}

func TestSetClaimPathsRefusesARegionalClaim(t *testing.T) {
	ctx := context.Background()
	s := &claimPutCounter{Store: release.NewDirStore(t.TempDir())}
	c := regionalClaim()
	putRegional(t, s, c)
	s.puts = 0
	for _, paths := range []map[string]string{{"en": "shop-uk.example.net"}, nil} {
		changed, err := SetClaimPaths(ctx, s, c.Host, c.Account, c.App, paths)
		if !errors.Is(err, ErrRegionalClaim) || changed {
			t.Fatalf("paths %v: changed=%v err=%v, want ErrRegionalClaim", paths, changed, err)
		}
	}
	if _, err := SetClaimPaths(ctx, s, c.Host, "zzz", c.App, nil); !errors.Is(err, ErrHostUnavailable) {
		t.Fatalf("another owner: err=%v, want ErrHostUnavailable", err)
	}
	if s.puts != 0 {
		t.Fatalf("%d claim Put(s), want none", s.puts)
	}
}

func TestInstanceCatchallRefusesARegionalParent(t *testing.T) {
	ctx := context.Background()
	s := &claimPutCounter{Store: release.NewDirStore(t.TempDir())}
	putRegional(t, s, regionalClaim())
	s.puts = 0
	if _, err := AttachInstanceCatchall(ctx, s, "shop.example.com", "bab", "teams", "t", "j"); !errors.Is(err, ErrRegionalClaim) {
		t.Fatalf("own regional parent: err=%v, want ErrRegionalClaim", err)
	}
	// Another account learns nothing about the parent's mode.
	if _, err := AttachInstanceCatchall(ctx, s, "shop.example.com", "zzz", "teams", "t", "j"); !errors.Is(err, ErrParentNotHeld) {
		t.Fatalf("foreign regional parent: err=%v, want ErrParentNotHeld", err)
	}
	if s.puts != 0 {
		t.Fatalf("%d claim Put(s), want none", s.puts)
	}
	if _, err := GetClaim(ctx, s, InstanceCatchallHost("shop.example.com")); err == nil {
		t.Fatal("a catch-all was written under a regional parent")
	}
}

func TestSetClaimPlacementsWrites(t *testing.T) {
	ctx := context.Background()
	s := &claimPutCounter{Store: release.NewDirStore(t.TempDir())}
	c := regionalClaim()
	putRegional(t, s, c)
	// A second create-only write meets the first.
	if _, err := SetClaimPlacements(ctx, s, c, nil, ""); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("second create: err=%v, want release.ErrCASConflict", err)
	}
	cur, etag, err := GetClaimETag(ctx, s, c.Host)
	if err != nil {
		t.Fatal(err)
	}
	// The same claim again writes nothing, whatever order the set came in.
	s.puts = 0
	same := *cur
	same.Placements = []Placement{cur.Placements[1], cur.Placements[0]}
	if changed, err := SetClaimPlacements(ctx, s, same, cur, etag); err != nil || changed {
		t.Fatalf("equal write: changed=%v err=%v, want false nil", changed, err)
	}
	if s.puts != 0 {
		t.Fatalf("equal write: %d claim Put(s), want none", s.puts)
	}
	// An update is a CAS on the etag it read.
	next := *cur
	next.Placements = append([]Placement{{Region: "us", Host: "shop-us.example.net"}}, cur.Placements...)
	if changed, err := SetClaimPlacements(ctx, s, next, cur, etag); err != nil || !changed {
		t.Fatalf("update: changed=%v err=%v", changed, err)
	}
	got, err := GetClaim(ctx, s, c.Host)
	if err != nil {
		t.Fatal(err)
	}
	want := []Placement{{"", "shop-ie.example.net"}, {"uk", "shop-uk.example.net"}, {"us", "shop-us.example.net"}}
	if !reflect.DeepEqual(got.Placements, want) {
		t.Fatalf("stored placements %+v, want %+v (sorted by region)", got.Placements, want)
	}
	// The etag is now stale: a write decided from cur meets the update.
	stale := *cur
	stale.Placements = []Placement{{Region: "", Host: "shop-ie.example.net"}}
	if _, err := SetClaimPlacements(ctx, s, stale, cur, etag); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("stale etag: err=%v, want release.ErrCASConflict", err)
	}
	// Invalid sets are refused before any write.
	s.puts = 0
	bad := map[string]func(*Claim){
		"none":             func(c *Claim) { c.Placements = nil },
		"route not bound":  func(c *Claim) { c.Route = "other.example.net" },
		"duplicate region": func(c *Claim) { c.Placements[1].Region = "" },
		"paths":            func(c *Claim) { c.Paths = map[string]string{"a": "shop-uk.example.net"} },
		"instances":        func(c *Claim) { c.Instances = true },
		"too many": func(c *Claim) {
			c.Placements = nil
			for i := 0; i <= MaxPlacements; i++ {
				c.Placements = append(c.Placements, Placement{Region: fmt.Sprintf("r%d", i), Host: fmt.Sprintf("shop-%d.example.net", i)})
			}
			c.Route = c.Placements[0].Host
		},
	}
	for name, mutate := range bad {
		b := regionalClaim()
		b.Host = "other.example.com"
		mutate(&b)
		if _, err := SetClaimPlacements(ctx, s, b, nil, ""); !errors.Is(err, ErrBadPlacements) {
			t.Fatalf("%s: err=%v, want ErrBadPlacements", name, err)
		}
	}
	if s.puts != 0 {
		t.Fatalf("invalid sets: %d claim Put(s), want none", s.puts)
	}
}

func TestRegionalRoute(t *testing.T) {
	ps := []Placement{{"uk", "shop-uk.example.net"}, {"", "shop-ie.example.net"}, {"de", "shop-de.example.net"}}
	if got := RegionalRoute(ps, "shop-uk.example.net"); got != "shop-uk.example.net" {
		t.Fatalf("bound route kept: got %q", got)
	}
	if got := RegionalRoute(ps, "gone.example.net"); got != "shop-ie.example.net" {
		t.Fatalf("unbound route: got %q, want the home host", got)
	}
	if got := RegionalRoute(ps[2:], ""); got != "shop-de.example.net" {
		t.Fatalf("one placement: got %q", got)
	}
	if got := RegionalRoute([]Placement{{"uk", "b.example.net"}, {"de", "a.example.net"}}, ""); got != "a.example.net" {
		t.Fatalf("no home: got %q, want the first region in code order (de)", got)
	}
}

// TestDetachClaimAtDeletesOnlyTheAuthorizedRevision (Astra T2+T3 R1 P1): a
// team detach authorizes one revision of the claim and deletes only that
// one. A claim replaced since (here by a regional claim) answers
// removed=false and keeps its bytes; another owner's claim is not removed;
// the authorized revision is.
func TestDetachClaimAtDeletesOnlyTheAuthorizedRevision(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	pending := Claim{Host: "shop.example.com", Account: "bab", App: "shop", Route: "shop-ie.example.net"}
	if _, _, _, err := AttachClaimProven(ctx, s, pending, time.Now(), func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	cur, authorized, err := GetClaimETag(ctx, s, "shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetClaimPlacements(ctx, s, regionalClaim(), cur, authorized); err != nil {
		t.Fatal(err)
	}
	before, beforeETag := rawClaim(t, s, "shop.example.com")
	if removed, err := DetachClaimAt(ctx, s, "shop.example.com", "bab", "shop", authorized); err != nil || removed {
		t.Fatalf("detach at the replaced revision: removed=%v err=%v, want false, nil", removed, err)
	}
	if after, afterETag := rawClaim(t, s, "shop.example.com"); string(after) != string(before) || afterETag != beforeETag {
		t.Fatalf("the regional claim changed:\n%s\n%s", before, after)
	}
	if removed, err := DetachClaimAt(ctx, s, "shop.example.com", "acme", "shop", beforeETag); err != nil || removed {
		t.Fatalf("another owner's detach: removed=%v err=%v, want false, nil", removed, err)
	}
	if removed, err := DetachClaimAt(ctx, s, "shop.example.com", "bab", "shop", beforeETag); err != nil || !removed {
		t.Fatalf("detach at the current revision: removed=%v err=%v, want true", removed, err)
	}
	if _, err := GetClaim(ctx, s, "shop.example.com"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claim after the detach: %v, want none", err)
	}
	if removed, err := DetachClaimAt(ctx, s, "shop.example.com", "bab", "shop", beforeETag); err != nil || removed {
		t.Fatalf("detach of an absent claim: removed=%v err=%v, want false, nil", removed, err)
	}
}
