// Package mailsubmit is the control socket's mail verb and the agent's
// client to the box-local mailer (platform mail submission design,
// docs/superpowers/specs/2026-11-12-platform-mail-submission-design.md §4).
//
// An instance submits one message by POST /v1/mail on its own control
// socket. The agent checks the bearer and the envelope's shape, stamps the
// message with the route that owns the socket (never anything the body
// says), and forwards it to the mailer, whose answer it passes back. The
// sender's policy (From, pause, cap, rate, header hygiene) is the mailer's
// alone, so it lives in one place.
//
// This package is the wire both sides share. It imports neither
// internal/mail nor any AWS client.
package mailsubmit

import "github.com/carlosframework/platform/internal/mailwire"

// Envelope is the instance's body on POST /v1/mail. Raw is the RFC 5322
// message, base64. Unknown fields are ignored and never read: in
// particular, nothing in it names the account, app or host.
type Envelope struct {
	From string   `json:"from"`
	To   []string `json:"to"`
	Raw  string   `json:"raw"`
}

// SendRequest is the agent's stamped request to the mailer's POST
// /v1/send. Account, App and Host are the socket's route, set by the agent.
type SendRequest struct {
	Account string   `json:"account"`
	App     string   `json:"app"`
	Host    string   `json:"host"`
	From    string   `json:"from"`
	To      []string `json:"to"`
	Raw     []byte   `json:"raw"`
}

// Answer is the mailer's answer, and the verb's: a message id on 200, a
// code otherwise.
type Answer struct {
	MessageID string `json:"message_id,omitempty"`
	Code      string `json:"code,omitempty"`
}

// The answer codes (design §4, and the plan's three beyond it).
const (
	CodeFromNotAllowed    = "FROM_NOT_ALLOWED"
	CodeCapReached        = "CAP_REACHED"
	CodePaused            = "PAUSED"
	CodeRate              = "RATE"
	CodeMailerUnavailable = "MAILER_UNAVAILABLE"
	CodeRouteNotOnBox     = "ROUTE_NOT_ON_BOX"
	CodeSubmissionOff     = "SUBMISSION_OFF"
	// CodeNoSender: the app is in per-instance mode and this instance has no
	// live sender of its own (instance senders design, decision 2). 403.
	CodeNoSender   = "NO_SENDER"
	CodeRejected   = "REJECTED"
	CodeBadRequest = "BAD_REQUEST"
)

// Limits (design §4 and §9.0). MaxRaw is the decoded message, MaxBody the
// whole request body on the control socket.
const (
	MaxRaw        = 10 << 20
	MaxRecipients = 50
	MaxBody       = 14 << 20
	// MaxInFlightPerSocket is how many messages one control socket may have
	// in the agent at once (review round 1, Task 4 P3): each holds up to
	// MaxBody in memory, and one instance must not tie up the agent. The
	// next is answered 429 RATE with Retry-After 1.
	MaxInFlightPerSocket = 2
	// MaxInFlight is how many messages every control socket of the agent
	// together may have in it at once (Fable P2-9): each holds up to
	// MaxBody, so this bounds the agent's memory whatever the number of
	// instances. The next is answered 503 MAILER_UNAVAILABLE.
	MaxInFlight = 8
)

// MailerSocket is the mailer's socket.
const MailerSocket = mailwire.MailerSocket
