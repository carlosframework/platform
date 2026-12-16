package main

// The sign-in watch's output rules (sign-in gate rulings R22, R23). While a
// deploy's, canary's or rollout's watch has any target whose sign-in gate is
// set or pending:
//
//   - every console- or box-supplied field (a box label, a region label, the
//     build probe, the DNS guidance's detail, guidance and records, a box's
//     failure word, a poll's diagnosis, a console error's text) goes through
//     signinField where a line is formatted, and becomes fixed text or
//     nothing, so no response bytes reach a formatter;
//   - and, as a backstop, everything the watch prints and the error it ends
//     with pass a signinSink, which lets out a write only when the whole
//     write is one approved line of the closed set (signinLines and the
//     watch's own fixed lines, over the deploy's own names and fixed text),
//     with no control byte, and then writes its own copy of it; anything else
//     becomes signinWithheldLine.
//
// A watch with no sign-in target has no sink, and signinField hands every
// field back as it came: it prints exactly what it always has.

import (
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/rolloutwords"
)

const (
	signinWithheldLine     = "(withheld: a watch with a sign-in host prints only its fixed lines)" // copy: NEW (ruling R22)
	signinFieldBox         = "(name withheld)"                                                     // copy: NEW (R23: a box label)
	signinFieldProbe       = "the app's build probe"                                               // copy: NEW (R23: the console's probe path)
	signinFieldProbeError  = "it is not a usable URL path"                                         // copy: NEW (R23: validBuildProbe's error, which quotes it)
	signinFieldDiag        = "it has not served this build yet"                                    // copy: NEW (R23: another host's poll diagnosis)
	signinFieldConsoleText = "the console's reason is not shown"                                   // copy: NEW (R23: a console error's text)
)

// signinFieldKind names a console- or box-supplied field.
type signinFieldKind int

const (
	fieldBox          signinFieldKind = iota // a box's label
	fieldRegion                              // a region label: dropped
	fieldProbe                               // the console's build probe
	fieldProbeError                          // validBuildProbe's error
	fieldDNSDetail                           // a domain's detail: dropped
	fieldDNSGuidance                         // a domain's guidance: dropped
	fieldDNSRecords                          // a domain's DNS records: dropped
	fieldDiag                                // a poll's diagnosis for a host with no sign-in gate
	fieldConsoleError                        // a console error's text
	fieldFailure                             // a box's failure word
)

// signinField is the one helper every console- or box-supplied field goes
// through on its way into a line of a watch (ruling R23). In a watch with no
// sign-in host it is v. In one with any, a string is kind's fixed text (""
// for a field that is dropped), and anything else (a domain's records) is
// its zero value: dropped.
func signinField[T any](signin bool, kind signinFieldKind, v T) T {
	if !signin {
		return v
	}
	var out T
	if p, ok := any(&out).(*string); ok {
		s, _ := any(v).(string)
		*p = signinFieldText(kind, s)
	}
	return out
}

func signinFieldText(kind signinFieldKind, v string) string {
	switch kind {
	case fieldBox:
		return signinFieldBox
	case fieldProbe:
		if v == "" {
			return "" // no probe: the watch reads the version header, and says so
		}
		return signinFieldProbe
	case fieldProbeError:
		return signinFieldProbeError
	case fieldDiag:
		return signinFieldDiag
	case fieldConsoleError:
		return signinFieldConsoleText
	case fieldFailure:
		// The box's word only picks one of this binary's own phrases.
		return signinFailedReason(v)
	}
	return ""
}

// signinDomains is domains as a sign-in watch's DNS guidance may read them:
// with no detail, guidance or records of the console's.
func signinDomains(signin bool, domains []apiDomainRecord) []apiDomainRecord {
	out := make([]apiDomainRecord, len(domains))
	for i, d := range domains {
		d.Detail = signinField(signin, fieldDNSDetail, d.Detail)
		d.Guidance = signinField(signin, fieldDNSGuidance, d.Guidance)
		d.Records = signinField(signin, fieldDNSRecords, d.Records)
		out[i] = d
	}
	return out
}

