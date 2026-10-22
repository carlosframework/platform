// approved_db_forward_copy_test.go
package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The copy gate of the db region forward plans (spec 2026-10-22 §10), the
// region HA 2b gate over this record:
//
//   - TestDBForwardCopyRecordIsComplete: the record names exactly
//     dbForwardCopyIDs;
//   - TestDBForwardCopyHasNoEmDash;
//   - TestDBForwardBuiltCopyIsApproved: an id in dbForwardCopyBuilt is an
//     approved row. No pending string reaches code or docs;
//   - TestDBForwardBuiltCopyIsApplied: a built row's text is in the file it
//     names.
const dbForwardCopyRecordPath = "docs/superpowers/plans/2026-10-22-db-region-forward-copy.md"

var dbForwardCopyIDPattern = regexp.MustCompile(`^DBF-[0-9]+$`)

// dbForwardCopyIDs is the record's inventory, pinned: DBF-1 to DBF-16,
// DBF-21, DBF-22, DBF-30, DBF-31 and DBF-32. Plan 3 adds its pull rows here.
var dbForwardCopyIDs = func() []string {
	ids := make([]string, 0, 21)
	for i := 1; i <= 16; i++ {
		ids = append(ids, "DBF-"+strconv.Itoa(i))
	}
	return append(ids, "DBF-21", "DBF-22", "DBF-30", "DBF-31", "DBF-32")
}()

// dbForwardCopyBuilt is every id whose text the code or docs carry. The task
// that writes a row's text adds its id here in the same commit, once Paul has
// approved the row.
var dbForwardCopyBuilt = []string{}

func mustParseDBForwardRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(dbForwardCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), dbForwardCopyRecordPath, dbForwardCopyIDPattern, "a DBF-<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestDBForwardCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseDBForwardRecord(t), dbForwardCopyIDs))
}

func TestDBForwardCopyHasNoEmDash(t *testing.T) {
	reportAll(t, checkMovesNoEmDash(mustParseDBForwardRecord(t)))
}

func TestDBForwardBuiltCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseDBForwardRecord(t), dbForwardCopyBuilt))
}

func TestDBForwardBuiltCopyIsApplied(t *testing.T) {
	rows := builtRows(mustParseDBForwardRecord(t), dbForwardCopyBuilt)
	for i := range rows {
		rows[i].Text = strings.ReplaceAll(rows[i].Text, `\n`, "\n")
	}
	reportAll(t, checkRunApplied(rows, "."))
}
