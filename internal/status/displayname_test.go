package status

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// TestNameIndexesGolden pins the display name's hash independently of the
// word lists: the expected indexes were computed outside Go from
// sha256("carlos-box-name/v1\x00" + label), so a change to the domain
// prefix, the byte ranges or the modulus fails here even if every list
// still lines up.
func TestNameIndexesGolden(t *testing.T) {
	for _, c := range []struct {
		label string
		n, v  uint32
	}{
		{"dennis-stenciling", 21, 19},
		{"ada-stargazing", 17, 16},
		{"g-0123456789abcdef0123", 39, 12},
	} {
		n, v := nameIndexes(c.label)
		if n != c.n || v != c.v {
			t.Errorf("%s: (%d,%d), want (%d,%d)", c.label, n, v, c.n, c.v)
		}
	}
}

var displayNameShape = regexp.MustCompile(`^[a-z]+-[a-z]+-[a-z]{2,8}$`)

func TestDisplayNameThemed(t *testing.T) {
	for _, code := range []string{"ie", "uk", "us", "au"} {
		theme := nameThemes[code]
		want := theme.names[21] + "-" + theme.verbs[19] + "-" + code
		got := DisplayName("dennis-stenciling", code)
		if got != want {
			t.Errorf("%s: DisplayName = %q, want %q", code, got, want)
		}
		if !displayNameShape.MatchString(got) {
			t.Errorf("%s: %q does not have the name-verb-region shape", code, got)
		}
		if again := DisplayName("dennis-stenciling", code); again != got {
			t.Errorf("%s: not stable: %q then %q", code, got, again)
		}
	}
}

func TestDisplayNameUnthemed(t *testing.T) {
	want := labelNames[17] + "-" + labelActions[16] + "-de"
	if got := DisplayName("ada-stargazing", "de"); got != want {
		t.Errorf("DisplayName(ada-stargazing, de) = %q, want %q", got, want)
	}
}

func TestDisplayNameRefuses(t *testing.T) {
	for _, region := range []string{"", "IE", "u-k", "i", "abcdefghi", "ie "} {
		if got := DisplayName("dennis-stenciling", region); got != "" {
			t.Errorf("region %q: DisplayName = %q, want none", region, got)
		}
	}
	if got := DisplayName("", "ie"); got != "" {
		t.Errorf("empty label: DisplayName = %q, want none", got)
	}
}

func TestNameListsHygiene(t *testing.T) {
	word := regexp.MustCompile(`^[a-z]+$`)
	check := func(what string, list [40]string) {
		seen := map[string]bool{}
		for _, w := range list {
			if !word.MatchString(w) {
				t.Errorf("%s: %q is not lowercase ASCII letters", what, w)
			}
			if seen[w] {
				t.Errorf("%s: %q appears twice", what, w)
			}
			seen[w] = true
		}
	}
	check("labelNames", labelNames)
	check("labelActions", labelActions)
	var codes []string
	for code, theme := range nameThemes {
		codes = append(codes, code)
		check(code+" names", theme.names)
		check(code+" verbs", theme.verbs)
	}
	sort.Strings(codes)
	if got, want := codes, []string{"au", "ie", "uk", "us"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Errorf("themed regions = %v, want %v", got, want)
	}
}

// TestBuildFleetCopiesName: a named report's name reaches fleet.json, and a
// report from a release that never wrote one (the old shape) still loads
// and publishes no name key at all.
func TestBuildFleetCopiesName(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Now()
	named := Box{GeneratedAt: now, Label: "dennis-stenciling", Name: "seamus-minding-ie"}
	if err := WriteBox(ctx, s, named); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "status/boxes/ada-stargazing.json",
		[]byte(`{"generated_at":"`+now.UTC().Format(time.RFC3339)+`","label":"ada-stargazing","routes":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	f, err := BuildFleet(ctx, s, nil, now, SnapshotPeriod)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, b := range f.Boxes {
		got[b.Label] = b.Name
	}
	if got["dennis-stenciling"] != "seamus-minding-ie" || got["ada-stargazing"] != "" || len(got) != 2 {
		t.Fatalf("fleet names = %v", got)
	}
	j, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Boxes []map[string]json.RawMessage `json:"boxes"`
	}
	if err := json.Unmarshal(j, &wire); err != nil {
		t.Fatal(err)
	}
	for _, b := range wire.Boxes {
		_, has := b["name"]
		if label := string(b["label"]); label == `"ada-stargazing"` && has {
			t.Errorf("an unnamed box published a name key: %s", j)
		}
	}
}

// TestCollectBoxIgnoresNameRegion: naming happens in the host once the
// label is final (fleet and group overrides applied), never in CollectBox,
// whose label may still be about to change.
func TestCollectBoxIgnoresNameRegion(t *testing.T) {
	b := CollectBox(nil, Probes{MachineID: "m", NameRegion: "ie"}, time.Now())
	if b.Name != "" {
		t.Errorf("CollectBox set Name %q", b.Name)
	}
}

// TestStatusPageRendersNameAsText: a box with a display name shows the name
// with its label beneath in a muted .box-label element; both go through
// asText, never innerHTML, because a report is box-written and the page must
// not trust it.
func TestStatusPageRendersNameAsText(t *testing.T) {
	html, err := assetsFS.ReadFile("assets/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(html)
	start := strings.Index(page, "function renderBoxes(")
	if start < 0 {
		t.Fatal("renderBoxes not found")
	}
	end := strings.Index(page[start:], "\n  }\n")
	body := page[start : start+end]
	for _, want := range []string{"asText(b.name)", `"box-label"`, "asText(b.label)"} {
		if !strings.Contains(body, want) {
			t.Errorf("renderBoxes lacks %s", want)
		}
	}
	if strings.Contains(body, "innerHTML") {
		t.Error("renderBoxes uses innerHTML")
	}
	css, err := assetsFS.ReadFile("assets/status.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), ".box-label") {
		t.Error("status.css defines no .box-label")
	}
}

// TestUKVerbsCarryBridlepathing: Paul's own addition to the uk list
// (2026-10-25, discussion 395), in place of tidying.
func TestUKVerbsCarryBridlepathing(t *testing.T) {
	has := map[string]bool{}
	for _, w := range nameThemes["uk"].verbs {
		has[w] = true
	}
	if !has["bridlepathing"] || has["tidying"] {
		t.Errorf("uk verbs: bridlepathing %v, tidying %v; want true, false", has["bridlepathing"], has["tidying"])
	}
}
