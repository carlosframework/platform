package console

import (
	"testing"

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
