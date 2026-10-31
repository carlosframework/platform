// approved_tunnel_websockets_copy_test.go
package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The copy gate of the tunnel WebSockets feature (plan
// 2026-10-30-tunnel-websockets.md Task 0), over its one deck. It is
// approved_fleet_routes_copy_test.go's gate with this deck's path and id
// prefix, and no const-floor rows (no TWS row has a placeholder):
//
//   - TestTunnelWebSocketsCopyRecordIsComplete: the deck names exactly
//     tunnelWebSocketsCopyIDs;
//   - TestTunnelWebSocketsCopyHasNoEmDash: no em dash and no en dash in a text;
//   - TestTunnelWebSocketsCopyBuiltIsApproved: an id in
//     tunnelWebSocketsCopyBuilt is an approved row, so no pending string
//     reaches code or docs;
//   - TestTunnelWebSocketsCopyBuiltIsApplied: a built row's text is in the
//     file it names.
const tunnelWebSocketsCopyRecordPath = "docs/superpowers/plans/2026-10-30-tunnel-websockets-copy.md"

// Canonical ids only: two digits from C01 to C99, three digits from C100. No
// leading zero on a three-digit id, no C00.
var tunnelWebSocketsCopyIDPattern = regexp.MustCompile(`^TWS-C(0[1-9]|[1-9][0-9]{1,2})$`)

// tunnelWebSocketsCopyIDs is the deck's inventory, pinned as a literal list in
// the deck's order. A struck row stays in it: the deck keeps the row for
// history.
var tunnelWebSocketsCopyIDs = []string{"TWS-C01", "TWS-C02", "TWS-C03"}

// tunnelWebSocketsCopyStatuses are the statuses the deck may carry: the
// rootfs deck's three, so a superseded row can be struck rather than deleted.
var tunnelWebSocketsCopyStatuses = []string{"pending", "approved", "struck"}

// tunnelWebSocketsCopyBuilt is every id whose text the code or docs carry.
// The task that writes a row's text adds its id here in the same commit, once
// the row is approved. Task 5 builds all three (TWS-C01 to TWS-C03).
var tunnelWebSocketsCopyBuilt = []string{"TWS-C01", "TWS-C02", "TWS-C03"}

func mustParseTunnelWebSocketsRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(tunnelWebSocketsCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTableStatuses(string(raw), tunnelWebSocketsCopyRecordPath, tunnelWebSocketsCopyIDPattern, "a TWS-C<nn>", tunnelWebSocketsCopyStatuses...)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestTunnelWebSocketsCopyIDPattern(t *testing.T) {
	for _, ok := range []string{"TWS-C01", "TWS-C99", "TWS-C100"} {
		if !tunnelWebSocketsCopyIDPattern.MatchString(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"TWS-C1", "TWS-C00", "TWS-C001", "TWS-C1000", "TWS-1-C01", "FPR-C01", "tws-c01"} {
		if tunnelWebSocketsCopyIDPattern.MatchString(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestTunnelWebSocketsCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseTunnelWebSocketsRecord(t), tunnelWebSocketsCopyIDs))
}

func TestTunnelWebSocketsCopyHasNoEmDash(t *testing.T) {
	rows := mustParseTunnelWebSocketsRecord(t)
	reportAll(t, checkMovesNoEmDash(rows))
	for _, r := range rows {
		if strings.ContainsRune(r.Text, '–') {
			t.Errorf("%s: the text holds an en dash", r.ID)
		}
	}
}

func TestTunnelWebSocketsCopyBuiltIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseTunnelWebSocketsRecord(t), tunnelWebSocketsCopyBuilt))
}

// tunnelWebSocketsAppliedText is a row's text as the code prints it: the deck
// writes a newline as a literal backslash-n, and Markdown needs a backslash
// before a pipe inside a table cell, which Go must not print.
func tunnelWebSocketsAppliedText(s string) string {
	return strings.NewReplacer(`\n`, "\n", `\|`, "|").Replace(s)
}

func TestTunnelWebSocketsCopyAppliedTextUnescapes(t *testing.T) {
	if got, want := tunnelWebSocketsAppliedText(`a \| b\nc`), "a | b\nc"; got != want {
		t.Errorf("tunnelWebSocketsAppliedText = %q, want %q", got, want)
	}
}

func TestTunnelWebSocketsCopyBuiltIsApplied(t *testing.T) {
	rows := builtRows(mustParseTunnelWebSocketsRecord(t), tunnelWebSocketsCopyBuilt)
	for i := range rows {
		rows[i].Text = tunnelWebSocketsAppliedText(rows[i].Text)
	}
	reportAll(t, checkRunApplied(rows, "."))
}
