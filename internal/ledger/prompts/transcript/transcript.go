// Package transcript reads Claude Code transcript CONTENT — the human's
// prompts and the assistant's text — from the machine it runs on. It is
// deliberately a SEPARATE parser from internal/ledger/carbon's, which reads
// the same files for usage numbers and whose record struct has nowhere to
// put content. Two parsers, because carbon's inability to see a prompt is a
// PROOF that a public carbon row cannot carry one, and a shared reader would
// delete that proof. separation_test.go enforces that neither imports the
// other. Spec §3.3, §5.2.
//
// This package never redacts. Turn.Text is RAW, so a reader of the redactor's
// tests can see exactly what the redactor was handed; the caller runs the
// §6.2 chain and the §6.5 re-scan before a byte reaches a corpus file.
package transcript

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	MaxLineBytes   = 16 << 20
	MaxFiles       = 20000
	MaxPromptText  = 1200 // published per-prompt cap (<session>.jsonl)
	MaxSnippet     = 240  // index.json first/last prompt snippet
	MaxReplySource = 1500 // assistant text handed to the gist summariser
	MinReplyChars  = 200  // below this a reply is not "substantial" (§8)
)

// transcriptExt is the only kind of file this package opens. Everything else
// under ~/.claude/projects — settings, locks, editor droppings — is walked
// past without being read.
const transcriptExt = ".jsonl"

// syntheticModel is the harness's stand-in on an error line. It names no
// model that ran, so it is excluded from Session.Models rather than
// published as one.
const syntheticModel = "<synthetic>"

// PromptSources is the ALLOWLIST of promptSource values that mean "a human
// typed this". Measured over 91 recent transcripts: typed 429, queued 40,
// suggestion_accepted 42 — against system 411 (<task-notification>), absent
// 311 (slash commands, compact continuations, local-command-stdout,
// interrupt stubs) and isMeta 220. An ABSENT promptSource is excluded and
// counted, never guessed at: fail-closed is the posture, and every transcript
// inside the ~1 week prune horizon carries the field.
var PromptSources = []string{"typed", "queued", "suggestion_accepted"}

// Turn is one published turn. Text is RAW here and redacted by the caller —
// this package never redacts, so a reader of redact_test.go can see exactly
// what the redactor was handed.
type Turn struct {
	N     int      // 1-based ordinal within the session; the gist anchor key
	Role  string   // "user" | "assistant"
	TS    string   // RFC3339 as written
	Text  string   // user: the prompt. assistant: text blocks joined, gist SOURCE only
	Tools []string // assistant only: sorted DISTINCT tool NAMES used in the turn.
	// Names are ops narrative (§6.2 keeps that); inputs and
	// results are neither read into Text nor published.
}

// Session is one transcript file's published shape plus what it took to read.
//
// StartedAt and EndedAt span the whole file's message lines, INCLUDING the
// ones this reader refused: a session's honest run window is when it ran, not
// when it happened to say something publishable.
type Session struct {
	ID        string // the file's basename — the session id
	Path      string
	StartedAt string
	EndedAt   string
	Models    []string // sorted; "<synthetic>" excluded
	Turns     []Turn
	Prompts   int
	Skipped   SkipCounts
}

// SkipCounts is what the reader refused to publish and why. Published as
// aggregate counts in index.json: a corpus that silently drops lines is not
// a working record.
//
// The counters are diagnostic, and a refused line is classified into the MOST
// SPECIFIC bucket that describes it — a `<system-reminder>` with no
// promptSource is a HarnessLine, not a NoPromptSource. The exclusion is
// identical either way; only the operator's reading of the numbers differs.
type SkipCounts struct {
	ToolResults    int
	HarnessLines   int // isMeta, <system-reminder>, <task-notification>, <command-*>, compact continuations
	NoPromptSource int
	ArrayContent   int
	Overlong       int
	Unparseable    int
}

// line is the shape a transcript line is decoded into. Unlike carbon's
// record this one reads content ON PURPOSE, and every field is here because
// something published needs it. ToolUseResult is json.RawMessage for its
// PRESENCE only — it is never decoded, because its contents are the single
// largest and least redactable material in the tree (93.67 MiB of the 872 MiB
// measured) and nothing published is derived from them.
type line struct {
	Type          string          `json:"type"`
	Timestamp     string          `json:"timestamp"`
	IsMeta        bool            `json:"isMeta"`
	PromptSource  string          `json:"promptSource"`
	ToolUseResult json.RawMessage `json:"toolUseResult"` // presence only; never decoded
	Message       struct {
		Role    string          `json:"role"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"` // string OR array; shape-tested
	} `json:"message"`
}

