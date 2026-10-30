// approved_fleet_routes_copy_test.go
package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The copy gate of the fleet public routes feature (plan
// 2026-10-30-fleet-public-routes.md Task 0), over its one deck. It is
// approved_fleet_secrets_copy_test.go's gate with this deck's path and id
// prefix:
//
//   - TestFleetRoutesCopyRecordIsComplete: the deck names exactly
//     fleetRoutesCopyIDs;
//   - TestFleetRoutesCopyHasNoEmDash: no em dash and no en dash in a text;
//   - TestFleetRoutesCopyBuiltIsApproved: an id in fleetRoutesCopyBuilt is an
//     approved row, so no pending string reaches code or docs;
//   - TestFleetRoutesCopyBuiltIsApplied: a built row's text is in the file it
//     names.
const fleetRoutesCopyRecordPath = "docs/superpowers/plans/2026-10-30-fleet-public-routes-copy.md"

// Canonical ids only: two digits from C01 to C99, three digits from C100. No
// leading zero on a three-digit id, no C00.
var fleetRoutesCopyIDPattern = regexp.MustCompile(`^FPR-C(0[1-9]|[1-9][0-9]{1,2})$`)

// fleetRoutesCopyIDs is the deck's inventory, pinned as a literal list in the
// deck's order. A struck row stays in it: the deck keeps the row for history.
var fleetRoutesCopyIDs = []string{
	"FPR-C01", "FPR-C02", "FPR-C03", "FPR-C04",
	"FPR-C05", "FPR-C06", "FPR-C07", "FPR-C08",
}

// fleetRoutesCopyStatuses are the statuses the deck may carry: the rootfs
// deck's three, so a superseded row can be struck rather than deleted.
var fleetRoutesCopyStatuses = []string{"pending", "approved", "struck"}

// fleetRoutesCopyBuilt is every id whose text the code or docs carry. The
// task that writes a row's text adds its id here in the same commit, once the
// row is approved. Task 3 builds the CLI refusal (FPR-C01); Task 8 the floor
// rows (FPR-C02 to FPR-C05); Task 9 the fleet-create barrier (FPR-C06,
// FPR-C07); Task 11 the REASON cell (FPR-C08).
var fleetRoutesCopyBuilt = []string{"FPR-C01", "FPR-C02", "FPR-C03", "FPR-C04", "FPR-C05", "FPR-C06", "FPR-C07", "FPR-C08"}

func mustParseFleetRoutesRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(fleetRoutesCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTableStatuses(string(raw), fleetRoutesCopyRecordPath, fleetRoutesCopyIDPattern, "an FPR-C<nn>", fleetRoutesCopyStatuses...)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestFleetRoutesCopyIDPattern(t *testing.T) {
	for _, ok := range []string{"FPR-C01", "FPR-C99", "FPR-C100"} {
		if !fleetRoutesCopyIDPattern.MatchString(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"FPR-C1", "FPR-C00", "FPR-C001", "FPR-C1000", "FPR-1-C01", "FSK-C01", "fpr-c01"} {
		if fleetRoutesCopyIDPattern.MatchString(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestFleetRoutesCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseFleetRoutesRecord(t), fleetRoutesCopyIDs))
}

func TestFleetRoutesCopyHasNoEmDash(t *testing.T) {
	rows := mustParseFleetRoutesRecord(t)
	reportAll(t, checkMovesNoEmDash(rows))
	for _, r := range rows {
		if strings.ContainsRune(r.Text, '–') {
			t.Errorf("%s: the text holds an en dash", r.ID)
		}
	}
}

func TestFleetRoutesCopyBuiltIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseFleetRoutesRecord(t), fleetRoutesCopyBuilt))
}

// fleetRoutesAppliedText is a row's text as the code prints it: the deck
// writes a newline as a literal backslash-n, and Markdown needs a backslash
// before a pipe inside a table cell, which Go must not print.
func fleetRoutesAppliedText(s string) string {
	return strings.NewReplacer(`\n`, "\n", `\|`, "|").Replace(s)
}

func TestFleetRoutesCopyAppliedTextUnescapes(t *testing.T) {
	if got, want := fleetRoutesAppliedText(`a \| b\nc`), "a | b\nc"; got != want {
		t.Errorf("fleetRoutesAppliedText = %q, want %q", got, want)
	}
}

// fleetRoutesConstFloorRows are the rows whose text is a const with the
// floor written in where the row has its %s (FPR-C05, the flag help: a const
// cannot format), as RD-32 writes v0.31.0. The gate fills the %s with
// "v"+release.FleetForwardFloor.String() before it looks for the text, so a
// re-pinned floor that the const does not follow fails here.
var fleetRoutesConstFloorRows = map[string]bool{"FPR-C05": true}

func TestFleetRoutesCopyBuiltIsApplied(t *testing.T) {
	rows := builtRows(mustParseFleetRoutesRecord(t), fleetRoutesCopyBuilt)
	for i := range rows {
		rows[i].Text = fleetRoutesAppliedText(rows[i].Text)
		if fleetRoutesConstFloorRows[rows[i].ID] {
			if strings.Count(rows[i].Text, "%s") != 1 {
				t.Errorf("%s: want exactly one %%s for the floor in %q", rows[i].ID, rows[i].Text)
			}
			rows[i].Text = strings.ReplaceAll(rows[i].Text, "%s", "v"+release.FleetForwardFloor.String())
			if rows[i].Text != release.FleetForwardFloorOverrideUsage {
				t.Errorf("%s: release.FleetForwardFloorOverrideUsage = %q, want %q", rows[i].ID, release.FleetForwardFloorOverrideUsage, rows[i].Text)
			}
		}
	}
	reportAll(t, checkRunApplied(rows, "."))
}
