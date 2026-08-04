// Package control implements spec §6.3 in code: the contributor's personal
// redaction budget, the session escape hatches and their fixed reason
// vocabulary, and the mandatory centralised-service sweep with its
// disposition requirement. Every parser here is STRICT — an unrecognised
// verb, an unknown reason, a withhold with no reason, a duplicate id, or a
// malformed session id is a hard error naming the line, never a skip. A
// silently-ignored typo in one of these files is a session the contributor
// meant to withhold publishing anyway (Global Constraints: "the line-oriented
// --personal/--sessions files reject any line they do not fully understand
// rather than skipping it").
package control

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Reason is §6.3's vocabulary, VERBATIM and closed. A reason outside this set
// is a parse error, not a free-text field: the vocabulary is the published
// contract that makes tombstones comparable across contributors.
type Reason string

const (
	PersonalSafety Reason = "personal-safety" // sharing would cause or attract harm to a person
	Security       Reason = "security"        // would reveal secrets whose exposure could cause harm
	ThirdParty     Reason = "third-party"     // centres on an identifiable person who didn't opt in
	BeyondIntent   Reason = "beyond-intent"   // consequences beyond revealing the human's intent
)

// reasons is the closed vocabulary, in the order §6.3 lists them.
var reasons = []Reason{PersonalSafety, Security, ThirdParty, BeyondIntent}

// Reasons returns the closed vocabulary. It is the set a `withhold` line may
// name; TestReasonVocabularyIsExactlyFour pins both the count and the text.
func Reasons() []Reason {
	out := make([]Reason, len(reasons))
	copy(out, reasons)
	return out
}

func validReason(r Reason) bool {
	for _, x := range reasons {
		if x == r {
			return true
		}
	}
	return false
}

// Mode is what a sessions-file line does.
//
//	withhold <id> <reason>  → tombstone: date, prompt count, reason. No content.
//	omit <id>               → not even a tombstone; only the aggregate count.
//	reviewed <id> <note>    → CARLOS addition (ruling 4): the contributor read a
//	                          crown-jewel-flagged session and judged its PUBLISHED
//	                          material safe. Counted publicly as security_reviewed.
type Mode string

const (
	ModeWithhold Mode = "withhold"
	ModeOmit     Mode = "omit"
	ModeReviewed Mode = "reviewed"
)

// Control is one session's disposition.
type Control struct {
	Mode   Mode
	Reason Reason // set only for ModeWithhold
	Note   string // set only for ModeReviewed
}

// sessionIDRe is a Claude Code transcript id: the file's basename, which is
// always a UUID (see transcript.Session.ID — "the file's basename"). A line
// naming anything else is not a session this machine could ever have, and
// STRICT means catching that at parse time rather than at the sweep, where a
// typo'd id would silently fail to match any flagged session and publish it.
var sessionIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ParseSessions is STRICT: an unrecognised verb, an unknown reason, a
// withhold with no reason, a duplicate id, or a malformed session id is a
// hard error naming the line. A silently-skipped `withold` typo publishes the
// session the contributor meant to withhold.
func ParseSessions(r io.Reader) (map[string]Control, error) {
	out := make(map[string]Control)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		verb := fields[0]

		var mode Mode
		switch verb {
		case string(ModeWithhold):
			mode = ModeWithhold
		case string(ModeOmit):
			mode = ModeOmit
		case string(ModeReviewed):
			mode = ModeReviewed
		default:
			return nil, fmt.Errorf("control: sessions line %d: unrecognised verb %q — want withhold, omit, or reviewed", n, verb)
		}

		if len(fields) < 2 {
			return nil, fmt.Errorf("control: sessions line %d: %s needs a session id", n, verb)
		}
		id := fields[1]
		if !sessionIDRe.MatchString(id) {
			return nil, fmt.Errorf("control: sessions line %d: %q is not a session id — want a lowercase UUID (the transcript file's basename)", n, id)
		}
		if _, dup := out[id]; dup {
			return nil, fmt.Errorf("control: sessions line %d: duplicate session id %q — every id may appear on only one line", n, id)
		}

		c := Control{Mode: mode}
		switch mode {
		case ModeWithhold:
			if len(fields) < 3 {
				return nil, fmt.Errorf("control: sessions line %d: withhold %s needs a reason — want one of %s", n, id, reasonList())
			}
			reason := Reason(fields[2])
			if !validReason(reason) {
				return nil, fmt.Errorf("control: sessions line %d: %q is not a recognised reason — want one of %s", n, fields[2], reasonList())
			}
			c.Reason = reason
			if len(fields) > 3 {
				c.Note = strings.Join(fields[3:], " ")
			}
		case ModeOmit:
			// "omit <id> leaves only the aggregate omitted count" — no reason,
			// no note. Extra fields here would be silently discarded content,
			// which STRICT does not allow.
			if len(fields) > 2 {
				return nil, fmt.Errorf("control: sessions line %d: omit %s takes no reason or note", n, id)
			}
		case ModeReviewed:
			if len(fields) < 3 {
				return nil, fmt.Errorf("control: sessions line %d: reviewed %s needs a note — the record of what was checked", n, id)
			}
			c.Note = strings.Join(fields[2:], " ")
		}
		out[id] = c
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("control: read sessions: %w", err)
	}
	return out, nil
}

func reasonList() string {
	names := make([]string, len(reasons))
	for i, r := range reasons {
		names[i] = string(r)
	}
	return strings.Join(names, ", ")
}
