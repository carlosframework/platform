package host

import (
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/status"
)

// reportSubmission fills the box report's submission bits: whether this
// box's mailer (platform mail submission plan, gap G6 (b)) and its pusher
// (platform push submission design §4.3) are armed and answering. Each is a
// stat, and a health call only when the socket exists. Private Metrics
// only. It is the status tick's MailerArmed line moved out of agent.go
// unchanged, with the pusher's beside it (push plan, Global Constraints:
// agent.go does not grow).
func reportSubmission(p *status.Probes) {
	reportSubmissionAt(p, mailwire.MailerSocket, mailerHealthTimeout, pushsubmit.PusherSocket, pusherHealthTimeout)
}

// reportSubmissionAt is reportSubmission with the sockets and timeouts
// given, for tests.
func reportSubmissionAt(p *status.Probes, mailerSock string, mailerTimeout time.Duration, pusherSock string, pusherTimeout time.Duration) {
	p.MailerArmed = mailerArmed(mailerSock, mailerTimeout)
	p.PusherArmed = pusherArmed(pusherSock, pusherTimeout)
}
