package fakevendor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/inference/wire"
)

// maxScriptFile bounds a script file.
const maxScriptFile = 1 << 20

var (
	scriptName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	// marker in a request's first user message names its script.
	marker = regexp.MustCompile(`\[fake-script:([a-z0-9][a-z0-9-]{0,63})\]`)
)

// Scripts are the named scripts of one file. They never change once
// parsed and nothing is kept between requests: a request's reply depends
// on its own messages only, so a retry gets the same reply and concurrent
// tasks cannot take each other's.
type Scripts struct{ byName map[string][]reply }

// reply is one answer, and how many tool results a harness sends back
// for it.
type reply struct {
	script Script
	calls  int
}

// scriptFile is the file's format.
type scriptFile struct {
	Scripts []struct {
		Name    string      `json:"name"`
		Replies []fileReply `json:"replies"`
	} `json:"scripts"`
}

type fileReply struct {
	Text      string `json:"text"`
	ToolCalls []struct {
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"tool_calls"`
	Reasoning string `json:"reasoning"`

	Usage   *fileUsage `json:"usage"`
	NoUsage bool       `json:"no_usage"`

	FirstByteDelay string `json:"first_byte_delay"`
	ChunkDelay     string `json:"chunk_delay"`
	FailAfter      int    `json:"fail_after"`

	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

type fileUsage struct {
	Prompt     int64 `json:"prompt_tokens"`
	Cached     int64 `json:"cached_tokens"`
	Completion int64 `json:"completion_tokens"`
	Reasoning  int64 `json:"reasoning_tokens"`
}

// ReadScripts reads and parses the file at path.
func ReadScripts(path string) (*Scripts, error) {
	b, err := readFile(path)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err // the path is named once, below
		}
		return nil, fmt.Errorf("script file %s: cannot open or read file: %w", path, err)
	}
	if len(b) > maxScriptFile {
		return nil, fmt.Errorf("script file %s: file is over 1 MiB", path)
	}
	s, err := ParseScripts(b)
	if err != nil {
		return nil, fmt.Errorf("script file %s: %w", path, err)
	}
	return s, nil
}

// readFile reads at most one byte over maxScriptFile.
func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxScriptFile+1))
}

// ParseScripts parses a script file, refusing one that cannot mean what
// it says: an unknown field, a reply no request could reach, or figures
// the gateway would not accept.
func ParseScripts(b []byte) (*Scripts, error) {
	var doc scriptFile
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil {
		return nil, fmt.Errorf("not valid JSON for a script file: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("not valid JSON for a script file: there is more after the first object")
	}
	if len(doc.Scripts) == 0 {
		return nil, errors.New("no scripts; add one under scripts")
	}
	s := &Scripts{byName: make(map[string][]reply, len(doc.Scripts))}
	for _, sc := range doc.Scripts {
		if !scriptName.MatchString(sc.Name) {
			return nil, fmt.Errorf("script name %q must be 1 to 64 lower-case letters, digits or hyphens, starting with a letter or digit", sc.Name)
		}
		if s.byName[sc.Name] != nil {
			return nil, fmt.Errorf("script %q is there twice; rename one", sc.Name)
		}
		if len(sc.Replies) == 0 {
			return nil, fmt.Errorf("script %q has no replies", sc.Name)
		}
		ids := map[string]bool{}
		for i, fr := range sc.Replies {
			r, err := fr.reply(ids)
			if err == nil {
				// A request moves past a reply by sending its tool results
				// back, so exactly the last one must not ask for any.
				last := i == len(sc.Replies)-1
				switch {
				case last && r.calls > 0:
					err = errors.New("the last reply calls a tool, so the harness will ask again; add a reply for its result")
				case !last && r.calls == 0:
					err = errors.New("only a completed tool call leads to another reply; make this the last one")
				}
			}
			if err != nil {
				return nil, fmt.Errorf("script %q, reply %d: %w", sc.Name, i+1, err)
			}
			s.byName[sc.Name] = append(s.byName[sc.Name], r)
		}
	}
	return s, nil
}

// reply checks fr and turns it into the Handler's Script. ids are the
// tool call ids the script has used.
func (fr fileReply) reply(ids map[string]bool) (reply, error) {
	s := Script{OmitUsage: fr.NoUsage, FailAfter: fr.FailAfter}
	var err error
	if s.FirstByteDelay, err = delay("first_byte_delay", fr.FirstByteDelay); err != nil {
		return reply{}, err
	}
	if s.ChunkDelay, err = delay("chunk_delay", fr.ChunkDelay); err != nil {
		return reply{}, err
	}
	if fr.Status != 0 {
		if fr.Status < 400 || fr.Status > 599 {
			return reply{}, fmt.Errorf("status %d must be 400 to 599; leave it out for an answer", fr.Status)
		}
		if fr.Text != "" || fr.ToolCalls != nil || fr.Reasoning != "" || fr.Usage != nil || fr.NoUsage || fr.ChunkDelay != "" || fr.FailAfter != 0 {
			return reply{}, errors.New("a reply with a status is a refusal; beside status it takes only body and first_byte_delay")
		}
		s.Status, s.Body = fr.Status, fr.Body
		return reply{script: s}, nil
	}
	if fr.Body != nil {
		return reply{}, errors.New("body needs a status")
	}
	if (fr.Text != "") == (len(fr.ToolCalls) > 0) {
		return reply{}, errors.New("needs one of text, tool_calls and status")
	}
	s.Chunks, s.Reasoning = pieces(fr.Text), pieces(fr.Reasoning)
	for _, tc := range fr.ToolCalls {
		switch {
		case tc.ID == "":
			return reply{}, errors.New("a tool call has no id")
		case ids[tc.ID]:
			return reply{}, fmt.Errorf("tool call id %q is used twice in this script", tc.ID)
		case tc.Name == "":
			return reply{}, fmt.Errorf("tool call %q has no name", tc.ID)
		case len(tc.Arguments) == 0 || tc.Arguments[0] != '{':
			return reply{}, fmt.Errorf("tool call %q: arguments must be a JSON object", tc.ID)
		}
		ids[tc.ID] = true
		var args bytes.Buffer
		if err := json.Compact(&args, tc.Arguments); err != nil {
			return reply{}, fmt.Errorf("tool call %q: arguments: %w", tc.ID, err)
		}
		s.ToolCalls = append(s.ToolCalls, wire.ToolCall{ID: tc.ID, Name: tc.Name, Arguments: args.String()})
	}
	if u := fr.Usage; u != nil {
		if fr.NoUsage {
			return reply{}, errors.New("usage and no_usage are both set; keep one")
		}
		if u.Cached < 0 || u.Reasoning < 0 || u.Prompt < u.Cached || u.Completion < u.Reasoning {
			return reply{}, errors.New("usage: cached_tokens must be 0 to prompt_tokens, and reasoning_tokens 0 to completion_tokens")
		}
		if u.Prompt > math.MaxInt64-u.Completion {
			return reply{}, errors.New("usage: prompt_tokens and completion_tokens add up to more than a total can hold")
		}
		s.Usage = &wire.Usage{Prompt: u.Prompt, Cached: u.Cached, Completion: u.Completion, Reasoning: u.Reasoning}
	}
	if n := s.events(); fr.FailAfter < 0 || fr.FailAfter > n {
		return reply{}, fmt.Errorf("fail_after %d must be 1 to %d, the chunks in this reply", fr.FailAfter, n)
	}
	r := reply{script: s}
	if fr.FailAfter == 0 {
		r.calls = len(s.ToolCalls)
	}
	return r, nil
}

func delay(field, v string) (time.Duration, error) {
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s %q must be a duration such as 90s or 250ms", field, v)
	}
	return d, nil
}

// pieces splits v as a provider streams it: up to 16 characters each, and
// two pieces at least when there are two characters.
func pieces(v string) []string {
	r := []rune(v)
	size := 16
	if len(r) <= size {
		size = (len(r) + 1) / 2
	}
	var out []string
	for len(r) > 0 {
		n := min(size, len(r))
		out, r = append(out, string(r[:n])), r[n:]
	}
	return out
}

// Next is the reply to a request body, for Handler.Next. The marker in its
// first user message names the script; with none, or one the file does not
// have, it is DefaultFor. The tool messages after its last user message
// choose the reply: each reply is past once every call it made has its
// result.
func (s *Scripts) Next(body []byte) Script {
	def := DefaultFor(body)
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil {
		return def
	}
	var name string
	var replies []reply
	results, seenUser := 0, false
	for _, m := range req.Messages {
		switch m.Role {
		case "user":
			if !seenUser {
				seenUser = true
				if f := marker.FindStringSubmatch(textOf(m.Content)); f != nil {
					name, replies = f[1], s.byName[f[1]]
				}
			}
			results = 0
		case "tool":
			results++
		}
	}
	if replies == nil {
		return def
	}
	left := results
	for _, r := range replies {
		if left == 0 {
			r.script.NonStream = def.NonStream
			return r.script
		}
		left -= r.calls
		if left < 0 || r.calls == 0 {
			break
		}
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": fmt.Sprintf("fake vendor: script %q has no reply after %d tool results", name, results),
		"type":    "invalid_request_error",
	}})
	return Script{Status: 400, Body: b}
}

// textOf is a message's text: its content when that is a string, or its
// text parts joined; "" when it is neither.
func textOf(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}
