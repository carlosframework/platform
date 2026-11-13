package main

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"testing"
)

// memberBackupsCopyRecordPath is the member backups slice 1 copy record
// (#898): the 33 strings Paul approved unedited in the copy review of
// 2026-11-11, for the Backups section on the instance page, its Download
// button (slice 1b) and `carlos instances backups` (Task 5), and the 34th,
// backups.cli.needinstance, approved unedited in a later review that day.
const memberBackupsCopyRecordPath = "docs/superpowers/plans/member-backups-slice1-copy.json"

// memberBackupsCopyIDs is the record's applied inventory, pinned as a
// literal: every entry here must be in the file the record names, byte for
// byte.
var memberBackupsCopyIDs = []string{
	"backups.heading",
	"backups.saved.label", "backups.saved.today",
	"backups.history.label", "backups.history.detail",
	"backups.test.label", "backups.test.none",
	"backups.keep.heading", "backups.keep.db", "backups.keep.files",
	"backups.chip.copied", "backups.chip.notcopied", "backups.chip.notshown",
	"backups.chip.nothingyet", "backups.chip.unavailable",
	"backups.why.nosleep", "backups.why.ownaddress", "backups.why.notinstance",
	"backups.why.demo", "backups.why.pooled", "backups.why.fleet",
	"backups.why.otherregion", "backups.why.nothingyet",
	"backups.cli.summary", "backups.cli.latest", "backups.cli.at",
	"backups.cli.heading", "backups.cli.needinstance",
}

// memberBackupsPendingIDs are approved entries no file holds yet, each
// with the slice that applies it. That slice moves its ids from here into
// memberBackupsCopyIDs, so the check below then covers them.
var memberBackupsPendingIDs = map[string]string{
	"backups.download":       "slice 1b",
	"backups.preparing":      "slice 1b",
	"backups.preparing.note": "slice 1b",
	"backups.ready":          "slice 1b",
	"backups.ready.note":     "slice 1b",
	"backups.toolarge":       "slice 1b",
}

// Every applied member backups string is present, byte for byte, in the
// file the record names; the record names exactly the applied and pending
// ids, each once, so a string can't drop out of the approval unnoticed.
func TestApprovedMemberBackupsCopy(t *testing.T) {
	raw, err := os.ReadFile(memberBackupsCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopyWithPending(t, raw, memberBackupsCopyIDs, memberBackupsPendingIDs)
}

// checkApprovedCopyWithPending is checkApprovedCopy for a record some of
// whose entries a later slice or task applies: each entry's "pending" must
// be the one pending names for its id (none for an applied id), and the
// applied entries alone go through checkApprovedCopy against applied.
func checkApprovedCopyWithPending(t *testing.T, raw []byte, applied []string, pending map[string]string) {
	t.Helper()
	var rec map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		ID      string `json:"id"`
		Pending string `json:"pending"`
	}
	if err := json.Unmarshal(rec["entries"], &entries); err != nil {
		t.Fatal(err)
	}
	var kept []json.RawMessage
	var all []json.RawMessage
	if err := json.Unmarshal(rec["entries"], &all); err != nil {
		t.Fatal(err)
	}
	var pendingSeen []string
	for i, e := range entries {
		slice, isPending := pending[e.ID]
		if e.Pending != slice {
			t.Errorf("%s: the record says pending %q, the test %q", e.ID, e.Pending, slice)
		}
		if isPending {
			pendingSeen = append(pendingSeen, e.ID)
			continue
		}
		kept = append(kept, all[i])
	}
	sort.Strings(pendingSeen)
	var wantPending []string
	for id := range pending {
		wantPending = append(wantPending, id)
	}
	sort.Strings(wantPending)
	if !slices.Equal(pendingSeen, wantPending) {
		t.Errorf("pending entries in the record = %v, want %v", pendingSeen, wantPending)
	}

	// The applied entries alone go through the shared check: it fails on
	// an entry the pinned list lacks, a pinned id the record lacks, a
	// duplicate, and a text the named file doesn't hold.
	var err error
	rec["entries"], err = json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	only, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopy(t, only, ".", applied, nil)
}
