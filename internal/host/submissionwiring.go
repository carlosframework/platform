package host

import (
	"context"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/release"
)

// wireSubmission wires the control socket's two submission verbs on eb,
// for runAgent (push plan, Global Constraints: runAgent does not grow).
//
// POST /v1/mail on every control socket (platform mail submission design,
// decision 1), forwarded to the box-local mailer, and the per-app switch
// that decides CARLOS_MAIL (decision 11), read from the app sender record
// and refreshed on every serial move. While there is no deploy store the
// switch is unknown for every app: each instance's bundle decides its
// channel, the verb forwards, and the mailer refuses an unswitched app. A
// store that does not open now is retried, at most once a minute, with an
// error line each time, rather than leaving every app unswitched for the
// agent's life. (runAgent's block, moved here unchanged.)
//
// POST /v1/push on every control socket (platform push submission design,
// decision 1), forwarded to the box-local pusher, and the per-app pause
// the verb enforces (decision 6), read from the pause record and refreshed
// on every serial move. CARLOS_PUSH follows the bind (decision 10).
func wireSubmission(ctx context.Context, eb *activator.ExecBackend, openDeployStore func(context.Context) (release.Store, error)) {
	eb.Mail = mailsubmit.SocketForwarder{}
	mailSwitch := newMailSwitchCacheOpening(openDeployStore)
	eb.MailSwitch = mailSwitch.State
	armedMailSwitch.Store(mailSwitch)

	eb.Push = pushsubmit.SocketForwarder{}
	pause := newPushPauseCacheOpening(ctx, openDeployStore)
	eb.PushPaused = pause.Paused
	armedPushPause.Store(pause)
}

// refreshSubmission re-reads the mail switch and the push pause of every
// app the agent has cached, each on its own goroutine: fastTick calls it
// on each serial move. Each read is bounded, and the tick waits on none.
func refreshSubmission(ctx context.Context) {
	if c := armedMailSwitch.Load(); c != nil {
		go c.Refresh(context.WithoutCancel(ctx))
	}
	if c := armedPushPause.Load(); c != nil {
		go c.Refresh(context.WithoutCancel(ctx))
	}
}
