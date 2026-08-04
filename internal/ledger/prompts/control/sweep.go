package control

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ParseTerms reads a crown-jewel term list: one term per line, blank lines
// and `#`-comments skipped, everything else taken verbatim (a term is
// whatever text is on the line — it may itself contain spaces, e.g. "ssm
// get-parameter"). It is deliberately permissive compared to ParseSessions
// and ParsePersonal: this file is PR-reviewed, not contributor-authored, so
// the fail-closed-on-a-typo posture those two need does not apply here — a
// malformed line in a reviewed file is a review-time defect, not a
// publish-time one.
//
// Duplicate lines ARE deduplicated, silently, rather than erroring or being
// counted twice. A duplicated term is not a typo worth failing a review over,
// but Sweep counts DISTINCT terms — a term that reached this slice twice
// would count as two "different" terms toward the threshold and lower the
// real bar without anyone intending it (a 3-term threshold effectively
// becoming 2 if one term is accidentally pasted in twice). Deduplicating here
// keeps ParseTerms's output honest about how many real terms it holds.
func ParseTerms(r io.Reader) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, line)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("control: read terms: %w", err)
	}
	return out, nil
}

// Flag is one session the sweep caught. Terms are the DISTINCT terms that
// matched, sorted — not occurrence counts. §6.3's mandatory case is "did this
// session's narrative touch the crown jewels at all", not "how many times";
// publishing a count would itself be a hint about how thoroughly a session
// discusses the platform's own defences, which is exactly the narrative the
// sweep exists to keep off the ledger even when it's withheld.
type Flag struct {
	SessionID string
	Terms     []string
}

// sessionIDFromPath mirrors transcript.ReadSession's own rule for a session's
// ID (the file's basename, extension stripped) without importing transcript
// — this package has no need of the rest of that parser, and pulling it in
// for one line would be an import for a triviality.
func sessionIDFromPath(path string) string {
	base := filepath.Base(path)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// DefaultThreshold is §6.3's deliberately conservative bar: 3 distinct
// crown-jewel terms. Sweep falls back to it whenever threshold <= 0, the
// same "<= 0 means the default" convention transcript.Discover uses for
// max — because a caller's zero-valued struct field (Task 6's
// BuildOpts.Threshold defaults to Go's zero value, 0, unless explicitly
// set) must never silently mean "flag every path": with the raw len(hit) >=
// threshold test, threshold 0 flags every session that contains zero of the
// listed terms too, which is every session on the machine.
const DefaultThreshold = 3

// Sweep is §6.3's mandatory centralised-service check. It scores the RAW
// transcript bytes, not the published material — the hazard §6.3 names is
// the narrative, and the narrative lives in the session the contributor
// remembers having, not in the handful of prompts that survive §6.2's much
// narrower publish scope. Measured 2026-08-04 over 91 recent transcripts:
// scored against raw transcripts, 35 files hit at least one term (max 179);
// scored against published prompts only, ONE file hit ONE term — scoring the
// published bytes would make a mandatory check decorative.
//
// A file is flagged when the number of DISTINCT terms it contains reaches
// threshold — occurrences of one term never add up to a second distinct
// term, which is what keeps a single crown-jewel word repeated throughout an
// ordinary session (say, this session's own transcript, which necessarily
// says "console" and "edge" a great many times) from tripping a check meant
// to catch a session that touches several different pieces of the platform's
// own defences at once.
func Sweep(terms []string, paths []string, threshold int) ([]Flag, error) {
	if threshold <= 0 {
		threshold = DefaultThreshold
	}
	var out []Flag
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("control: sweep: read %s: %w", path, err)
		}
		text := string(data)
		var hit []string
		for _, term := range terms {
			if term == "" {
				continue
			}
			if strings.Contains(text, term) {
				hit = append(hit, term)
			}
		}
		if len(hit) >= threshold {
			sort.Strings(hit)
			out = append(out, Flag{SessionID: sessionIDFromPath(path), Terms: hit})
		}
	}
	return out, nil
}

// Undisposed returns flagged sessions with no line in the sessions file. A
// non-empty result is a hard build failure listing every one, with the three
// dispositions spelled out — withhold, omit, or reviewed all count as
// disposed; there is no --force and no fourth option.
func Undisposed(flags []Flag, ctl map[string]Control) []Flag {
	var out []Flag
	for _, f := range flags {
		if _, ok := ctl[f.SessionID]; ok {
			continue
		}
		out = append(out, f)
	}
	return out
}
