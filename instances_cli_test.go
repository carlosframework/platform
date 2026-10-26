// Tests for the `carlos instances enable` core — flag parsing/validation and
// printing live in instances_cli.go's runInstancesEnable, which os.Exit()s on
// a bad invocation via log.Fatal and so isn't itself a good unit-test target
// (no established env-verb argv test harness exists in this package —
// appconfig_cli.go, the pattern this verb follows, has none either). What's
// tested directly instead is instancesEnable, the core PutManifest wrapper,
// and parseSeed, the -seed flag's whitespace-split helper.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestInstanceDeleteCarriesActivityMessageHeader(t *testing.T) {
	var gotMessage string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMessage = r.Header.Get("X-Carlos-Message")
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	err := newTestSession(ts.URL).instanceDelete(context.Background(), apiAcct{Seg: "bab"},
		"titogo", "web.example.test", "retire the old web copy")
	if err != nil {
		t.Fatal(err)
	}
	if gotMessage != "retire the old web copy" {
		t.Fatalf("message header = %q", gotMessage)
	}
}

func TestInstancesEnableWritesManifest(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	m := provision.Manifest{
		Schema: 1, App: "tito", Domain: "go.tito.io", Pool: "tito", Channel: "stable",
		Regions: []string{"ie"}, Seed: []string{"seed", "-v"},
	}

	if err := instancesEnable(ctx, s, "bad", "tito", m); err != nil {
		t.Fatalf("instancesEnable: %v", err)
	}

	got, err := provision.GetManifest(ctx, s, "bad", "tito")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if got.App != m.App || got.Domain != m.Domain || got.Pool != m.Pool ||
		got.Channel != m.Channel || len(got.Regions) != 1 || got.Regions[0] != "ie" ||
		len(got.Seed) != 2 || got.Seed[0] != "seed" || got.Seed[1] != "-v" {
		t.Errorf("GetManifest after instancesEnable mismatch: got %+v, want %+v", got, m)
	}

	// Re-running with a changed pool must update the manifest in place — a
	// CAS upsert, not a create-only write (the "carlos env set" pattern
	// spec §3.1 names).
	m.Pool = "other"
	if err := instancesEnable(ctx, s, "bad", "tito", m); err != nil {
		t.Fatalf("instancesEnable (update): %v", err)
	}
	got, err = provision.GetManifest(ctx, s, "bad", "tito")
	if err != nil {
		t.Fatalf("GetManifest after update: %v", err)
	}
	if got.Pool != "other" {
		t.Errorf("Pool after update = %q, want %q", got.Pool, "other")
	}
}