// contentBlock is one block of an assistant message's content array, and it
// is this package's OWN privacy boundary — the mirror image of carbon's
// record. `text` blocks join into Turn.Text, `tool_use` blocks contribute
// Name to Turn.Tools and nothing else, and a `thinking` block is matched by
// its type and discarded WITHOUT its field ever being read: there is no
// struct field named Thinking, Signature, Input or Content, so encoding/json
// has nowhere to put one.
type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
}

// maxLineBytes is MaxLineBytes as a variable, so the refusal path can be
// exercised against a fixture small enough to check into a repo. readerSize
// is the same trick for the OTHER path: a line only long enough to outgrow
// the read buffer takes the multi-fragment branch below, where the line is
// accumulated (or discarded) across several ReadSlice calls, and a 64 KiB
// fixture to reach it would be an absurd thing to check in. Nothing outside
// this package's tests changes either, and the tests that do are not
// parallel.
var (
	maxLineBytes = MaxLineBytes
	readerSize   = 64 << 10
)

// harnessTags are wrapper elements the harness injects into a user message.
// They are matched ANYWHERE in the string, not just at its start: a
// system-reminder is routinely appended to the end of a genuinely typed
// prompt, and fail-closed says the whole line goes rather than the reminder
// being surgically excised by a rule nobody has tested against next month's
// wrapper. Over-withholding is recoverable; publication is not (§6).
var harnessTags = []string{
	"<system-reminder>",
	"<task-notification>",
	"<local-command-stdout>",
	"<command-", // <command-name>, <command-message>, <command-args>, <command-contents>
}

// harnessPrefixes are whole-line harness stubs: the interrupt marker the CLI
// writes in the user's voice, and the compact continuation the harness writes
// when a session is resumed from a summary. Neither was typed by anybody, and
// the continuation in particular is a SUMMARY OF A PRIOR SESSION — publishing
// it would republish material the contributor never saw this reader take.
var harnessPrefixes = []string{
	"[Request interrupted",
	"This session is being continued from",
}

// ReadSession reads one transcript file into its published shape. It never
// fails on a bad LINE — a transcript being appended to while it is read ends
// mid-line, and one torn line must never cost the file's other turns — but it
// does fail on a file it cannot open, because a session that silently reads as
// empty would silently vanish from a cumulative corpus.
func ReadSession(path string) (*Session, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("transcript: opening %s: %w", path, err)
	}
	defer f.Close()

	s := &Session{
		ID:   strings.TrimSuffix(filepath.Base(path), transcriptExt),
		Path: path,
	}
	models := map[string]struct{}{}

	r := bufio.NewReaderSize(f, readerSize)
	var (
		buf     []byte
		tooLong bool
	)
	for {
		frag, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Mid-line. Keep accumulating until the cap, then keep READING
			// (discarding) until the newline — bufio.Scanner would abandon
			// the rest of the file here, costing every turn after the long
			// line.
			if !tooLong && len(buf)+len(frag) > maxLineBytes {
				tooLong = true
				buf = nil
			}
			if !tooLong {
				buf = append(buf, frag...)
			}
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("transcript: reading %s: %w", path, err)
		}
		raw := frag
		if len(buf) > 0 {
			raw = append(buf, frag...)
		}
		raw = trimLine(raw)
		switch {
		// tooLong is tested FIRST, ahead of the blank-line case: a line that
		// outgrew the buffer was discarded as it was read, so what arrives
		// here is only its tail, and that tail can trim to nothing. Counting
		// the blank case first would silently lose the refusal — an overlong
		// line reported as if it had never existed is exactly the dishonesty
		// SkipCounts is here to prevent.
		case tooLong || len(raw) > maxLineBytes:
			// Counted, never truncated: a line this reader could not hold is
			// a turn genuinely missing from the corpus, and the count is how
			// the operator finds out.
			s.Skipped.Overlong++
		case len(raw) == 0:
			// A blank line is not a refusal; nothing was there to publish.
		default:
			s.consume(raw, models)
		}
		buf, tooLong = nil, false
		if errors.Is(err, io.EOF) {
			s.Models = sortedKeys(models)
			return s, nil
		}
	}
}

// consume classifies one line and, if it survives every gate, appends a Turn.
func (s *Session) consume(raw []byte, models map[string]struct{}) {
	var l line
	if err := json.Unmarshal(raw, &l); err != nil {
		s.Skipped.Unparseable++
		return
	}
	switch l.Type {
	case "user":
		s.consumeUser(l)
	case "assistant":
		s.consumeAssistant(l, models)
	default:
		// attachment, file-history-snapshot, summary, mode, queue-operation…
		// None of them is a message, so none of them was refused publication:
		// they are walked past, exactly as a settings file is.
	}
}

