package console

import "testing"

// TestDemoAlertCopyPinned pins the nine approved demo alert strings, so an
// edit to any of them fails here instead of drifting silently.
func TestDemoAlertCopyPinned(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"alert.subject", demoAlertSubject, "[carlos] Demo activity needs attention"},
		{"alert.body", demoAlertBody, "%s\n\nConsole: %s\nCheck demos with carlos system demos status and reports with carlos system demos reports.\nThese counts are signals to investigate, not proof of abuse.\n"},
		{"budget", demoAlertText["budget"], "%d demo create attempts used at least %d%% of the rolling daily budget of %d."},
		{"ips", demoAlertText["ips"], "%d demo create attempts came from the busiest %d IP budgets within %s. An IPv6 budget covers a /64."},
		{"prefix", demoAlertText["prefix"], "%d demo create attempts came from one IPv4 /24 or IPv6 /48 within %s."},
		{"refusals", demoAlertText["refusals"], "%d demo admissions were refused across the latest %s of minute buckets, including the current partial minute."},
		{"reports", demoAlertText["reports"], "%d abuse reports arrived in the last hour, more than the threshold of %d."},
		{"digest.subject", demoAlertDigestSubject, "[carlos] Daily demo abuse reports"},
		{"digest.body", demoAlertDigestBody, "%d abuse reports arrived since %s (UTC), before %s (UTC).\n\nConsole: %s\nReview them with carlos system demos reports. Resolved reports are included in this count.\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("%s drifted:\n got: %q\nwant: %q", tc.name, tc.got, tc.want)
			}
		})
	}
}