// TestUpstreamsCell pins the LIST column's rendering (Task 8): "up/total"
// when the record carries a joined upstream table, and the literal "-" the
// task brief specifies for the absent case — deliberately not HEALTH's em
// dash "—", since an absent upstream join means "not a multi-upstream
// record" (the overwhelming majority), not "an old console".
func TestUpstreamsCell(t *testing.T) {
	cases := []struct {
		name string
		ups  []apiUpstreamState
		want string
	}{
		{"nil", nil, "-"},
		{"empty", []apiUpstreamState{}, "-"},
		{"all up", []apiUpstreamState{{Addr: "a:1", Up: true}, {Addr: "b:1", Up: true}}, "2/2"},
		{"one down", []apiUpstreamState{{Addr: "a:1", Up: true}, {Addr: "b:1", Up: false}, {Addr: "c:1", Up: true}}, "2/3"},
		{"all down", []apiUpstreamState{{Addr: "a:1", Up: false}}, "0/1"},
	}
	for _, c := range cases {
		if got := upstreamsCell(c.ups); got != c.want {
			t.Errorf("upstreamsCell(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestEgressCellTable pins the EGRESS cell (#328): what the instance's slice
// holds, a fleet box's address marked, and the state word when the allow is
// not simply in force.
func TestEgressCellTable(t *testing.T) {
	two := []string{"10.0.5.20", "fd00:5::20"}
	cases := []struct {
		name string
		e    *apiEgress
		want string
	}{
		{"nil: an old console, or nothing reported", nil, "-"},
		{"none", &apiEgress{}, "-"},
		{"two allowed", &apiEgress{Allowed: two}, "10.0.5.20,fd00:5::20"},
		{"one conflict", &apiEgress{Allowed: two, Conflicts: []string{"fd00:5::20"}}, "10.0.5.20,!fd00:5::20"},
		{"a conflict not held is not shown", &apiEgress{Allowed: []string{"10.0.5.20"}, Conflicts: []string{"10.0.5.30"}}, "10.0.5.20"},
		{"failing", &apiEgress{Allowed: two, State: "failing"}, "10.0.5.20,fd00:5::20 !failing"},
		{"unreadable", &apiEgress{State: "unreadable"}, "- !policy unreadable"},
		{"unverifiable", &apiEgress{State: "unverifiable"}, "- !policy unverifiable"},
		{"expired", &apiEgress{State: "expired"}, "- !policy expired"},
		{"not nested", &apiEgress{State: "not_nested", Detail: "flat row shop-b.example.com"}, "- !box not wholly nested"},
		{"under claims", &apiEgress{State: "under_claims", Detail: "host claims are on, so this box did not apply the allow"}, "- !not yet supported under claims"},
		{"an unknown state shows as sent", &apiEgress{State: "later"}, "- !later"},
		{"refused only", &apiEgress{Allowed: []string{"10.0.5.20"}, Refused: []string{"10.0.5.1: an address of this box"}}, "10.0.5.20 !refused"},
		{"a state outranks refused", &apiEgress{Refused: []string{"x"}, State: "failing"}, "- !failing"},
		{"member: pending", &apiEgress{Allowed: []string{"10.0.5.20"}, State: "pending", Reason: "r"}, "10.0.5.20 !pending"},
		{"member: not available", &apiEgress{State: "not_available", Reason: "r"}, "- !not available"},
	}
	for _, c := range cases {
		if got := egressCell(c.e); got != c.want {
			t.Errorf("%s: egressCell = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestInstancesListShowsEgress: the list's EGRESS column sits right after DB
// and before CREATED (plan 3 puts SIZE between DB and EGRESS), and an old
// console's record, which has no egress key, reads "-". The records are the
// console's member projection: no conflicts, a member state word, and its
// fixed reason in REASON.
func TestInstancesListShowsEgress(t *testing.T) {
	var recs []apiInstanceRecord
	body := `[
	  {"host":"shop-a.example.com","channel":"stable","health":"running","db_bytes":2048,
	   "egress":{"allowed":["10.0.5.20","fd00:5::20"]}},
	  {"host":"shop-b.example.com","channel":"stable","health":"running",
	   "egress":{"state":"not_available","reason":"the allow is not in force on this box"}},
	  {"host":"shop-c.example.com","channel":"stable","health":"running"}
	]`
	if err := json.Unmarshal([]byte(body), &recs); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printInstancesList(&buf, recs)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	head := strings.Fields(lines[0])
	db := slices.Index(head, "DB")
	if db < 0 || db+2 >= len(head) || head[db+1] != "EGRESS" || head[db+2] != "CREATED" {
		t.Fatalf("heading = %q, want EGRESS between DB and CREATED", lines[0])
	}
	// cell is the row's text under a heading: the table pads every column
	// to one width, so a heading's offset is its column's on every line.
	cell := func(host, col, next string) string {
		from, to := strings.Index(lines[0], col), strings.Index(lines[0], next)
		for _, l := range lines[1:] {
			if strings.HasPrefix(l, host+" ") {
				return strings.TrimSpace(l[from:to])
			}
		}
		t.Fatalf("no row for %s:\n%s", host, buf.String())
		return ""
	}
	for _, c := range []struct{ host, db, egress string }{
		{"shop-a.example.com", "2.0KB", "10.0.5.20,fd00:5::20"},
		{"shop-b.example.com", "-", "- !not available"},
		{"shop-c.example.com", "-", "-"},
	} {
		if got := cell(c.host, "DB", "EGRESS"); got != c.db {
			t.Errorf("%s DB = %q, want %q", c.host, got, c.db)
		}
		if got := cell(c.host, "EGRESS", "CREATED"); got != c.egress {
			t.Errorf("%s EGRESS = %q, want %q\n%s", c.host, got, c.egress, buf.String())
		}
	}
	if got := cell("shop-b.example.com", "REASON", "SEED"); got != "egress: the allow is not in force on this box" {
		t.Errorf("shop-b REASON = %q", got)
	}
	if got := cell("shop-a.example.com", "REASON", "SEED"); got != "" {
		t.Errorf("shop-a REASON = %q, want empty", got)
	}
}

// TestParseAddrList pins the given-vs-absent split -addr/-addrs share
// (Task 8): a flag never named on the command line must return nil (the
// wire's "leave/default"), never mistaken for the empty list an explicitly
// blank value produces.
func TestParseAddrList(t *testing.T) {
	if got := parseAddrList("anything", false); got != nil {
		t.Errorf("parseAddrList(_, given=false) = %v, want nil", got)
	}
	if got := parseAddrList("", true); got != nil {
		t.Errorf("parseAddrList(\"\", given=true) = %v, want nil (no elements)", got)
	}
	if got := parseAddrList("  ,  ", true); got != nil {
		t.Errorf("parseAddrList(whitespace-only, given=true) = %v, want nil", got)
	}
	got := parseAddrList(" a:1 , b:2 ,,c:3", true)
	want := []string{"a:1", "b:2", "c:3"}
	if len(got) != len(want) {
		t.Fatalf("parseAddrList = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("parseAddrList = %v, want %v", got, want)
		}
	}
}

// TestParseProbeFlags pins the same given-vs-absent split for
// -health-path/-health-status: nil unless at least one was named, so a
// caller touching neither never sends a "probe" key at all — the door's own
// "leave the probe alone" contract (apiinstances.go).
func TestParseProbeFlags(t *testing.T) {
	if got := parseProbeFlags("", 0, false, false); got != nil {
		t.Errorf("parseProbeFlags(neither given) = %+v, want nil", got)
	}
	got := parseProbeFlags("/healthz", 0, true, false)
	if got == nil || got.Path != "/healthz" || got.Status != 0 {
		t.Errorf("parseProbeFlags(path only) = %+v, want {Path: /healthz, Status: 0}", got)
	}
	got = parseProbeFlags("", 204, false, true)
	if got == nil || got.Path != "" || got.Status != 204 {
		t.Errorf("parseProbeFlags(status only) = %+v, want {Path: \"\", Status: 204}", got)
	}
	got = parseProbeFlags(" /up ", 200, true, true)
	if got == nil || got.Path != "/up" || got.Status != 200 {
		t.Errorf("parseProbeFlags(both) = %+v, want {Path: /up, Status: 200}", got)
	}
}

func TestParseSeed(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"seed", []string{"seed"}},
		{"seed -v", []string{"seed", "-v"}},
		{"  seed   -v  ", []string{"seed", "-v"}},
	}
	for _, c := range cases {
		got := parseSeed(c.in)
		if len(got) != len(c.want) {
			t.Errorf("parseSeed(%q) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("parseSeed(%q) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}
