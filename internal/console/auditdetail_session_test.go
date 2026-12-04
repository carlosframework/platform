package console

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/interactive"
)

// Terminal session rows (interactive-start, interactive-end,
// interactive-refused) read as sentences beside the run rows, not as
// "Recorded interactive-start" (RFS-6-C76 to C84, approved by Paul
// 2026-11-01). Each case is a Detail the console stores today
// (interactiveStartDetail, interactiveEndDetail, auditInteractiveRefused).
func TestTerminalSessionRowsReadAsSentences(t *testing.T) {
	for _, tc := range []struct {
		name, action, detail, want string
	}{
		{"opened", "interactive-start", `{"id":"s1","argv":["bin/rails","console"],"process":"console","version":"v4"}`,
			"Opened a terminal running bin/rails console (v4)"},
		{"opened, no release", "interactive-start", `{"id":"s1","argv":["/bin/sh"]}`,
			"Opened a terminal running /bin/sh"},
		{"exited", "interactive-end", `{"id":"s1","reason":"exited","exit":0,"started":"2026-11-01T10:00:00Z","ended":"2026-11-01T10:02:14Z","box":"box-1"}`,
			"Terminal session ended with exit code 0 after 2m14s on box-1"},
		{"idle", "interactive-end", `{"id":"s1","reason":"idle","exit":124,"ended":"2026-11-01T10:30:00Z"}`,
			"Terminal session ended: 30 minutes passed without a keystroke"},
		{"limit", "interactive-end", `{"id":"s1","reason":"limit","exit":124,"ended":"2026-11-01T16:00:00Z"}`,
			"Terminal session ended: it reached its 6 hour limit"},
		{"hangup", "interactive-end", `{"id":"s1","reason":"hangup","exit":125,"ended":"2026-11-01T10:00:00Z"}`,
			"Terminal session ended: the person's connection closed"},
		{"lost", "interactive-end", `{"id":"s1","reason":"lost","exit":125,"ended":"2026-11-01T10:00:00Z"}`,
			"Terminal session ended: the box lost its connection to the console"},
		{"replaced", "interactive-end", `{"id":"s1","reason":"replaced","exit":125,"ended":"2026-11-01T10:00:00Z"}`,
			"Terminal session ended: a newer session on the same instance replaced it"},
		{"interrupted with the box's words", "interactive-end", `{"id":"s1","reason":"interrupted","detail":"the instance was restarted","exit":125,"ended":"2026-11-01T10:47:00Z"}`,
			"Terminal session ended: the instance was restarted"},
		{"interrupted, an older row with no words", "interactive-end", `{"id":"s1","reason":"interrupted","exit":125,"ended":"2026-11-01T10:47:00Z"}`,
			"Terminal session was interrupted"},
		{"expired", "interactive-end", `{"id":"s1","reason":"expired","exit":3,"ended":"2026-11-01T10:00:00Z"}`,
			"No box opened the terminal session"},
		{"cancelled", "interactive-end", `{"id":"s1","reason":"cancelled","exit":130,"ended":"2026-11-01T10:00:00Z"}`,
			"Terminal session was cancelled before it started"},
		{"refused by the box", "interactive-end", `{"id":"s1","reason":"refused","refused":"start_failed","exit":3,"ended":"2026-11-01T10:00:00Z"}`,
			"Terminal session was refused (start_failed)"},
		{"an end it does not know", "interactive-end", `{"id":"s1","reason":"something-new","exit":1,"ended":"2026-11-01T10:00:00Z"}`,
			"Terminal session ended"},
		{"refused by the console", "interactive-refused", `{"argv":["/bin/sh"],"status":409,"refused":"interactive_off","detail":"interactive sessions are off for this app"}`,
			"Terminal session was refused (interactive sessions are off for this app)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := auditWhatOf(tc.action, tc.detail)
			if w.Text != tc.want {
				t.Errorf("Text = %q, want %q", w.Text, tc.want)
			}
			if w.JSON == "" {
				t.Error("the stored object is no longer kept under the sentence")
			}
		})
	}
}

// A session row whose Detail does not read keeps today's fallback.
func TestTerminalSessionRowThatDoesNotReadKeepsTheFallback(t *testing.T) {
	if got := auditText("interactive-start", `{"id":"s1"}`); got != "Recorded interactive-start" {
		t.Errorf("a start row with no command = %q", got)
	}
	if got := auditText("interactive-end", "plain words"); got != "plain words" {
		t.Errorf("a row that stored a sentence = %q", got)
	}
}

// The end row the console writes carries the box's words for an
// interrupted end, so the restart reads as one.
func TestInterruptedEndRowKeepsTheBoxsWords(t *testing.T) {
	d := interactiveEndDetail("s1", interactive.End{Reason: interactive.EndInterrupted, Detail: "the instance was restarted", Exit: 125})
	if got, want := auditText("interactive-end", d), "Terminal session ended: the instance was restarted"; got != want {
		t.Errorf("auditText = %q, want %q (detail %s)", got, want, d)
	}
}

