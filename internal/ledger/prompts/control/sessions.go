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

// sessionIDRe is a Claude Code transcript id: the file's basename
// (transcript.Session.ID — "the file's basename"). There are TWO real
// shapes on disk, not one: a top-level session is a UUID
// (aaaaaaaa-0000-0000-0000-000000000001), but 92%+ of files on a real
// machine are subagent transcripts under <session>/subagents/*.jsonl —
// transcript.Discover deliberately walks into that directory — and their
// basenames are `agent-<hex>` (observed on real trees as 17 lowercase hex
// characters after the prefix; `{6,}` here is a floor, not a pin, so a
// length change upstream does not need a code change here).
//
// This is a SHAPE check, not an existence check: it catches a typo'd or
// hand-invented id at parse time (a `#` swapped for nothing, a truncated
// paste), which is cheap to do here and expensive to debug at the sweep.
// It does NOT and cannot confirm the id names a session this machine
// actually has — that requires the discovered session list, which this
// package never reads (§3.3: control parses files, it doesn't walk
// transcripts). Whether a well-shaped id matches no real session is Task 6's
// problem, at the point it has both the sessions file and Discover's output
// in hand.
var sessionIDRe = regexp.MustCompile(`^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|agent-[0-9a-f]{6,})$`)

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
			// "withhold <id> <reason>" carries NO note (§6.3: "tombstone: date,
			// prompt count, reason — no content"). A trailing field used to be
			// folded into Note, which meant a second line concatenated onto
			// this one by a missing newline — "withhold X security omit Y" —
			// parsed clean, silently swallowed "omit Y", and published Y in
			// full. Extra fields here are an error, exactly like omit's.
			if len(fields) > 3 {
				return nil, fmt.Errorf("control: sessions line %d: withhold %s takes no fields after the reason — got %q; "+
					"a run-on line (e.g. two dispositions joined onto one line) silently drops the extra id from this file", n, id, strings.Join(fields[3:], " "))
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
