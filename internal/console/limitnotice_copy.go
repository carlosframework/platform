package console

// limitNoticeCopy is the limit-raised email (limitnotice.go), from the
// copy review of 2026-12-23. Apply later edits through copy review, not by
// hand.
var limitNoticeCopy = map[string]string{
	"cap.heading":     "%s can now send %s emails a day",
	"cap.intro":       "We've raised its daily limit. It's already in place, so there's nothing you need to do.",
	"cap.button":      "Open %s",
	"table.before":    "Before",
	"table.now":       "Now",
	"row.email":       "Emails a day",
	"row.email_hour":  "Emails an hour",
	"row.pdf":         "PDFs a month",
	"row.media":       "Media minutes a month",
	"row.apps":        "Apps",
	"row.workers":     "Workers per app",
	"row.disk":        "Disk per app",
	"row.storage":     "Object storage",
	"row.bandwidth":   "Data transfer a month",
	"row.awake":       "Awake hours a month",
	"value.unlimited": "No limit",
	"plan.heading":    "The %s account has higher limits",
	"plan.intro":      "We've raised the limits below. They're already in place, so there's nothing you need to do.",
	"plan.button":     "Open %s",
	"foot.owner":      "You're getting this because you're an owner of the %s account.",
	"foot.platform":   "You're getting this because you're an owner of %s, which runs the %s account.",
}
