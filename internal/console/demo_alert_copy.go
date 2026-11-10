package console

// Operator copy for demo alert email. Paul approved these strings on
// 2026-11-10 (copy review, no edits). Alerts stay off by default.
const (
	demoAlertPassLog       = "console: demo alerts: %v"
	demoAlertConfigError   = "console: invalid demo alert setting %s"
	demoAlertNoRecipients  = "console: demo alerts have no system operator or ops owner recipient"
	demoAlertDeliveryError = "console: demo alert delivery failed for %s: %w"
	demoAlertRefusalLog    = "console: could not record a demo admission refusal: %v"
	demoAlertSubject       = "[carlos] Demo activity needs attention"
	demoAlertDigestSubject = "[carlos] Daily demo abuse reports"
	demoAlertBody          = "%s\n\nConsole: %s\nCheck demos with carlos system demos status and reports with carlos system demos reports.\nThese counts are signals to investigate, not proof of abuse.\n"
	demoAlertDigestBody    = "%d abuse reports arrived since %s (UTC), before %s (UTC).\n\nConsole: %s\nReview them with carlos system demos reports. Resolved reports are included in this count.\n"
)

var demoAlertText = map[string]string{
	"budget":   "%d demo create attempts used at least %d%% of the rolling daily budget of %d.",
	"ips":      "%d demo create attempts came from the busiest %d IP budgets within %s. An IPv6 budget covers a /64.",
	"prefix":   "%d demo create attempts came from one IPv4 /24 or IPv6 /48 within %s.",
	"refusals": "%d demo admissions were refused across the latest %s of minute buckets, including the current partial minute.",
	"reports":  "%d abuse reports arrived in the last hour, more than the threshold of %d.",
}
