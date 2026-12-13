package main

import (
	"os"
	"testing"
)

// egressNamesCopyRecordPath is #1732's copy record: every string of the
// egress names deck, approved by Paul in copy review on 2026-12-12 with
// no edits.
const egressNamesCopyRecordPath = "docs/superpowers/plans/2026-12-12-egress-names-copy.json"

// egressNamesCopyIDs is the record's inventory, pinned as a literal.
var egressNamesCopyIDs = []string{"EN-01", "EN-02", "EN-03", "EN-04", "EN-05", "EN-06", "EN-07", "EN-08", "EN-09", "EN-10", "EN-11", "EN-12", "EN-13", "EN-14", "EN-15", "EN-16", "EN-17", "EN-18", "EN-19", "EN-20", "EN-21", "EN-22", "EN-23", "EN-24", "EN-25", "EN-26", "EN-27", "EN-28", "EN-29"}

// egressNamesCopyFragments are the entries that are part of a longer
// literal: the --egress-allow part of the apps set usage line, and the
// ruling A3 sentence inside the cli.md names paragraph (EN-24).
var egressNamesCopyFragments = map[string]bool{"EN-01": true, "EN-29": true}

// Every approved egress names string is present, byte for byte, in the
// file the record names.
func TestEgressNamesCopyIsApplied(t *testing.T) {
	raw, err := os.ReadFile(egressNamesCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopy(t, raw, ".", egressNamesCopyIDs, egressNamesCopyFragments)
}
