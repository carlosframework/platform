package console

// The words of the grouped activity views (opactivity_group.go): the
// dashboard's one row per person, Activity's folded bursts and the merged
// ship and promote row. Every human-facing string those views add lives
// here and nowhere else. Copy review: Paul approved every string below
// unchanged on 2026-10-31.
const (
	// The dashboard's Latest activity columns, in order.
	activityHeadLastActive = "Last active"
	activityHeadWho        = "Who"
	activityHeadActions    = "Actions"
	activityHeadLatest     = "Latest"
	activityHeadApps       = "Apps"

	// A person's count of actions on the dashboard.
	activityActionsOne  = "1 action"
	activityActionsMany = "%d actions"

	// A person's apps on the dashboard: the most recent app's name and how
	// many other apps they touched.
	activityAppsMore = "%s and %d more"

	// A folded burst on Activity: how many actions, on which app, or with
	// no app.
	activityFoldOnApp = "%d actions on %s"
	activityFoldBare  = "%d actions"

	// A ship and the promote of the same build, shown as one row: the
	// build, the channel and the ship's source marker, such as "(cli)".
	activityShippedPromoted = "shipped and promoted %s to %s %s"
)

// activityDashHead is the dashboard's Latest activity head row.
var activityDashHead = []string{
	activityHeadLastActive, activityHeadWho, activityHeadActions, activityHeadLatest, activityHeadApps,
}
