package wire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

var (
	// ErrEventTooLarge: one server-sent event's data, or one of its lines,
	// is over the reader's limit.
	ErrEventTooLarge = errors.New("inference wire: vendor event over the size limit")
	// ErrVendorError: the vendor sent an error object, in the stream or as
	// a 2xx body. The vendor's text is never carried, so it cannot reach a
	// client or a log.
	ErrVendorError = errors.New("inference wire: vendor error object")
	// ErrVendorBody: a vendor event or body is not a JSON object, or its
	// usage object is malformed.
	ErrVendorBody = errors.New("inference wire: malformed vendor body")
)

// Usage is the vendor's usage object: prompt_tokens,
// prompt_tokens_details.cached_tokens, completion_tokens (reasoning
// included) and completion_tokens_details.reasoning_tokens (§8.4).
type Usage struct{ Prompt, Cached, Completion, Reasoning int64 }

// SSEReader reads a vendor's server-sent event stream one event at a time.
// Lines end in LF or CRLF. Comment lines (":") and fields other than data
// are skipped; an event with no data is not returned.
type SSEReader struct {
	br       *bufio.Reader
	maxEvent int
	data     []byte
	has      bool // a data line arrived since the last event
}

// NewSSEReader reads events of at most maxEvent bytes of joined data.
func NewSSEReader(r io.Reader, maxEvent int) *SSEReader {
	return &SSEReader{br: bufio.NewReaderSize(r, 64<<10), maxEvent: maxEvent}
}

// Next returns one event's data, its data lines joined with "\n"; the
// terminating "[DONE]" is returned as data like any other. It returns
// io.EOF at a clean end, io.ErrUnexpectedEOF when the stream ends inside
// an event or a line, ErrEventTooLarge over the limit, and otherwise the
// underlying reader's error.
func (r *SSEReader) Next() ([]byte, error) {
	if r.maxEvent < 1 {
		return nil, ErrEventTooLarge
	}
	for {
		line, err := r.line()
		if err != nil {
			if errors.Is(err, io.EOF) && (r.has || len(line) > 0) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if len(line) == 0 {
			if !r.has {
				continue
			}
			ev := r.data
			r.data, r.has = nil, false
			if len(ev) == 0 {
				continue
			}
			return ev, nil
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		if string(field) != "data" {
			continue
		}
		value = bytes.TrimPrefix(value, []byte(" "))
		if r.has {
			r.data = append(r.data, '\n')
		}
		r.data, r.has = append(r.data, value...), true
		if len(r.data) > r.maxEvent {
			return nil, ErrEventTooLarge
		}
	}
}

// line reads one line without its LF or CRLF. A line longer than the limit
// allows is ErrEventTooLarge however it ends. At the end of input it
// returns the unterminated rest with io.EOF.
func (r *SSEReader) line() ([]byte, error) {
	// Room for "data: ", the limit and a CRLF.
	limit := r.maxEvent + len("data: ") + 2
	var long []byte
	for {
		frag, err := r.br.ReadSlice('\n')
		if len(long)+len(frag) > limit {
			return nil, ErrEventTooLarge
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, frag...)
			continue
		}
		line := frag
		if long != nil {
			line = append(long, frag...)
		}
		if err != nil {
			return line, err
		}
		line = bytes.TrimSuffix(line[:len(line)-1], []byte("\r"))
		return line, nil
	}
}

// StreamRewriter rewrites one streamed chat completion's events for the
// client. Alias replaces the vendor model; ClientUsage is whether the
// client asked for usage (stream_options.include_usage).
type StreamRewriter struct {
	Alias       string
	ClientUsage bool
}

// Event rewrites one event's data. model becomes the alias on every chunk.
// Without ClientUsage the usage-only chunk (empty choices, non-null usage)
// is dropped (out nil) and usage is removed from every other chunk; the
// usage is returned either way. "[DONE]" passes through. A vendor error
// object is ErrVendorError and is never forwarded.
func (sr *StreamRewriter) Event(data []byte) (out []byte, u *Usage, err error) {
	if string(data) == "[DONE]" {
		return data, nil, nil
	}
	m, u, err := vendorObject(data, sr.Alias)
	if err != nil {
		return nil, nil, err
	}
	if !sr.ClientUsage {
		if u != nil && emptyChoices(m["choices"]) {
			return nil, u, nil
		}
		delete(m, "usage")
	}
	out, err = encode(m)
	if err != nil {
		return nil, nil, err
	}
	return out, u, nil
}

// RewriteResponse rewrites a non-streaming completion: model becomes the
// alias and usage, which the client always sees here, is kept. The usage
// is nil when the body has none. A vendor error object is ErrVendorError.
func RewriteResponse(body []byte, alias string) ([]byte, *Usage, error) {
	m, u, err := vendorObject(body, alias)
	if err != nil {
		return nil, nil, err
	}
	out, err := encode(m)
	if err != nil {
		return nil, nil, err
	}
	return out, u, nil
}

// vendorObject decodes one vendor JSON object a level deep, refuses an
// error object, sets model to the alias and reads the usage.
func vendorObject(data []byte, alias string) (map[string]json.RawMessage, *Usage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return nil, nil, ErrVendorBody
	}
	if !absent(m["error"]) {
		return nil, nil, ErrVendorError
	}
	model, err := json.Marshal(alias)
	if err != nil {
		return nil, nil, ErrVendorBody
	}
	m["model"] = model
	u, err := parseUsage(m["usage"])
	if err != nil {
		return nil, nil, err
	}
	return m, u, nil
}

func emptyChoices(raw json.RawMessage) bool {
	if absent(raw) {
		return true
	}
	var items []json.RawMessage
	return json.Unmarshal(raw, &items) == nil && len(items) == 0
}

type vendorUsage struct {
	PromptTokens        *int64 `json:"prompt_tokens"`
	CompletionTokens    *int64 `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// parseUsage reads a usage object; absent or null is nil. It must carry
// prompt_tokens and completion_tokens as non-negative integers, with the
// cached and reasoning counts inside them, or the charge could not be
// trusted: that is ErrVendorBody.
func parseUsage(raw json.RawMessage) (*Usage, error) {
	if absent(raw) {
		return nil, nil
	}
	var v vendorUsage
	if err := json.Unmarshal(raw, &v); err != nil || v.PromptTokens == nil || v.CompletionTokens == nil {
		return nil, ErrVendorBody
	}
	u := &Usage{Prompt: *v.PromptTokens, Completion: *v.CompletionTokens}
	if v.PromptTokensDetails != nil {
		u.Cached = v.PromptTokensDetails.CachedTokens
	}
	if v.CompletionTokensDetails != nil {
		u.Reasoning = v.CompletionTokensDetails.ReasoningTokens
	}
	if u.Prompt < 0 || u.Completion < 0 || u.Cached < 0 || u.Reasoning < 0 || u.Cached > u.Prompt || u.Reasoning > u.Completion {
		return nil, ErrVendorBody
	}
	return u, nil
}
