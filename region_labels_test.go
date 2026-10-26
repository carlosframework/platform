package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbdoor"
)

func TestCleanPlaceRefusesWhatATerminalWouldObey(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"London (uk)":            "London (uk)",
		"Montréal (ca)":          "Montréal (ca)",
		"fleet private":          "fleet private",
		"moving to Sydney (au)":  "moving to Sydney (au)",
		"":                       "",
		"London\x1b[31m (uk)":    "",
		"London (uk)\n":          "",
		"London\u202e(ku)":       "",
		"\xff\xfe":               "",
		strings.Repeat("a", 129): "",
	} {
		if got := cleanPlace(in); got != want {
			t.Errorf("cleanPlace(%q) = %q, want %q", in, got, want)
		}
	}
	if placeOr("London\x1b]0;x\x07", "uk") != "uk" || placeOr("London (uk)", "uk") != "London (uk)" || placeOr("", "uk") != "uk" {
		t.Fatal("placeOr must fall back on anything cleanPlace drops")
	}
}

// TestAPITypesReadLabels decodes a labels console's answers and an older
// console's: the old ones leave every new field zero (and apps list's
// region_name nil).
func TestAPITypesReadLabels(t *testing.T) {
	var rec apiInstanceRecord
	json.Unmarshal([]byte(`{"host":"a.shop.example.com","region":"uk","region_name":"London (uk)","move_phrase":"moving to Sydney (au)","region_label":"London (uk)"}`), &rec)
	if rec.RegionName != "London (uk)" || rec.MovePhrase != "moving to Sydney (au)" || rec.RegionLabel != "London (uk)" {
		t.Fatalf("instance record = %+v", rec)
	}
	var life, old apiAppLife
	json.Unmarshal([]byte(`{"app":"shop","region":"ie","region_name":"Dublin (ie)"}`), &life)
	json.Unmarshal([]byte(`{"app":"shop"}`), &old)
	if life.RegionName == nil || *life.RegionName != "Dublin (ie)" || life.Region != "ie" || old.RegionName != nil {
		t.Fatalf("apps list rows = %+v / %+v", life, old)
	}
	var regions apiRegionsResult
	json.Unmarshal([]byte(`{"regions":[{"code":"uk","name":"UK · London","label":"London (uk)"},{"code":"au","name":"Australia · Sydney"}],"app_default":{"region":"ie","label":"Dublin (ie)"}}`), &regions)
	if regions.labelOf("uk") != "London (uk)" || regions.labelOf("au") != "Australia · Sydney" || regions.labelOf("nz") != "nz" || regions.AppDefault.Label != "Dublin (ie)" {
		t.Fatalf("regions = %+v", regions)
	}
	var off offlineView
	json.Unmarshal([]byte(`{"from":"ie","to":"uk","from_name":"Dublin (ie)","to_name":"London (uk)"}`), &off)
	if off.FromName != "Dublin (ie)" || off.ToName != "London (uk)" {
		t.Fatalf("offline view = %+v", off)
	}
	var ans moveAnswer
	json.Unmarshal([]byte(`{"target":"uk","target_name":"London (uk)","detail":{"from":"ie","from_name":"Dublin (ie)","to_name":"London (uk)"}}`), &ans)
	if ans.TargetName != "London (uk)" || ans.Detail.FromName != "Dublin (ie)" || ans.Detail.ToName != "London (uk)" {
		t.Fatalf("move answer = %+v", ans)
	}
}

// Older consoles: today's bytes.
func TestListingsAgainstAnOlderConsole(t *testing.T) {
	now := time.Now()
	old := apiAppLife{App: "shop"}
	if appsListHasRegions([]apiAppLife{old}) {
		t.Fatal("an older console's list has no region column")
	}
	if got, want := appLifeLine(old, now, false), strings.TrimRight(fmt.Sprintf("%-32s  %-7s  %s", "shop", "live", ""), " "); got != want {
		t.Fatalf("older console line %q, want today's %q", got, want)
	}
	if got := instanceRegionCell(apiInstanceRecord{Region: "uk"}); got != "uk" {
		t.Fatalf("older console REGION cell %q, want the code", got)
	}
	if got := instanceRegionCell(apiInstanceRecord{Region: ""}); got != "" {
		t.Fatalf("older console home cell %q, want today's blank", got)
	}
	// carlos routes against a console without the fields (§10): the
	// table's own dash, as its other empty cells print.
	if got := routeRegionCell(apiRouteRow{Host: "www.shop.example.com"}); got != dashIfEmpty("") {
		t.Fatalf("older console routes cell %q", got)
	}
	if got := routeRegionCell(apiRouteRow{Region: "uk", RegionName: "London (uk)"}); got != "London (uk)" {
		t.Fatalf("routes cell %q", got)
	}
}

func TestInstancesListRegionCell(t *testing.T) {
	if got := instanceRegionCell(apiInstanceRecord{Region: "uk", RegionName: "London (uk)", MovePhrase: "moving to Sydney (au)"}); got != "London (uk), moving to Sydney (au)" {
		t.Fatalf("cell %q", got)
	}
}

// TestInstancesListDropsAnUnprintableLabel: Review Focus 2.
func TestInstancesListDropsAnUnprintableLabel(t *testing.T) {
	if got := instanceRegionCell(apiInstanceRecord{Region: "uk", RegionName: "London\x1b[2J (uk)", MovePhrase: "\x07"}); got != "uk" {
		t.Fatalf("cell %q, want the code", got)
	}
}

