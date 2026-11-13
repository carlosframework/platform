package main

import (
	"os"
	"testing"
)

// memberBackups2bCopyRecordPath is the copy record of member backups slice
// 2b (#898): the 46 strings Paul approved unedited in the copy review of
// 2026-11-12, for the instance page's Restore test tile (Task 4), the test
// row of `carlos instances backups` (Task 5) and /fleet/backups (Tasks 6
// and 7), and /fleet/backups' failed banner, approved unedited on
// 2026-11-13 (copy review kezecp6ljucxwehiux46a6gtvy). The reused slice 1 strings (backups.test.label,
// backups.test.none, the chips) stay in slice 1's record.
const memberBackups2bCopyRecordPath = "docs/superpowers/plans/member-backups-slice2b-copy.json"

// memberBackups2bCopyIDs is the record's applied inventory, pinned as a
// literal: every entry here must be in the file the record names, byte for
// byte.
var memberBackups2bCopyIDs = []string{
	"backups.test.passed", "backups.test.failed", "backups.test.when", "backups.test.alerted",
	"backups.cli.test.row", "backups.cli.test.row.alerted",
	"fleetbackups.rail",
	"fleetbackups.lede",
	"fleetbackups.region.heading",
	"fleetbackups.tile.passed.label",
	"fleetbackups.tile.passed.detail",
	"fleetbackups.tile.failed.label",
	"fleetbackups.tile.failed.detail",
	"fleetbackups.tile.never.label",
	"fleetbackups.tile.oldest.label",
	"fleetbackups.age.hour",
	"fleetbackups.age.hours",
	"fleetbackups.age.day",
	"fleetbackups.age.days",
	"fleetbackups.age.now",
	"fleetbackups.boxes.heading",
	"fleetbackups.boxes.th.box",
	"fleetbackups.boxes.th.last",
	"fleetbackups.boxes.th.problem",
	"fleetbackups.boxes.never",
	"fleetbackups.chip.quiet",
	"fleetbackups.chip.statusstale",
	"fleetbackups.chip.unreadable",
	"fleetbackups.instances.heading",
	"fleetbackups.instances.th.copy",
	"fleetbackups.instances.th.why",
	"fleetbackups.instances.th.count",
	"fleetbackups.reason.no_sleep",
	"fleetbackups.reason.own_address",
	"fleetbackups.reason.demo",
	"fleetbackups.reason.not_instance",
	"fleetbackups.reason.pooled",
	"fleetbackups.reason.fleet",
	"fleetbackups.notreached.label",
	"fleetbackups.notreached.value",
	"fleetbackups.offsite.label",
	"fleetbackups.offsite.none",
	"fleetbackups.prefix.label",
	"fleetbackups.banner.partial",
	"fleetbackups.banner.notloaded",
	"fleetbackups.banner.empty",
	"fleetbackups.banner.failed",
}

// memberBackups2bPendingIDs are approved entries no file holds yet, each
// with the task that applies it. That task moves its ids from here into
// memberBackups2bCopyIDs, so the check then covers them. Task 7 applied
// the last of them.
var memberBackups2bPendingIDs = map[string]string{}

// Every applied slice 2b string is present, byte for byte, in the file the
// record names; the record names exactly the applied and pending ids, each
// once.
func TestApprovedMemberBackups2bCopy(t *testing.T) {
	raw, err := os.ReadFile(memberBackups2bCopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopyWithPending(t, raw, memberBackups2bCopyIDs, memberBackups2bPendingIDs)
}