// signinFrameLines are the watch's own lines that carry nothing but the
// deploy's names, counts and fixed words: the frame the sign-in lines sit
// in. In a template, %s is one or more of the deploy's names or a fixed
// reason, %d a number, %v a fixed detail (signinDetails), and %c a box's
// counts.
var signinFrameLines = []string{
	"",
	"live https://%s",
	"swapped https://%s",
	"installed https://%s (" + watchAsleepTail + ")",
	"failed https://%s: %v",
	"held https://%s: " + signinWatchHeldTail,
	"timed out waiting for %s to serve %s:",
	"  %s: %v",
	"full timeline: carlos logs --app %s --account %s --stream platform",
	watchIntro,
	watchTimeout,
	"  " + watchListFailed + ": %s",
	watchFailedSummary,
	watchHoldDownSummary,
	"box " + signinFieldBox + ": %c",
	"  box " + signinFieldBox + " is still working through this app's instances",
	"watching the X-Carlos-Version header: it reports the release ADOPTED, not the build running",
	"  a probe proves the process actually cycled — carlos apps build-probe --app %s /api/version",
	"watching " + signinFieldProbe + " for the build %s reports itself",
	"ignoring the console's build probe: " + signinFieldProbeError + " — watching the version header instead",
	"%s has a password gate and the console could not give the watch a pass: " + signinFieldConsoleText + "\n  %s is on %s. its version can't be checked from outside, so this host is not watched",
	"%s has a password gate and the console could not give the watch a pass: " + signinFieldConsoleText + "\n  watching it anyway. the gate will answer until the pass comes through, so this is likely to time out",
	"%s has a password gate. the watch checks the version with a 15-minute pass from the console",
	"canary live at https://%s",
	"promote it onward when you're happy — it costs no rung: carlos promote --app %s %s <channel>",
}

// signinDetails are the fixed details a "%v" may be: every sign-in line, the
// rollout's own fixed pending words, the failure phrases this binary knows,
// and the fixed text of a withheld diagnosis.
func signinDetails() []string {
	out := []string{watchPendingNotInstalled, watchPendingQueued, watchPendingRunning, watchPendingSettling,
		watchPendingWaiting, watchPendingDark, watchPendingUnlisted, watchPendingUnread, signinWatchFailedOther,
		signinFieldDiag}
	out = append(out, rolloutwords.Phrases()...)
	for _, l := range signinLines {
		if l != "%s" {
			out = append(out, strings.Split(strings.TrimSuffix(l, "\n"), "\n")...)
		}
	}
	return out
}

// signinSink is the backstop. A nil one is no boundary at all.
type signinSink struct {
	mu       sync.Mutex
	out      io.Writer
	closed   *regexp.Regexp
	withheld bool // the last line out was signinWithheldLine
}

