// approved_share_copy_test.go
package main

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// The copy gate of public shares (plan Task 8). The record is a markdown
// table in the moves record's format, read with the moves gate's parser and
// checked with its helpers, as the devbox gate is:
//
//   - TestShareCopyRecordIsComplete: the record names exactly SH-C1 to SH-C38;
//   - TestShareBuiltCopyIsApproved: a built id is an approved row;
//   - TestShareBuiltCopyIsApplied: a built row's text is in the file it names;
//   - TestShareCopyHasNoEmDash.
const shareCopyRecordPath = "docs/superpowers/plans/2026-11-28-public-share-copy.md"

var shareCopyIDPattern = regexp.MustCompile(`^SH-C[1-9][0-9]*$`)

var shareCopyIDs = func() []string {
	ids := make([]string, 0, 38)
	for i := 1; i <= 38; i++ {
		ids = append(ids, "SH-C"+strconv.Itoa(i))
	}
	return ids
}()

// shareCopyBuilt is every row the code or docs carry: all of them.
var shareCopyBuilt = shareCopyIDs

func mustParseShareRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(shareCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), shareCopyRecordPath, shareCopyIDPattern, "an SH-C<n>")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestShareCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseShareRecord(t), shareCopyIDs))
}

func TestShareCopyHasNoEmDash(t *testing.T) {
	reportAll(t, checkMovesNoEmDash(mustParseShareRecord(t)))
}

func TestShareBuiltCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseShareRecord(t), shareCopyBuilt))
}

func TestShareBuiltCopyIsApplied(t *testing.T) {
	reportAll(t, checkRunApplied(builtRows(mustParseShareRecord(t), shareCopyBuilt), "."))
}
