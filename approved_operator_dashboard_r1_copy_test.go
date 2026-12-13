// approved_operator_dashboard_r1_copy_test.go
package main

import (
	"os"
	"testing"
)

const operatorDashboardR1CopyRecordPath = "docs/superpowers/plans/2026-12-12-operator-dashboard-r1-copy.json"

// operatorDashboardR1CopyIDs is the deck's inventory after Task 1, pinned.
var operatorDashboardR1CopyIDs = []string{
	"dash.alert.since",
	"dash.alert.more",
	"dash.alert.reason",
	"dash.alert.account",
	"dash.alert.app",
	"dash.unchecked.one",
	"dash.unchecked.many",
	"dash.unchecked.alerts",
	"dash.unchecked.store",
	"jobs.word.waiting",
	"jobs.word.idle",
	"jobs.col.checked",
	"jobs.label.egress",
	"jobs.note.lifetimes_off",
	"jobs.note.egress_idle",
	"dash.boxes.col.memory",
	"dash.word.critical",
	"dash.jobs.part",
	"dash.jobs.link",
	"econ.model.s3requests.value",
	"econ.model.http.label",
	"econ.model.http.value",
	"costs.note.s3",
	"rail.accounts",
	"accounts.sub",
	"accounts.col.owner",
	"accounts.col.deploy",
	"accounts.apps.value",
	"accounts.owner.more",
	"accounts.never",
	"accounts.activity",
	"accounts.search",
	"accounts.show.label",
	"accounts.show.all",
	"accounts.show.undeployed",
	"accounts.sort.margin",
	"accounts.margin.note",
	"accounts.empty",
	"accounts.nomatch",
	"accounts.deleted",
	"accounts.deleted.link",
	"rail.apps",
	"apps.sub",
	"apps.col.app",
	"apps.col.address",
	"apps.col.state",
	"apps.col.release",
	"apps.state.deployed",
	"apps.state.notdeployed",
	"apps.state.temporary",
	"apps.state.demo",
	"apps.state.linked",
	"apps.state.restoring",
	"apps.release",
	"apps.deploy.by",
	"apps.search",
	"apps.filter",
	"apps.filter.clear",
	"apps.empty",
	"apps.nomatch",
	"dash.activity.open",
	"dash.activity.open.label",
	"dash.business.heading",
	"dash.business.margins.heading",
	"dash.business.margins.link",
	"dash.business.margins.empty",
}

func TestApprovedOperatorDashboardR1Copy(t *testing.T) {
	raw, err := os.ReadFile(operatorDashboardR1CopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopy(t, raw, ".", operatorDashboardR1CopyIDs, nil)
}
