package main

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The fleet record labels deck (#1008 option B). Luna reviewed it on
// 2026-11-14 by Paul's delegation, so every C key is approved and its text
// must be in the code. The docs.* entries wait for Paul's own review and
// are not checked here.
const fleetRecordLabelsCopyDeck = "docs/drafts/fleet-record-labels/strings.json"

const fleetRecordLabelsApproved = "approved (Luna, by Paul's delegation)"

// fleetRecordLabelsNotInDeck is every C key the deck leaves out on purpose:
// C46, the console's copy of C31's reasons, held word for word to C31 by
// TestInstancesLabelConsoleReasonsMatchTheCLI.
var fleetRecordLabelsNotInDeck = []string{"C46"}

// fleetRecordLabelsMustCover are keys whose applied-text coverage this test
// exists to keep: C40 and C41 replaced the guard's refusals SR-4-C96 and
// SR-4-C95, which left the stateless replicas built list.
var fleetRecordLabelsMustCover = []string{"C40", "C41"}

type fleetRecordLabelsEntry struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Status string `json:"status"`
}

func fleetRecordLabelsDeck(t *testing.T) []fleetRecordLabelsEntry {
	t.Helper()
	raw, err := os.ReadFile(fleetRecordLabelsCopyDeck)
	if err != nil {
		t.Fatal(err)
	}
	var deck []fleetRecordLabelsEntry
	if err := json.Unmarshal(raw, &deck); err != nil {
		t.Fatal(err)
	}
	return deck
}

// fleetRecordLabelsLogPrefix is the prefix the code puts before a box log
// line's deck text (the deck's notes say "the log adds ..."). The check
// holds the whole line, prefix and text, so the text cannot drift.
var fleetRecordLabelsLogPrefix = map[string]string{
	"C44": "activator: ",
	"C45": "activator: ERROR: ",
}

// fleetRecordLabelsKey is an entry's C key: C38.door and C31.unit are forms
// of C38 and C31, marked under the bare key.
var fleetRecordLabelsKey = regexp.MustCompile(`^(C[0-9]{2})(\.[a-z_]+)?$`)

// fleetRecordLabelsRows returns the deck's C entries, each with the files
// that carry its key's marker. It fails the test if a C key is missing from
// the deck, named twice, or not approved.
func fleetRecordLabelsRows(t *testing.T) (entries []fleetRecordLabelsEntry, files map[string][]string) {
	t.Helper()
	marks := instancesLabelCopyMarks(t, ".")
	files = map[string][]string{}
	seen := map[string]bool{}
	for _, e := range fleetRecordLabelsDeck(t) {
		m := fleetRecordLabelsKey.FindStringSubmatch(e.ID)
		if m == nil {
			if !strings.HasPrefix(e.ID, "docs.") {
				t.Errorf("%s: not a C key or a docs entry", e.ID)
			}
			continue
		}
		if seen[e.ID] {
			t.Errorf("%s is in the deck twice", e.ID)
		}
		seen[e.ID], seen[m[1]] = true, true
		if e.Status != fleetRecordLabelsApproved {
			t.Errorf("%s: status %q, want %q", e.ID, e.Status, fleetRecordLabelsApproved)
		}
		if p, ok := fleetRecordLabelsLogPrefix[e.ID]; ok {
			e.Text = p + e.Text
		}
		entries = append(entries, e)
		if _, done := files[m[1]]; done {
			continue
		}
		set := map[string]bool{}
		for _, line := range marks[m[1]] {
			path, _, _ := strings.Cut(line, ":")
			set[path] = true
		}
		for p := range set {
			files[m[1]] = append(files[m[1]], p)
		}
		sort.Strings(files[m[1]])
		if len(files[m[1]]) == 0 {
			t.Errorf("%s: no marker in the code", m[1])
		}
	}
	for _, k := range instancesLabelCopyKeys {
		left := false
		for _, n := range fleetRecordLabelsNotInDeck {
			left = left || n == k
		}
		if !left && !seen[k] {
			t.Errorf("%s has no entry in %s", k, fleetRecordLabelsCopyDeck)
		}
	}
	return entries, files
}

// TestFleetRecordLabelsApprovedCopyApplied holds the approved text in the
// code with the shared applied-text check (checkRunApplied): every C entry's
// exact text is spoken by a string expression in a file that carries its
// key's marker, and every such file speaks one of its key's entries, so a
// marker cannot sit on text that drifted.
func TestFleetRecordLabelsApprovedCopyApplied(t *testing.T) {
	entries, files := fleetRecordLabelsRows(t)
	byFile := map[string]bool{} // key + "\x00" + file, spoken there
	covered := map[string]bool{}
	var problems []string
	for _, e := range entries {
		key := fleetRecordLabelsKey.FindStringSubmatch(e.ID)[1]
		var misses []string
		for _, f := range files[key] {
			got := checkRunApplied([]copyRow{{ID: e.ID, File: f, Text: e.Text, Status: "approved"}}, ".")
			if len(got) == 0 {
				byFile[key+"\x00"+f] = true
				covered[e.ID] = true
			}
			misses = append(misses, got...)
		}
		if !covered[e.ID] {
			problems = append(problems, misses...)
		}
	}
	for key, fs := range files {
		for _, f := range fs {
			if !byFile[key+"\x00"+f] {
				problems = append(problems, key+": "+f+" carries the marker but speaks none of its approved text")
			}
		}
	}
	for _, k := range fleetRecordLabelsMustCover {
		if !covered[k] {
			problems = append(problems, k+": no applied-text coverage")
		}
	}
	sort.Strings(problems)
	reportAll(t, problems)
}

// Every C key carries the approved marker, not the draft one, once the
// deck says it is approved.
func TestFleetRecordLabelsApprovedMarkers(t *testing.T) {
	draft := regexp.MustCompile(`draft for copy review \(C[0-9]{2}\)`)
	for key, lines := range instancesLabelCopyMarks(t, ".") {
		for _, line := range lines {
			path, _, _ := strings.Cut(line, ":")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if draft.Match(raw) {
				t.Errorf("%s: %s still has a draft marker", key, path)
			}
		}
	}
}

func TestFleetRecordLabelsCopyHasNoEmDash(t *testing.T) {
	raw, err := os.ReadFile(fleetRecordLabelsCopyDeck)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "—") {
		t.Fatal("copy deck contains an em dash")
	}
}