// TestAppsListLongLabel: Review Focus 5.
func TestAppsListLongLabel(t *testing.T) {
	name := "N. California (us-west)"
	l := apiAppLife{App: "shop", Region: "us-west", RegionName: &name}
	line := appLifeLine(l, time.Now(), true)
	if !strings.Contains(line, "N. California (us-west)") || !strings.HasPrefix(line, "shop ") {
		t.Fatalf("line %q", line)
	}
	empty := ""
	if got := appLifeLine(apiAppLife{App: "shop", RegionName: &empty}, time.Now(), true); !strings.Contains(got, "  -") {
		t.Fatalf("an unknown region is a dash: %q", got)
	}
}

func TestDeployWatchLinesSayWhere(t *testing.T) {
	var b bytes.Buffer
	rw := rolloutWatch{w: &b, ver: "v2"}
	c := colorFor(&b)
	at := watchTarget{Host: "a.shop.example.com", Place: "London (uk)"}
	for _, h := range []*watchedHost{
		{t: at, mode: modeURL},
		{t: at, state: rolloutSwapped},
		{t: at, state: rolloutAsleep},
		{t: at, state: rolloutFailed, fin: &apiRollout{Reason: "health"}},
		{t: at, state: rolloutHeld, fin: &apiRollout{Serving: "v1"}},
	} {
		rw.printHost(c, h)
	}
	for _, want := range []string{
		"live https://a.shop.example.com in London (uk)\n",
		"swapped https://a.shop.example.com in London (uk)\n",
		"installed https://a.shop.example.com in London (uk) (",
		"failed https://a.shop.example.com in London (uk): ",
		"held https://a.shop.example.com in London (uk): ",
	} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("watch output lacks %q:\n%s", want, b.String())
		}
	}
	// An older console: no place, today's line.
	b.Reset()
	rw.printHost(c, &watchedHost{t: watchTarget{Host: "a.shop.example.com"}, mode: modeURL})
	if b.String() != "live https://a.shop.example.com\n" {
		t.Fatalf("older console: %q", b.String())
	}
	if p := hostPlaces([]apiInstanceRecord{{Host: "a.shop.example.com", Region: "uk", RegionName: "London (uk)"}, {Host: "b.shop.example.com", Region: "uk"}}); p["a.shop.example.com"] != "London (uk)" || p["b.shop.example.com"] != "" {
		t.Fatalf("hostPlaces = %v", p)
	}
}

func TestDBSentencesNameTheLabel(t *testing.T) {
	labelled := dbdoor.Forward{Region: "uk", RegionName: "London (uk)"}
	older := dbdoor.Forward{Region: "uk"}
	hostile := dbdoor.Forward{Region: "uk", RegionName: "London\x1b[0m"}
	unread := dbdoor.Forward{Region: "uk", RegionName: "uk"} // a labels console before its first edges read
	if fwdPlace(labelled) != "London (uk)" || fwdPlace(older) != "region uk" || fwdPlace(hostile) != "region uk" || fwdPlace(unread) != "region uk" {
		t.Fatal("fwdPlace")
	}
	for _, c := range []struct{ got, want string }{
		{fmt.Sprintf(dbfNotPicked, fwdPlace(labelled)), "no server in London (uk) started the read within 60 seconds. try again in a few minutes."},
		{fmt.Sprintf(dbfReading, "a.shop.example.com", fwdPlace(labelled)), "reading a copy of a.shop.example.com's database in London (uk)."},
		{fmt.Sprintf(dbfNoPull, "a.shop.example.com", fwdPlace(labelled)), "a.shop.example.com keeps its data in London (uk). carlos db pull cannot fetch a copy from there yet. carlos db query can read it."},
		// An older console: today's bytes.
		{fmt.Sprintf(dbfNotPicked, fwdPlace(older)), "no server in region uk started the read within 60 seconds. try again in a few minutes."},
		{fmt.Sprintf(dbfUnchecked, fwdPlace(older)), "the answer from region uk was invalid, so carlos db printed nothing. try again."},
	} {
		if c.got != c.want {
			t.Errorf("%q, want %q", c.got, c.want)
		}
	}
}

func TestDBMovingLine(t *testing.T) {
	line, ok := dbMovingLine("a.shop.example.com", []byte(`{"error":"a.shop.example.com is moving between regions. read its database once the move has finished.","from_name":"London (uk)","to_name":"Dublin (ie)"}`))
	if !ok || line != "a.shop.example.com is moving from London (uk) to Dublin (ie). read its database once the move has finished." {
		t.Fatalf("%q %v", line, ok)
	}
	for _, body := range []string{
		`{"error":"a.shop.example.com is moving between regions. read its database once the move has finished."}`, // an older console: DBF-10 as sent
		`{"error":"x","from_name":"London (uk)"}`,                       // one side only
		`{"error":"x","from_name":"\u001b[2J","to_name":"Dublin (ie)"}`, // not fit to print
		`not json`,
	} {
		if _, ok := dbMovingLine("a.shop.example.com", []byte(body)); ok {
			t.Errorf("RC-32 from %s", body)
		}
	}
}
