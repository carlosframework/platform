// approved_fleet_secrets_copy_test.go
package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The copy gate of the fleet secrets key feature (amadan carlos/platform
// #366, plan 2026-10-29-fleet-secrets-key.md Task 0), over its one deck. It is
// approved_rootfs_copy_test.go's gate with this deck's path and id prefix:
//
//   - TestFleetSecretsCopyRecordIsComplete: the deck names exactly
//     fleetSecretsCopyIDs;
//   - TestFleetSecretsCopyHasNoEmDash: no em dash and no en dash in a text;
//   - TestFleetSecretsCopyBuiltIsApproved: an id in fleetSecretsCopyBuilt is
//     an approved row, so no pending string reaches code or docs;
//   - TestFleetSecretsCopyBuiltIsApplied: a built row's text is in the file it
//     names.
const fleetSecretsCopyRecordPath = "docs/superpowers/plans/2026-10-29-fleet-secrets-key-copy.md"

// Canonical ids only: two digits from C01 to C99, three digits from C100. No
// leading zero on a three-digit id, no C00.
var fleetSecretsCopyIDPattern = regexp.MustCompile(`^FSK-C(0[1-9]|[1-9][0-9]{1,2})$`)

// fleetSecretsCopyIDs is the deck's inventory, pinned as a literal list in the
// deck's order. A struck row stays in it: the deck keeps the row for history.
var fleetSecretsCopyIDs = []string{
	"FSK-C01", "FSK-C02", "FSK-C03", "FSK-C04",
	"FSK-C05", "FSK-C06", "FSK-C07", "FSK-C08",
	"FSK-C09", "FSK-C10", "FSK-C11", "FSK-C12",
	"FSK-C13", "FSK-C14", "FSK-C15", "FSK-C16",
	"FSK-C17", "FSK-C18", "FSK-C19", "FSK-C20",
	"FSK-C21", "FSK-C22", "FSK-C23", "FSK-C24",
	"FSK-C25", "FSK-C26", "FSK-C27", "FSK-C28",
	"FSK-C29", "FSK-C30", "FSK-C31", "FSK-C32",
	"FSK-C33", "FSK-C34", "FSK-C35", "FSK-C36",
	"FSK-C37", "FSK-C38", "FSK-C39", "FSK-C40",
	"FSK-C41", "FSK-C42", "FSK-C43", "FSK-C44",
	"FSK-C45", "FSK-C46", "FSK-C47", "FSK-C48",
	"FSK-C49", "FSK-C50", "FSK-C51", "FSK-C52",
	"FSK-C53", "FSK-C54", "FSK-C55", "FSK-C56",
	"FSK-C57", "FSK-C58", "FSK-C59", "FSK-C60",
	"FSK-C61", "FSK-C62", "FSK-C63", "FSK-C64",
	"FSK-C65", "FSK-C66", "FSK-C67", "FSK-C68",
	"FSK-C69", "FSK-C70", "FSK-C71", "FSK-C72",
}

// fleetSecretsCopyStatuses are the statuses the deck may carry: the rootfs
// deck's three, so a superseded row can be struck rather than deleted.
var fleetSecretsCopyStatuses = []string{"pending", "approved", "struck"}

// fleetSecretsCopyBuilt is every id whose text the code or docs carry. The
// task that writes a row's text adds its id here in the same commit, once the
// row is approved. Task 3 built the door, BYO page and fleet page rows; Task 4 the CLI rows;
// Task 5 sealKeyFor's refusals and the config door's; Task 6a the store and
// email doors' keyless-fleet refusals; Task 6b the relay's; Task 7 the move refusal; Task 9 the REASON cells; Task 10 the docs.
// FSK-C12 and FSK-C62 are struck and no longer built (managed fleets 1b
// Task 6: the drain verb and drain-first leak advice replaced them).
var fleetSecretsCopyBuilt = []string{
	"FSK-C01", "FSK-C02", "FSK-C03", "FSK-C04",
	"FSK-C05", "FSK-C06", "FSK-C07", "FSK-C08",
	"FSK-C09", "FSK-C10", "FSK-C11",
	"FSK-C13", "FSK-C14", "FSK-C15", "FSK-C16",
	"FSK-C17", "FSK-C18", "FSK-C19", "FSK-C20",
	"FSK-C21", "FSK-C22", "FSK-C23", "FSK-C24",
	"FSK-C25", "FSK-C26", "FSK-C27", "FSK-C28",
	"FSK-C29", "FSK-C30", "FSK-C31", "FSK-C32",
	"FSK-C33", "FSK-C34", "FSK-C35", "FSK-C36",
	"FSK-C37", "FSK-C38", "FSK-C39", "FSK-C40",
	"FSK-C41", "FSK-C42", "FSK-C43", "FSK-C44",
	"FSK-C45", "FSK-C46", "FSK-C47", "FSK-C48", "FSK-C49", "FSK-C50",
	"FSK-C51", "FSK-C52", "FSK-C53", "FSK-C54", "FSK-C55",
	"FSK-C56", "FSK-C57", "FSK-C58", "FSK-C59", "FSK-C60",
	"FSK-C61", "FSK-C63", "FSK-C64", "FSK-C65",
	"FSK-C66", "FSK-C67", "FSK-C68", "FSK-C69", "FSK-C70",
	"FSK-C71", "FSK-C72",
}

func mustParseFleetSecretsRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(fleetSecretsCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTableStatuses(string(raw), fleetSecretsCopyRecordPath, fleetSecretsCopyIDPattern, "an FSK-C<nn>", fleetSecretsCopyStatuses...)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestFleetSecretsCopyIDPattern(t *testing.T) {
	for _, ok := range []string{"FSK-C01", "FSK-C99", "FSK-C100"} {
		if !fleetSecretsCopyIDPattern.MatchString(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"FSK-C1", "FSK-C00", "FSK-C001", "FSK-C1000", "FSK-1-C01", "RFS-1-C01", "fsk-c01"} {
		if fleetSecretsCopyIDPattern.MatchString(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestFleetSecretsCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseFleetSecretsRecord(t), fleetSecretsCopyIDs))
}

func TestFleetSecretsCopyHasNoEmDash(t *testing.T) {
	rows := mustParseFleetSecretsRecord(t)
	reportAll(t, checkMovesNoEmDash(rows))
	for _, r := range rows {
		if strings.ContainsRune(r.Text, '\u2013') {
			t.Errorf("%s: the text holds an en dash", r.ID)
		}
	}
}

func TestFleetSecretsCopyBuiltIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseFleetSecretsRecord(t), fleetSecretsCopyBuilt))
}

