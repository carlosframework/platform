package console

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The alert watcher's pass is gone (the alert engine replaced it, Task 8 of
// the fleet alerts plan); its behaviours are pinned in
// alertengine_pass_test.go. What stays here is the capture the per-operator
// keymail notices (storenotify.go, claim_runtime.go) are tested with.

// sentMail is one captured sendApp call. The token is captured so a test can
// assert each operator is mailed with THEIR OWN grant, never a shared one.
type sentMail struct {
	token, to, subject, body string
}

// alertFixture is a console fixture with a captured sendApp. err makes
// sends fail; failFor narrows the failure to one recipient, which is how
// the per-recipient retry is pinned.
type alertFixture struct {
	*consoleFixture
	sent    []sentMail
	err     error
	failFor string
}

// newCapturedFixture wires the capture and nothing else — no operators, so
// a test can build its own recipient shape.
func newCapturedFixture(t *testing.T) *alertFixture {
	t.Helper()
	fx := newConsoleFixture(t)
	af := &alertFixture{consoleFixture: fx}
	fx.srv.sendApp = func(_ context.Context, token, to, subject, body string) (string, error) {
		af.sent = append(af.sent, sentMail{token, to, subject, body})
		if af.err != nil && (af.failFor == "" || af.failFor == to) {
			return "", af.err
		}
		return "msg-1", nil
	}
	return af
}

// TestNewServerDefaultsSendApp: production wiring goes through the console's
// own keymail client; nothing else in NewServer starts a goroutine.
func TestNewServerDefaultsSendApp(t *testing.T) {
	fx := newConsoleFixture(t)
	if fx.srv.sendApp == nil {
		t.Fatal("NewServer left sendApp nil — operator notices would never deliver")
	}
	var _ release.Store = fx.rel
}
