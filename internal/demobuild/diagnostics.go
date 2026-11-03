package demobuild

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DraftCopy was approved by delegation: Luna copy pass, 2026-11-03 (R22).
// Callers use copy IDs for platform refusals; tool output is never substituted
// into these messages.
var DraftCopy = map[string]string{
	"DEMO-SOURCE": "The source archive does not match the demo starter requirements.",
	"DEMO-BUILD":  "The demo build could not be completed.",
}

var (
	ErrSource = errors.New("DEMO-SOURCE")
	ErrLock   = errors.New("DEMO-BUILD")
)

func safeDiagnosticFile(file string) bool {
	return validPath(file) && !secretMessage.MatchString(file)
}

type Diagnostic struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

const (
	diagnosticRawMax     = 64 * 1024
	diagnosticMaxBytes   = 16 * 1024
	diagnosticMaxEntries = 50
)

var (
	diagnosticLine = regexp.MustCompile(`^([^:]+):([0-9]+):(?:[0-9]+:)?[ \t]*(.*)$`)
	ansiSequence   = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[@-_])")
	secretMessage  = regexp.MustCompile(`(?i)(bearer\s|token|password|passwd|secret|credential|authorization|[A-Z_][A-Z_0-9]*=|[a-z0-9_+/=-]{32,})`)
	hostPath       = regexp.MustCompile("(?:^|[^[:alnum:]_./~-])(?:/|[A-Za-z]:[\\\\/]|\\.\\.[\\\\/]|~[\\\\/])")
)

// TrimDiagnostics accepts only relative file:line[:column]:message records.
// It drops banners and messages containing paths, credentials or environment
// assignments instead of trying to infer which fragment of them is safe.
func TrimDiagnostics(raw []byte) []Diagnostic {
	out, _ := TrimDiagnosticsWithStatus(raw)
	return out
}

func TrimDiagnosticsWithStatus(raw []byte) ([]Diagnostic, bool) {
	cut := len(raw) > diagnosticRawMax
	if cut {
		raw = raw[:diagnosticRawMax]
		if i := strings.LastIndexByte(string(raw), '\n'); i >= 0 {
			raw = raw[:i]
		} else {
			return nil, true
		}
	}
	clean := ansiSequence.ReplaceAllString(strings.ToValidUTF8(string(raw), ""), "")
	var out []Diagnostic
	remaining := diagnosticMaxBytes
	for _, line := range strings.Split(clean, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(out) == diagnosticMaxEntries {
			cut = true
			break
		}
		m := diagnosticLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		file := strings.TrimPrefix(m[1], "./")
		if !safeDiagnosticFile(file) {
			continue
		}
		n, err := strconv.Atoi(m[2])
		if err != nil || n <= 0 {
			continue
		}
		msg := strings.TrimSpace(m[3])
		if strings.ContainsAny(msg, "\\\x1b") || secretMessage.MatchString(msg) || hostPath.MatchString(msg) {
			continue
		}
		bad := false
		for _, r := range msg {
			if unicode.IsControl(r) && r != '\t' {
				bad = true
			}
			if unicode.Is(unicode.Cf, r) {
				bad = true
			}
		}
		if bad || msg == "" {
			continue
		}
		// Count every returned string byte, including filenames, within the budget.
		room := remaining - len(file)
		if room <= 0 {
			cut = true
			break
		}
		if len(msg) > room {
			cut = true
			msg = msg[:room]
			for !utf8.ValidString(msg) {
				msg = msg[:len(msg)-1]
			}
		}
		if msg == "" {
			break
		}
		out = append(out, Diagnostic{File: file, Line: n, Message: msg})
		remaining -= len(file) + len(msg)
	}
	return out, cut
}
