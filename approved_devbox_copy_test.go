// approved_devbox_copy_test.go
package main

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// The copy gate of devbox mode (devbox plan Task 1). The deck is a markdown
// table in the moves record's format, read with the moves gate's parser and
// checked with its helpers, so "applied" means the same thing in every gate:
//
//   - TestDevboxCopyRecordIsComplete: the deck names exactly DBX-C1 to
//     DBX-C93;
//   - TestDevboxBuiltCopyIsApproved: an id in devboxCopyBuilt is an approved
//     row (a string reaches code only after Paul has approved it);
//   - TestDevboxBuiltCopyIsApplied: a built row's text is in the file it
//     names;
//   - TestDevboxCopyHasNoEmDash.
const devboxCopyRecordPath = "docs/superpowers/plans/2026-10-30-devbox-mode-copy.md"

var devboxCopyIDPattern = regexp.MustCompile(`^DBX-C[1-9][0-9]*$`)

// devboxCopyIDs is the deck's inventory: DBX-C1 to DBX-C93, pinned.
var devboxCopyIDs = func() []string {
	ids := make([]string, 0, 93)
	for i := 1; i <= 93; i++ {
		ids = append(ids, "DBX-C"+strconv.Itoa(i))
	}
	return ids
}()

// devboxCopyBuilt is every deck id whose text the code or docs now carry.
// The task that writes a row's text adds its id here in the same commit.
var devboxCopyBuilt = []string{
	"DBX-C1", "DBX-C2", "DBX-C3", "DBX-C4", "DBX-C5", "DBX-C6", "DBX-C7", "DBX-C8", "DBX-C9", "DBX-C10", "DBX-C11", "DBX-C12", "DBX-C13", "DBX-C14", "DBX-C15", "DBX-C16", "DBX-C17", "DBX-C18", "DBX-C19", "DBX-C20", "DBX-C21", "DBX-C22", "DBX-C23", "DBX-C24", "DBX-C25", "DBX-C26", "DBX-C27", "DBX-C28", "DBX-C29", "DBX-C30", "DBX-C31", "DBX-C32", "DBX-C33", "DBX-C34", "DBX-C35", "DBX-C36", "DBX-C37", "DBX-C38", "DBX-C39", "DBX-C40", "DBX-C41", "DBX-C42", "DBX-C43", "DBX-C44", "DBX-C45", "DBX-C46", "DBX-C47", "DBX-C48", "DBX-C49", "DBX-C50", "DBX-C51", "DBX-C52", "DBX-C53", "DBX-C54", "DBX-C55", "DBX-C56", "DBX-C57",
	// macOS (#488)
	"DBX-C58", "DBX-C59", "DBX-C60", "DBX-C61", "DBX-C62", "DBX-C63", "DBX-C64", "DBX-C65", "DBX-C66", "DBX-C67", "DBX-C68", "DBX-C69", "DBX-C70", "DBX-C71", "DBX-C72", "DBX-C73", "DBX-C74", "DBX-C75", "DBX-C76", "DBX-C77", "DBX-C78", "DBX-C79", "DBX-C80", "DBX-C81", "DBX-C82", "DBX-C83", "DBX-C84", "DBX-C85", "DBX-C86", "DBX-C87", "DBX-C88", "DBX-C89", "DBX-C90", "DBX-C91", "DBX-C92", "DBX-C93",
}

func mustParseDevboxRecord(t *testing.T) []copyRow {
	t.Helper()
	raw, err := os.ReadFile(devboxCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parseCopyTable(string(raw), devboxCopyRecordPath, devboxCopyIDPattern, "a DBX-C<n>")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("%s has no rows", devboxCopyRecordPath)
	}
	return rows
}

func TestDevboxCopyRecordIsComplete(t *testing.T) {
	reportAll(t, checkMovesInventory(mustParseDevboxRecord(t), devboxCopyIDs))
}

func TestDevboxCopyHasNoEmDash(t *testing.T) {
	reportAll(t, checkMovesNoEmDash(mustParseDevboxRecord(t)))
}

// A built id names a row, once, and the row is approved.
func TestDevboxBuiltCopyIsApproved(t *testing.T) {
	reportAll(t, checkRunBuilt(mustParseDevboxRecord(t), devboxCopyBuilt))
}

func TestDevboxBuiltCopyIsApplied(t *testing.T) {
	reportAll(t, checkRunApplied(builtRows(mustParseDevboxRecord(t), devboxCopyBuilt), "."))
}