// consumeUser applies the §6.2 provenance ALLOWLIST, in the order that gives
// the most specific refusal its own counter. Every gate here excludes; the
// ordering only decides which number the operator reads it in.
func (s *Session) consumeUser(l line) {
	s.span(l.Timestamp)

	// 1. A tool result. Presence of toolUseResult is the test — its bytes are
	// never decoded. This is first because a tool_result line also has array
	// content and no promptSource, and "tool result" is what it actually is.
	if hasJSON(l.ToolUseResult) {
		s.Skipped.ToolResults++
		return
	}
	// 2. isMeta beats the allowlist: the harness writes meta lines carrying a
	// plausible promptSource, and a provenance field the harness filled in is
	// not a human's typing.
	if l.IsMeta {
		s.Skipped.HarnessLines++
		return
	}
	// 3. The content must be a plain JSON string. Anything else — an array of
	// blocks, an object, a null, an absent field — is an unrecognised shape
	// and fails closed.
	text, ok := jsonString(l.Message.Content)
	if !ok {
		if isJSONArray(l.Message.Content) {
			s.Skipped.ArrayContent++
		} else {
			s.Skipped.Unparseable++
		}
		return
	}
	// 4. Harness wrappers, which the harness writes in the user's voice.
	if isHarnessText(text) {
		s.Skipped.HarnessLines++
		return
	}
	// 5. The allowlist itself. An ABSENT promptSource lands here and is
	// counted, never guessed at.
	if !allowedSource(l.PromptSource) {
		s.Skipped.NoPromptSource++
		return
	}

	s.Turns = append(s.Turns, Turn{
		N:    len(s.Turns) + 1,
		Role: "user",
		TS:   l.Timestamp,
		Text: text,
	})
	s.Prompts++
}

// consumeAssistant joins the turn's text blocks and collects its tool NAMES.
// Nothing else in the content array is read: a tool_use's input and a
// thinking block's body have no field to land in (see contentBlock).
func (s *Session) consumeAssistant(l line, models map[string]struct{}) {
	s.span(l.Timestamp)

	if m := l.Message.Model; m != "" && m != syntheticModel {
		models[m] = struct{}{}
	}

	var blocks []contentBlock
	if err := json.Unmarshal(l.Message.Content, &blocks); err != nil {
		// An assistant line whose content is not the block array this reader
		// understands is an unrecognised shape. Fail closed.
		s.Skipped.Unparseable++
		return
	}

	var texts []string
	tools := map[string]struct{}{}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				texts = append(texts, b.Text)
			}
		case "tool_use":
			if b.Name != "" {
				tools[b.Name] = struct{}{}
			}
		default:
			// thinking, redacted_thinking, server_tool_use, image… matched by
			// type and discarded. Their payload fields were never decoded.
		}
	}
	// Separate content blocks are separate emissions around tool calls, so a
	// blank line between them is the honest join: running them together would
	// fuse one block's last sentence onto the next block's first.
	text := strings.Join(texts, "\n\n")
	names := sortedKeys(tools)
	if text == "" && len(names) == 0 {
		// Nothing was emitted and nothing was refused.
		return
	}
	s.Turns = append(s.Turns, Turn{
		N:     len(s.Turns) + 1,
		Role:  "assistant",
		TS:    l.Timestamp,
		Text:  text,
		Tools: names,
	})
}

// span widens the session's run window. Timestamps are taken AS WRITTEN and
// in file order — transcripts are append-only, so the first message line's
// stamp is the start and the last one's is the end, with no parsing and no
// timezone to get wrong.
func (s *Session) span(ts string) {
	if ts == "" {
		return
	}
	if s.StartedAt == "" {
		s.StartedAt = ts
	}
	s.EndedAt = ts
}

func allowedSource(v string) bool {
	for _, s := range PromptSources {
		if v == s {
			return true
		}
	}
	return false
}

func isHarnessText(s string) bool {
	for _, tag := range harnessTags {
		if strings.Contains(s, tag) {
			return true
		}
	}
	t := strings.TrimSpace(s)
	for _, p := range harnessPrefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// hasJSON reports whether a raw field was present with a value other than
// null. The bytes are compared, never decoded.
func hasJSON(raw json.RawMessage) bool {
	t := strings.TrimSpace(string(raw))
	return t != "" && t != "null"
}

func jsonString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func isJSONArray(raw json.RawMessage) bool {
	t := strings.TrimSpace(string(raw))
	return strings.HasPrefix(t, "[")
}

func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func trimLine(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
