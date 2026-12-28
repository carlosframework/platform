package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/alerting"
)

// memberBackups2aCopyRecordPath is the copy record of member backups slice
// 2a: the restore drill's operator alerts, approved by Paul on 2026-11-11.
const memberBackups2aCopyRecordPath = "docs/superpowers/plans/member-backups-slice2a-copy.json"

// memberBackups2aCopyIDs is the record's inventory, pinned as a literal: a
// record that loses an entry fails here even though every entry left in it
// is applied.
var memberBackups2aCopyIDs = []string{
	"rule.verify_failed.title", "rule.verify_failed.what", "rule.verify_failed.what.none",
	"rule.verify_failed.how_long", "rule.verify_failed.what_to_do",
	"rule.verify_unverified.title", "rule.verify_unverified.what", "rule.verify_unverified.what.none",
	"rule.verify_unverified.how_long", "rule.verify_unverified.what_to_do",
	"rule.verify_coverage.title", "rule.verify_coverage.what", "rule.verify_coverage.what.none",
	"rule.verify_coverage.how_long", "rule.verify_coverage.what_to_do",
	"verify.reason.record_changed", "verify.reason.moving", "verify.reason.not_reached",
	"verify.reason.nothing_replicated", "verify.reason.no_assignment", "verify.reason.restore_error",
	"verify.reason.stale", "verify.reason.plan_moved", "verify.reason.record_unreadable",
	"verify.reason.no_record",
	// The final fix wave (Fable P2-5): storage errors are unverified, not
	// failed. Pending Paul's approval of the text before merge.
	"verify.reason.storage_unavailable",
	// Pending Paul's approval of the text before merge.
	"verify.reason.import_aborted",
	"ops.hibernate_verify.flag.budget",
	"ops.hibernate_verify.flag.publish_every",
	// The second review (approved-copy-2): the Rules section's lines.
	"rules.when.verify_failed", "rules.th.verify_failed",
	"rules.when.verify_unverified", "rules.th.verify_unverified",
	"rules.when.verify_coverage", "rules.th.verify_coverage",
}

// Every approved string is in the file the record names, byte for byte, and
// each reason label is the one alerting.VerifyReasons gives its own code, so
// a label cannot sit beside the wrong reason.
func TestApprovedMemberBackups2aCopy(t *testing.T) {
	raw, err := os.ReadFile(memberBackups2aCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopy(t, raw, ".", memberBackups2aCopyIDs, nil)

	var rec struct{ Entries []struct{ ID, Text string } }
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{}
	for _, r := range alerting.VerifyReasons {
		labels[r.Code] = r.Label
	}
	reasons := 0
	for _, e := range rec.Entries {
		code, ok := strings.CutPrefix(e.ID, "verify.reason.")
		if !ok {
			continue
		}
		reasons++
		if labels[code] != e.Text {
			t.Errorf("%s: alerting.VerifyReasons gives %q, want %q", e.ID, labels[code], e.Text)
		}
		if strings.ContainsAny(e.Text, "—–") {
			t.Errorf("%s has an em or en dash", e.ID)
		}
	}
	if reasons != len(alerting.VerifyReasons) {
		t.Errorf("the record has %d reasons, alerting.VerifyReasons %d", reasons, len(alerting.VerifyReasons))
	}
}
