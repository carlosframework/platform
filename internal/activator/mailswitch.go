package activator

import "strings"

// MailSwitchState is the agent's answer to "is this app switched to the
// submit transport?" (platform mail submission, decision 10). It has three
// values, not two, because the agent cannot always read the switch: after
// every agent restart its cache is cold, and a store blip at that moment
// used to read as off. Off for a switched app, whose bundles no longer hold
// the five <P>_SMTP_*, left its instances with neither channel, the dead
// state decision 11 rejected (Fable's final review, P2-2, ruled 2026-11-14).
// An unknown answer is never read as off: the instance's own bundle decides
// (MailUnknownSubmits).
type MailSwitchState uint8

const (
	// MailSwitchOff: the record was read and the app is not switched (or
	// has no sender record).
	MailSwitchOff MailSwitchState = iota
	// MailSwitchOn: the record was read and the app is switched.
	MailSwitchOn
	// MailSwitchUnknown: the record could not be read, and no answer read
	// since the last serial move is cached.
	MailSwitchUnknown
)

func (s MailSwitchState) String() string {
	switch s {
	case MailSwitchOff:
		return "off"
	case MailSwitchOn:
		return "on"
	case MailSwitchUnknown:
		return "unknown"
	}
	return "invalid"
}

// MailUnknownSubmits is how an unreadable switch is decided for one
// instance, from the environment it is about to start with: submit when it
// holds a <stem>_MAIL_FROM and no <P>_SMTP_HOST, and otherwise the SMTP
// channel its bundle carries, if any.
//
// It follows from the switch's write order (plan ruling 2, P2-3). The
// console delivers the From before it writes On:true and takes the five
// <P>_SMTP_* out only after; on the way off it delivers the five first,
// writes On:false, and only then takes the From out. So a bundle with a
// From and no SMTP host belongs to an app that is switched, and submit is
// its only working channel; a bundle that still holds the SMTP host has a
// delivered key, whichever side of a flip the app is on. Submitting for an
// app that is not in fact switched is safe: the mailer reads the app's
// switch itself and refuses it (403 SUBMISSION_OFF).
func MailUnknownSubmits(env map[string]string) bool {
	from, smtp := false, false
	for k, v := range env {
		if v == "" {
			continue
		}
		switch {
		case strings.HasSuffix(k, "_MAIL_FROM"):
			from = true
		case strings.HasSuffix(k, "_SMTP_HOST"):
			smtp = true
		}
	}
	return from && !smtp
}

// mailVerbSwitched is the verb's read of the switch (mailsubmit.Mount): an
// app known to be off is answered 403 SUBMISSION_OFF before its body is
// read; on and unknown are forwarded, and the mailer, which reads the
// switch itself, refuses an app that is not switched.
func (b *ExecBackend) mailVerbSwitched(acct, app string) bool {
	return b.MailSwitch != nil && b.MailSwitch(acct, app) != MailSwitchOff
}
