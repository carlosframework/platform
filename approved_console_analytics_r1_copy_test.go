// approved_console_analytics_r1_copy_test.go
package main

import (
	"os"
	"testing"
)

const consoleAnalyticsR1CopyRecordPath = "docs/superpowers/plans/2026-12-12-console-analytics-r1-copy.json"

// consoleAnalyticsR1CopyIDs is the deck's inventory, pinned. applist.analytics
// left it when the traffic graph replaced the app row's Analytics link, and
// its label when the graph left the row.
var consoleAnalyticsR1CopyIDs = []string{
	"applist.star", "applist.unstar",
	"app.title", "analytics.chart.day", "analytics.chart.hour", "analytics.chart.hint",
	"analytics.botshare", "analytics.error",
}

func TestApprovedConsoleAnalyticsR1Copy(t *testing.T) {
	raw, err := os.ReadFile(consoleAnalyticsR1CopyRecordPath)
	if err != nil {
		t.Fatal(err)
	}
	checkApprovedCopy(t, raw, ".", consoleAnalyticsR1CopyIDs, nil)
}
