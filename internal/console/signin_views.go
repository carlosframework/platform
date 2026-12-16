package console

import (
	"context"
	"log"
	"net/url"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

// The sign-in gate as the console's views show it (#852, spec §5.1, §22
// item 3; plan Task 15). Two sources, never mixed: the record says what the
// boxes enforce now (gated, gate_kind), signin_gates what the owner asked
// for (signin_state). A pending change's direction is gate_kind's: a
// pending set still has the password on the record, a pending clear still
// has the sign-in gate.
//
// Every view embedding provision.Record (instanceListRecord,
// instanceGetRecord, apiRecordView) shadows gate, signin, gate_since and
// gate_index_gen with always-empty fields of the same JSON names, so none
// of them leaves the console: the hash, the gate's identity, and the
// touch's evidence, whose generation is above 2^53 and which a JavaScript
// reader would round. TestSigninViewsHideEvidence finds every such type.

// The gate_kind values.
const (
	gateKindPassword = "password"
	gateKindSignin   = "signin"
)

// The signin_state value of a change that has not finished; the other
// two are the row's state, signinOn and signinOff.
const signinStatePending = "pending"

// recordGated is the views' gated: true for any gate, so a client that
// knows nothing of gate_kind still reads a sign-in app as gated.
func recordGated(rec provision.Record) bool { return rec.Gate != "" || rec.SignIn != nil }

// recordGateKind is the views' gate_kind: "signin", "password" or "".
func recordGateKind(rec provision.Record) string {
	switch {
	case rec.SignIn != nil:
		return gateKindSignin
	case rec.Gate != "":
		return gateKindPassword
	}
	return ""
}

// signinStateOf is the views' signin_state for the app's row: "" with no
// row, "pending" while its last change has not finished (either way),
// else the row's state, "on" or "off".
func signinStateOf(g *signinGate) string {
	switch {
	case g == nil:
		return ""
	case g.pending():
		return signinStatePending
	}
	return g.State
}

// signinStateRead is the list's and the get's one signin_gates read.
func (s *Server) signinStateRead(ctx context.Context, acct *Account, app, door string) (string, error) {
	g, err := signinGateRow(ctx, s.store.db, acct.ID, app)
	if err != nil {
		log.Printf("console: api instances %s %s/%s: read the sign-in gate: %v", door, acct.Sqid, app, err) // copy: NEW
		return "", err
	}
	return signinStateOf(g), nil
}

// SigninSection is the Settings page's sign-in gate section (spec §5.3),
// turned into words from the signin_gates row: its state (what the owner
// asked for), whether that has finished, and its cause. Not from gate_kind:
// the finisher writes the record before it finishes the row, so a set
// interrupted after its converge already has the sign-in gate on the record,
// and a clear has already taken it off, and gate_kind would name the
// opposite direction. The strings are the approved copy (settings.*).
type SigninSection struct {
	// Unavailable is set when the row could not be read: the section says so
	// and shows no control, and Locked hides the password forms too, until
	// it is known whether the gate protects the app.
	Unavailable string
	Chip        string // the state chip's text
	ChipClass   string // its chip class
	Host        string // the gated address, "" when the app has none to show
	// Stopped marks a gate that cannot sign anyone in: the "Sign-in stopped"
	// chip and Cause, the row's cause as a sentence.
	Stopped bool
	Cause   string
	// After is the line under the cause, shown only while the gate is on.
	After string
	Help  string
	// CanOn shows Turn on (any member); CanOff Turn off (an owner's, a
	// member sees the owner-only line instead).
	CanOn, CanOff bool
	// Locked is the password section's word while the gate protects the
	// app: its forms give way to "Turn the sign-in gate off first."
	Locked bool
}

// The section's approved strings (copy ids in each comment).
const (
	signinChipOff          = "Off"                                                                                                               // copy: settings.chip.off
	signinChipSwitchingOn  = "Switching on"                                                                                                      // copy: settings.chip.switching_on
	signinChipOn           = "On"                                                                                                                // copy: settings.chip.on
	signinChipSwitchingOff = "Switching off"                                                                                                     // copy: settings.chip.switching_off
	signinCauseLine        = "{Cause}. Nobody can sign in until it is fixed."                                                                    // copy: settings.cause.line
	signinCauseAfter       = "The app stays closed meanwhile. Turning the gate off opens it to everyone."                                        // copy: settings.cause.after
	signinHelpOff          = "Only members of {account} can open the app, once they sign in here."                                               // copy: settings.help.off
	signinHelpSwitchingOn  = "Each box switches as it catches up, usually within a minute. Until then the password still works."                 // copy: settings.help.switching_on
	signinHelpOn           = "Only members of {account} can open it. A sign-in lasts 12 hours. Removing a member shuts them out within seconds." // copy: settings.help.on
	signinHelpSwitchingOff = "Each box opens it to everyone as it catches up, usually within a minute."                                          // copy: settings.help.switching_off
	// Placeholder, pending copy review.
	signinSettingsUnreadMsg = "The sign-in gate could not be read just now. Its controls and the password gate controls are hidden until the gate can be read. Try again later." // copy: NEW
)

// signinSettingsSection builds the section from the app's records and its
// signin_gates row. recs is what settingsGates read; nil leaves the section
// out (records unreadable), as does a host-claim console, where every
// sign-in door refuses.
func (s *Server) signinSettingsSection(ctx context.Context, acct *Account, app string, recs []provision.Record) *SigninSection {
	if s.cfg.HostClaim || recs == nil {
		return nil
	}
	g, err := signinGateRow(ctx, s.store.db, acct.ID, app)
	if err != nil {
		log.Printf("console: settings sign-in gate %s/%s: %v", acct.Sqid, app, err) // copy: NEW
		return &SigninSection{Unavailable: signinSettingsUnreadMsg, Locked: true}
	}
	account := acct.Name
	if account == "" {
		account = acct.Sqid
	}
	sec := &SigninSection{}
	switch {
	case g != nil:
		sec.Host = g.Host
	case len(recs) == 1:
		sec.Host = recs[0].Host
	}
	switch state := signinStateOf(g); {
	case state == signinStatePending && g.State == signinOff:
		sec.Chip, sec.ChipClass, sec.Help = signinChipSwitchingOff, "chip-env", signinHelpSwitchingOff
	case state == signinStatePending:
		sec.Chip, sec.ChipClass, sec.Help = signinChipSwitchingOn, "chip-canary", signinHelpSwitchingOn
	case state == signinOn:
		sec.Chip, sec.ChipClass, sec.CanOff = signinChipOn, "chip-canary", true
		sec.Help = strings.ReplaceAll(signinHelpOn, "{account}", account)
	default:
		sec.Chip, sec.ChipClass, sec.CanOn = signinChipOff, "chip-env", true
		sec.Help = strings.ReplaceAll(signinHelpOff, "{account}", account)
	}
	sec.Locked = sec.CanOff || (g != nil && g.pending())
	if g != nil && g.Cause != "" && sec.Locked {
		sec.Stopped, sec.Host = true, ""
		sec.Cause = strings.ReplaceAll(signinCauseLine, "{Cause}", upperFirst(g.Cause))
		if sec.CanOff {
			sec.After, sec.Help = signinCauseAfter, ""
		}
	}
	return sec
}

// The off confirmation's approved strings.
const (
	signinConfirmOffTitle  = "Turn off the sign-in gate?"                                                                                 // copy: confirm.off.title
	signinConfirmOffNow    = "Only members can open {host} now."                                                                          // copy: confirm.off.now
	signinConfirmOffAfter  = "Turning it off opens it to everyone. Its old password is gone, so set a new one if it should stay private." // copy: confirm.off.after
	signinConfirmOffButton = "Turn off and open to everyone"                                                                              // copy: confirm.off.button
)

// signinOffConfirm is the settings form's confirm card for Turn off, nil
// when the gate is not on (the clear then answers as it stands). A row that
// cannot be read is a refusal: the request stops there, so a clear never
// runs without its warning having been shown.
func (s *Server) signinOffConfirm(ctx context.Context, acct *Account, app, raw string) (*ConfirmView, *signinRefusal) {
	g, err := signinGateRow(ctx, s.store.db, acct.ID, app)
	if err != nil {
		return nil, signinUnread(acct.Sqid, app, "read the gate for the confirmation", err)
	}
	if g == nil || g.State != signinOn {
		return nil, nil
	}
	return &ConfirmView{
		Title:  signinConfirmOffTitle,
		Lines:  []string{strings.ReplaceAll(signinConfirmOffNow, "{host}", g.Host), signinConfirmOffAfter},
		Action: "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app) + "/signin-gate",
		Fields: [][2]string{{"csrf", csrfToken(raw)}, {"action", signinOff}},
		Button: signinConfirmOffButton, Danger: true, CancelTab: "settings/domains",
	}, nil
}

// upperFirst is s with a lower-case ASCII first letter upper-cased: a stored
// cause is a lower-case clause of the approved copy (cause.*), and the
// section starts a sentence with it. Anything else is left as it is.
func upperFirst(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}