// fleetSecretsAppliedText is a row's text as the code prints it: the deck
// writes a newline as a literal backslash-n, and Markdown needs a backslash
// before a pipe inside a table cell, which Go must not print.
func fleetSecretsAppliedText(s string) string {
	return strings.NewReplacer(`\n`, "\n", `\|`, "|").Replace(s)
}

func TestFleetSecretsCopyAppliedTextUnescapes(t *testing.T) {
	if got, want := fleetSecretsAppliedText(`a \| b\nc`), "a | b\nc"; got != want {
		t.Errorf("fleetSecretsAppliedText = %q, want %q", got, want)
	}
}

// fleetSecretsCopyMoved is a built row whose text has moved out of the file
// the deck names, keyed by id: the deck's file, then where the text lives
// now. The deck is a plan record and is not edited after the fact. Console
// secrets Task 4 moved the config PUT door's sealed_to refusals into the
// shared config write check.
var fleetSecretsCopyMoved = map[string][2]string{
	"FSK-C39": {"internal/console/apiconfig.go", "internal/console/configwrite.go"},
	"FSK-C40": {"internal/console/apiconfig.go", "internal/console/configwrite.go"},
	"FSK-C41": {"internal/console/apiconfig.go", "internal/console/configwrite.go"},
	"FSK-C42": {"internal/console/apiconfig.go", "internal/console/configwrite.go"},
}

func TestFleetSecretsCopyBuiltIsApplied(t *testing.T) {
	rows := builtRows(mustParseFleetSecretsRecord(t), fleetSecretsCopyBuilt)
	moved := 0
	for i := range rows {
		rows[i].Text = fleetSecretsAppliedText(rows[i].Text)
		if m, ok := fleetSecretsCopyMoved[rows[i].ID]; ok {
			if rows[i].Path() != m[0] {
				t.Errorf("%s: the deck names %s, not %s; the move entry is stale", rows[i].ID, rows[i].Path(), m[0])
			}
			rows[i].File = m[1]
			moved++
		}
	}
	if moved != len(fleetSecretsCopyMoved) {
		t.Errorf("%d of %d moved rows are built rows", moved, len(fleetSecretsCopyMoved))
	}
	reportAll(t, checkRunApplied(rows, "."))
}