// The passkey gate's activity rows (interactive passkey gate spec §8) read
// as one-line sentences, never as "Recorded <action>" or raw JSON. Each
// detail is built the way its writer builds it: the sentence rows from the
// same format constants, the start and end rows from interactiveStartDetail
// and interactiveEndDetailAt.
func TestAuditSessionApprovalSentences(t *testing.T) {
	const (
		host    = "shop-1.example.com"
		code    = "WXYZ-2345"
		gesture = "2026-12-03T10:00:00Z"
	)
	change := policyChangeWords(InteractivePolicyChange{LimitSeconds: new(1800)})
	for _, tc := range []struct{ name, action, detail string }{
		{"requested", auditActionApprovalRequested, fmt.Sprintf(auditSessionRequested, host, "bin/rails console", code)},
		{"approved", auditActionApproved, fmt.Sprintf(auditSessionApproved, host, gesture)},
		{"owner approved", auditActionOwnerApproved, fmt.Sprintf(auditSessionOwnerApproved, "ada@keymail.dev", host, gesture)},
		{"denied, a session", auditActionDenied, fmt.Sprintf(auditApprovalDenied, "ada@keymail.dev", fmt.Sprintf(auditApprovalForSession, host))},
		{"denied, a change", auditActionDenied, fmt.Sprintf(auditApprovalDenied, "ada@keymail.dev", fmt.Sprintf(auditApprovalForChange, change, "shop"))},
		{"cancelled, the terminal closed", auditActionApprovalCancelled, fmt.Sprintf(auditSessionRequestCancelled, host, auditSessionCancelGone)},
		{"cancelled, revoked", auditActionApprovalCancelled, fmt.Sprintf(auditSessionRequestCancelled, host, auditSessionCancelRevoked)},
		{"cancelled, moot", auditActionApprovalCancelled, fmt.Sprintf(auditSessionRequestCancelled, host, auditSessionCancelMoot)},
		{"cancelled by the CLI", auditActionApprovalCancelled, fmt.Sprintf(auditPolicyCancelled, change, "shop")},
		{"cancelled, interactive off", auditActionApprovalCancelled, fmt.Sprintf(auditPolicyCancelledOff, change, "shop", code)},
		{"cancelled at apply", auditActionApprovalCancelled, fmt.Sprintf(auditPolicyRefusedAtApply, change, "shop", copyDecidedRefusedOff)},
		{"expired", auditActionApprovalExpired, fmt.Sprintf(auditSessionExpired, host)},
		{"expired, a change", auditActionApprovalExpired, fmt.Sprintf(auditPolicyExpired, change, "shop")},
		{"policy requested", auditActionPolicyRequested, fmt.Sprintf(auditPolicyRequested, change, "shop", code)},
		{"setting tightened", "interactive", fmt.Sprintf(auditPolicyTightened, change, "shop")},
		{"setting approved", "interactive", fmt.Sprintf(auditPolicyApproved, change, "shop", "paul@keymail.dev")},
		{"passkey reset", "interactive", fmt.Sprintf(auditPolicyReset, "shop", "on")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := auditWhatOf(tc.action, tc.detail)
			if w.Text != tc.detail || w.JSON != "" {
				t.Errorf("%s: Text %q JSON %q, want the sentence %q as it is", tc.action, w.Text, w.JSON, tc.detail)
			}
			if strings.ContainsAny(w.Text, "{}\n") || strings.Contains(w.Text, "%!") {
				t.Errorf("%s: %q is not one clean line", tc.action, w.Text)
			}
		})
	}

	// The start row of an approved session names who approved it, and the
	// owner too when owner approval was on; with no approval it reads as
	// it always has.
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	start := func(a *SessionApproval) string {
		return interactiveStartDetail(&hubSession{id: "s1", argv: []string{"bin/rails", "console"}, version: "v4",
			open: interactive.Open{Process: "console"}, approval: a})
	}
	opened := "Opened a terminal running bin/rails console (v4)"
	for _, tc := range []struct {
		name, detail, want string
	}{
		{"no approval", start(nil), opened},
		{"approved", start(&SessionApproval{IDHash: "h1", ApprovedBy: "ada@keymail.dev", ApprovedAuthTime: at}),
			fmt.Sprintf(auditSessionApprovedBy, opened, "ada@keymail.dev")},
		{"owner approved", start(&SessionApproval{IDHash: "h1", ApprovedBy: "ada@keymail.dev", ApprovedAuthTime: at,
			OwnerBy: "paul@keymail.dev", OwnerAuthTime: at.Add(time.Minute)}),
			fmt.Sprintf(auditSessionOwnerBy, opened, "ada@keymail.dev", "paul@keymail.dev")},
	} {
		t.Run("start, "+tc.name, func(t *testing.T) {
			w := auditWhatOf(auditActionSessionStart, tc.detail)
			if w.Text != tc.want || w.JSON == "" {
				t.Errorf("Text %q (JSON kept: %v), want %q", w.Text, w.JSON != "", tc.want)
			}
		})
	}
	if w := auditText(auditActionSessionStart, start(&SessionApproval{ApprovedBy: "ada@keymail.dev"})); !strings.Contains(w, "ada@keymail.dev") {
		t.Errorf("the start row %q does not name its approver", w)
	}

	// An end at the app's own limit names that limit, not the 6 hour one.
	limitWords := fmt.Sprintf(copyIxAppLimit, "shop", "30-minute")
	end := interactiveEndDetailAt("s1", interactive.End{Reason: interactive.EndLimit, Detail: limitWords, Exit: 137, Ended: at}, at.Add(-30*time.Minute))
	if got, want := auditText(auditActionSessionEnd, end), "Terminal session ended: "+fmt.Sprintf(auditSessionAppLimitWords, limitWords); got != want {
		t.Errorf("app limit end = %q, want %q", got, want)
	}
}
