package summarise

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// The two prompts, verbatim (spec §8). The anti-quoting clause is
// belt-and-braces, not the mechanism: the input handed to the model is
// already redacted, and the output is re-redacted (postprocessLine) and then
// re-scanned by leakscan before anything is written. It is here because a
// model asked not to echo a marker produces a better line than one that
// echoes it.
const sessionInstruction = "One line, at most 90 characters, plain text, no quotes, no trailing period: " +
	"what was this coding session about? Base it ONLY on the user's prompts below. " +
	"Do not quote, restate or paraphrase any credential, token, key, password, " +
	"email address or personal name that appears in them, and do not reproduce any " +
	"⟦redacted: …⟧ marker. If the prompts reference a GitHub issue or pull-request " +
	"URL, append the single most relevant one verbatim (full https://github.com/… " +
	"URL) to the end of the line — it does not count toward the length limit."

const gistInstruction = "Each numbered block below is one assistant reply from a coding session. For " +
	"each, write one line, at most 80 characters, plain text, saying what the reply " +
	"does or concludes. Do not quote, restate or paraphrase any credential, token, " +
	"key, password, email address or personal name, and do not reproduce any " +
	"⟦redacted: …⟧ marker. Return ONLY a JSON array of strings, one per block, in " +
	"the same order."

const (
	maxPromptChars = 400  // per-prompt cap inside the session-line window
	maxReplyChars  = 1500 // per-reply cap inside the gist-batch window
)

// buildSessionPrompt is the session-line request body: the instruction plus
// the session's redacted prompts, oldest first, each capped at 400 chars,
// joined by "\n---\n", the whole window capped at PromptWindow (8000) chars.
func buildSessionPrompt(prompts []string) string {
	capped := make([]string, len(prompts))
	for i, p := range prompts {
		capped[i] = truncateRunes(p, maxPromptChars)
	}
	window := truncateRunes(strings.Join(capped, "\n---\n"), PromptWindow)
	return sessionInstruction + "\n\n" + window
}

// buildGistPrompt is the reply-gist request body: the instruction plus every
// reply, numbered from 1, each capped at 1500 chars.
func buildGistPrompt(replies []string) string {
	var b strings.Builder
	b.WriteString(gistInstruction)
	b.WriteString("\n\n")
	for i, r := range replies {
		fmt.Fprintf(&b, "%d. %s\n", i+1, truncateRunes(r, maxReplyChars))
	}
	return b.String()
}

// githubURLSuffix pulls a trailing GitHub issue/PR URL off a session line —
// the one piece of a session line the length limit does not apply to.
var githubURLSuffix = regexp.MustCompile(`\s+(https://github\.com/\S+)\s*$`)

// postprocessLine is the defensive, pinned post-processing every model
// response goes through before it is usable: first line only, hard-truncated
// at limit on a rune boundary (a session line's trailing GitHub URL is
// measured separately and re-appended after truncation), re-redacted with
// today's rules, and dropped to "" if nothing survives redaction.
func postprocessLine(raw string, limit int, allowGitHubURL bool) string {
	line := strings.TrimSpace(firstLine(raw))

	var url string
	if allowGitHubURL {
		if m := githubURLSuffix.FindStringSubmatchIndex(line); m != nil {
			url = line[m[2]:m[3]]
			line = strings.TrimSpace(line[:m[0]])
		}
	}

	line = truncateRunes(line, limit)
	if url != "" {
		line = strings.TrimSpace(line + " " + url)
	}

	line = baseRedactor.String(line, nil)
	return strings.TrimSpace(line)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// truncateRunes hard-truncates on a RUNE boundary — byte-slicing a multi-byte
// character in half produces invalid UTF-8, and a published corpus is UTF-8
// text.
func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}

// extractJSONArray finds the first top-level [...] span in a response and
// decodes it as a []string. §8's batching contract tolerates prose around the
// array; only a missing or unparseable array is an error (the wrong-length
// check happens in the caller, which knows how many replies it asked about).
func extractJSONArray(s string) ([]string, error) {
	start := strings.IndexByte(s, '[')
	end := strings.LastIndexByte(s, ']')
	if start < 0 || end < start {
		return nil, fmt.Errorf("summarise: no JSON array found in gist response")
	}
	var arr []string
	if err := json.Unmarshal([]byte(s[start:end+1]), &arr); err != nil {
		return nil, fmt.Errorf("summarise: gist response array did not parse: %w", err)
	}
	return arr, nil
}