// newSigninSink is the sink for a watch of targets, nil when none of them
// has a sign-in gate set or pending. names are the deploy's own names (app,
// account, version, channel); each target's host and shown host join them.
// signinPlainName is the shape of a name an approved line may carry: a
// lower-case host, an account or app name, a version or a channel.
var signinPlainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,252}$`)

func newSigninSink(targets []watchTarget, gated map[string]gateDoor, names ...string) *signinSink {
	signin := false
	for _, t := range targets {
		signin = signin || t.Signin || gated[t.Host] == doorSignin || gated[t.Host] == doorPending
		names = append(names, t.Host, t.shown())
	}
	if !signin {
		return nil
	}
	var vals, reasons []string
	for _, n := range names {
		// Only a plain name may stand in an approved line: a host or name
		// with a newline, a space or any other byte is left out, so a line
		// that carries it is withheld (Astra census R23 look).
		if signinPlainName.MatchString(n) {
			vals = append(vals, regexp.QuoteMeta(n))
		}
	}
	for _, r := range signinReasons {
		reasons = append(reasons, regexp.QuoteMeta(string(r)))
	}
	vals = append(append(vals, reasons...), regexp.QuoteMeta(signinOtherSite))
	v := "(?:" + strings.Join(vals, "|") + ")"
	slot := v + "(?:, " + v + ")*"
	var counts []string
	for _, c := range []string{watchCountSwapped, watchCountAsleep, watchCountFailed, watchCountHeld} {
		counts = append(counts, strings.ReplaceAll(regexp.QuoteMeta(c), "%d", `\d+`))
	}
	count := "(?:" + strings.Join(counts, "|") + ")"
	fill := func(tmpl, detail string) string {
		re := strings.ReplaceAll(regexp.QuoteMeta(tmpl), "%s", slot)
		re = strings.ReplaceAll(re, "%d", `\d+`)
		re = strings.ReplaceAll(re, "%c", count+"(?:, "+count+")*")
		return strings.ReplaceAll(re, "%v", detail)
	}
	var details []string
	for _, d := range signinDetails() {
		details = append(details, fill(d, ""))
	}
	detail := "(?:" + strings.Join(append(details, reasons...), "|") + ")"
	lines := []string{"(?:" + strings.Join(reasons, "|") + ")"} // a bare fixed reason
	for _, l := range signinLines {
		if l == "%s" {
			continue
		}
		// A reviewed line of two is approved whole, and each of its lines
		// alone (as an error carries it).
		lines = append(lines, fill(strings.TrimSuffix(l, "\n"), detail))
		for _, part := range strings.Split(strings.TrimSuffix(l, "\n"), "\n") {
			lines = append(lines, fill(part, detail))
		}
	}
	for _, l := range signinFrameLines {
		lines = append(lines, fill(l, detail))
		for _, part := range strings.Split(l, "\n") {
			lines = append(lines, fill(part, detail))
		}
	}
	return &signinSink{closed: regexp.MustCompile("^(?:" + strings.Join(lines, "|") + ")$")}
}

// approved reports whether text, one write without its last newline, is
// one approved line: of the closed set, with no control byte (no styling)
// and no newline but those an approved line of two has.
func (s *signinSink) approved(text string) bool {
	if strings.ContainsFunc(text, func(r rune) bool { return r != '\n' && (r < 0x20 || r == 0x7f) }) {
		return false
	}
	return s.closed.MatchString(text)
}

// pass is a write as the boundary lets it out: its own copy of an approved
// line, signinWithheldLine, or nothing (a withheld line after another).
func (s *signinSink) pass(write string) (string, bool) {
	text := strings.TrimSuffix(write, "\n")
	if s.approved(text) {
		s.withheld = false
		return strings.Clone(text), true
	}
	if s.withheld {
		return "", false
	}
	s.withheld = true
	return signinWithheldLine, true
}

// Write judges each write whole.
func (s *signinSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if out, ok := s.pass(string(p)); ok {
		if _, err := io.WriteString(s.out, out+"\n"); err != nil {
			return len(p), err
		}
	}
	return len(p), nil
}

// enter puts the sink in front of stdout for the watch; the func it
// returns ends that.
func (s *signinSink) enter() func() {
	if s == nil {
		return func() {}
	}
	prev := stdout
	s.out, stdout = prev, s
	return func() { stdout = prev }
}

// text is one line of text as the boundary lets it out, judged whole.
func (s *signinSink) text(t string) string {
	if s == nil {
		return t
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withheld = false
	out, _ := s.pass(t)
	return out
}

// filterErr is the watch's error as the boundary lets it out. The error is
// the watch's own lines, so each is judged as one write.
func (s *signinSink) filterErr(err error) error {
	if s == nil || err == nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withheld = false
	var kept []string
	for _, line := range strings.Split(err.Error(), "\n") {
		if out, ok := s.pass(line); ok {
			kept = append(kept, out)
		}
	}
	return errors.New(strings.Join(kept, "\n"))
}

// member reports whether line is one approved line (tests).
func (s *signinSink) member(line string) bool { return s.approved(line) }
