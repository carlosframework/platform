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
		"London (UK)":            "London (UK)",
		"Montréal (CA)":          "Montréal (CA)",
		"fleet private":          "fleet private",
		"moving to Sydney (AU)":  "moving to Sydney (AU)",
		"":                       "",
		"London\x1b[31m (uk)":    "",
		"London (UK)\n":          "",
		"London\u202e(ku)":       "",
		"\xff\xfe":               "",
		strings.Repeat("a", 129): "",
	} {
		if got := cleanPlace(in); got != want {
			t.Errorf("cleanPlace(%q) = %q, want %q", in, got, want)
		}
	}
	if placeOr("London\x1b]0;x\x07", "uk") != "uk" || placeOr("London (UK)", "uk") != "London (UK)" || placeOr("", "uk") != "uk" {
		t.Fatal("placeOr must fall back on anything cleanPlace drops")
	}
}

// TestAPITypesReadLabels decodes a labels console's answers and an older
// console's: the old ones leave every new field zero (and apps list's
// region_name nil).
func TestAPITypesReadLabels(t *testing.T) {
	var rec apiInstanceRecord
	json.Unmarshal([]byte(`{"host":"a.shop.example.com","region":"uk","region_name":"London (UK)","move_phrase":"moving to Sydney (AU)","region_label":"London (UK)"}`), &rec)
	if rec.RegionName != "London (UK)" || rec.MovePhrase != "moving to Sydney (AU)" || rec.RegionLabel != "London (UK)" {
		t.Fatalf("instance record = %+v", rec)
	}
	var life, old apiAppLife
	json.Unmarshal([]byte(`{"app":"shop","region":"ie","region_name":"Dublin (IE)"}`), &life)
	json.Unmarshal([]byte(`{"app":"shop"}`), &old)
	if life.RegionName == nil || *life.RegionName != "Dublin (IE)" || life.Region != "ie" || old.RegionName != nil {
		t.Fatalf("apps list rows = %+v / %+v", life, old)
	}
	var regions apiRegionsResult
	json.Unmarshal([]byte(`{"regions":[{"code":"uk","name":"UK · London","label":"London (UK)"},{"code":"au","name":"Australia · Sydney"}],"app_default":{"region":"ie","label":"Dublin (IE)"}}`), &regions)
	if regions.labelOf("uk") != "London (UK)" || regions.labelOf("au") != "Australia · Sydney" || regions.labelOf("nz") != "nz" || regions.AppDefault.Label != "Dublin (IE)" {
		t.Fatalf("regions = %+v", regions)
	}
	var off offlineView
	json.Unmarshal([]byte(`{"from":"ie","to":"uk","from_name":"Dublin (IE)","to_name":"London (UK)"}`), &off)
	if off.FromName != "Dublin (IE)" || off.ToName != "London (UK)" {
		t.Fatalf("offline view = %+v", off)
	}
	var ans moveAnswer
	json.Unmarshal([]byte(`{"target":"uk","target_name":"London (UK)","detail":{"from":"ie","from_name":"Dublin (IE)","to_name":"London (UK)"}}`), &ans)
	if ans.TargetName != "London (UK)" || ans.Detail.FromName != "Dublin (IE)" || ans.Detail.ToName != "London (UK)" {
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
	if got := routeRegionCell(apiRouteRow{Region: "uk", RegionName: "London (UK)"}); got != "London (UK)" {
		t.Fatalf("routes cell %q", got)
	}
}

func TestInstancesListRegionCell(t *testing.T) {
	if got := instanceRegionCell(apiInstanceRecord{Region: "uk", RegionName: "London (UK)", MovePhrase: "moving to Sydney (AU)"}); got != "London (UK), moving to Sydney (AU)" {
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
	name := "N. California (US-WEST)"
	l := apiAppLife{App: "shop", Region: "us-west", RegionName: &name}
	line := appLifeLine(l, time.Now(), true)
	if !strings.Contains(line, "N. California (US-WEST)") || !strings.HasPrefix(line, "shop ") {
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
	at := watchTarget{Host: "a.shop.example.com", Place: "London (UK)"}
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
		"live https://a.shop.example.com in London (UK)\n",
		"swapped https://a.shop.example.com in London (UK)\n",
		"installed https://a.shop.example.com in London (UK) (",
		"failed https://a.shop.example.com in London (UK): ",
		"held https://a.shop.example.com in London (UK): ",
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
	if p := hostPlaces([]apiInstanceRecord{{Host: "a.shop.example.com", Region: "uk", RegionName: "London (UK)"}, {Host: "b.shop.example.com", Region: "uk"}}); p["a.shop.example.com"] != "London (UK)" || p["b.shop.example.com"] != "" {
		t.Fatalf("hostPlaces = %v", p)
	}
}

func TestDBSentencesNameTheLabel(t *testing.T) {
	labelled := dbdoor.Forward{Region: "uk", RegionName: "London (UK)"}
	older := dbdoor.Forward{Region: "uk"}
	hostile := dbdoor.Forward{Region: "uk", RegionName: "London\x1b[0m"}
	unread := dbdoor.Forward{Region: "uk", RegionName: "uk"} // a labels console before its first edges read
	if fwdPlace(labelled) != "London (UK)" || fwdPlace(older) != "region uk" || fwdPlace(hostile) != "region uk" || fwdPlace(unread) != "region uk" {
		t.Fatal("fwdPlace")
	}
	for _, c := range []struct{ got, want string }{
		{fmt.Sprintf(dbfNotPicked, fwdPlace(labelled)), "no server in London (UK) started the read within 60 seconds. try again in a few minutes."},
		{fmt.Sprintf(dbfReading, "a.shop.example.com", fwdPlace(labelled)), "reading a copy of a.shop.example.com's database in London (UK)."},
		{fmt.Sprintf(dbfNoPull, "a.shop.example.com", fwdPlace(labelled)), "a.shop.example.com keeps its data in London (UK). carlos db pull cannot fetch a copy from there yet. carlos db query can read it."},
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
	line, ok := dbMovingLine("a.shop.example.com", []byte(`{"error":"a.shop.example.com is moving between regions. read its database once the move has finished.","from_name":"London (UK)","to_name":"Dublin (IE)"}`))
	if !ok || line != "a.shop.example.com is moving from London (UK) to Dublin (IE). read its database once the move has finished." {
		t.Fatalf("%q %v", line, ok)
	}
	for _, body := range []string{
		`{"error":"a.shop.example.com is moving between regions. read its database once the move has finished."}`, // an older console: DBF-10 as sent
		`{"error":"x","from_name":"London (UK)"}`,                       // one side only
		`{"error":"x","from_name":"\u001b[2J","to_name":"Dublin (IE)"}`, // not fit to print
		`not json`,
	} {
		if _, ok := dbMovingLine("a.shop.example.com", []byte(body)); ok {
			t.Errorf("RC-32 from %s", body)
		}
	}
}
