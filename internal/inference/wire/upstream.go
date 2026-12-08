package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Caps is what one vendor takes beyond the common chat-completions body.
// Plan 3's key file carries it as JSON (R11), so the tags are fixed (R18).
type Caps struct {
	DeveloperRole        bool     `json:"developer_role"`
	PromptCacheKey       bool     `json:"prompt_cache_key"`
	PromptCacheRetention bool     `json:"prompt_cache_retention"`
	StoreFalse           bool     `json:"store_false"`
	ReasoningEcho        []string `json:"reasoning_echo"`   // of reasoning_content, reasoning, reasoning_text
	MaxTokensField       string   `json:"max_tokens_field"` // "max_completion_tokens" or "max_tokens"; "" is the first
}

// upstreamBody is the vendor request. Its fields are in a fixed order and
// every value comes from a checked Request field, so the bytes are a
// function of the request and the caps alone.
type upstreamBody struct {
	Model                string           `json:"model"`
	Messages             []upMessage      `json:"messages"`
	MaxCompletionTokens  *int64           `json:"max_completion_tokens,omitempty"`
	MaxTokens            *int64           `json:"max_tokens,omitempty"`
	Temperature          *float64         `json:"temperature,omitempty"`
	TopP                 *float64         `json:"top_p,omitempty"`
	PresencePenalty      *float64         `json:"presence_penalty,omitempty"`
	FrequencyPenalty     *float64         `json:"frequency_penalty,omitempty"`
	Seed                 *int64           `json:"seed,omitempty"`
	Stop                 json.RawMessage  `json:"stop,omitempty"`
	Stream               bool             `json:"stream,omitempty"`
	StreamOptions        *upStreamOptions `json:"stream_options,omitempty"`
	ResponseFormat       json.RawMessage  `json:"response_format,omitempty"`
	Tools                []upTool         `json:"tools,omitempty"`
	ToolChoice           json.RawMessage  `json:"tool_choice,omitempty"`
	ParallelToolCalls    *bool            `json:"parallel_tool_calls,omitempty"`
	ReasoningEffort      string           `json:"reasoning_effort,omitempty"`
	PromptCacheKey       string           `json:"prompt_cache_key,omitempty"`
	PromptCacheRetention string           `json:"prompt_cache_retention,omitempty"`
	Store                *bool            `json:"store,omitempty"`
}

type upStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type upMessage struct {
	Role string `json:"role"`
	// Content is always present: a string, text parts, or null (an
	// assistant turn with tool calls or reasoning only, as the client sent).
	Content          any          `json:"content"`
	ToolCalls        []upToolCall `json:"tool_calls,omitempty"`
	ReasoningContent *string      `json:"reasoning_content,omitempty"`
	Reasoning        *string      `json:"reasoning,omitempty"`
	ReasoningText    *string      `json:"reasoning_text,omitempty"`
	ToolCallID       string       `json:"tool_call_id,omitempty"`
	Name             string       `json:"name,omitempty"`
}

type upTextPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type upToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type upTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
		Strict      *bool           `json:"strict,omitempty"`
	} `json:"function"`
}

// Upstream encodes r for the vendor. model is vendorModel; the token field
// caps names is always maxTokens, the caller's effective maximum; a stream
// always asks for usage (§8.4); reasoningEffort is sent when non-empty (the
// caller has checked it against the alias). Fields §2.2 drops are absent,
// and the caps decide developer, the prompt-cache fields, store: false and
// which reasoning field an assistant turn may echo. An error means bad
// arguments or caps; it never names a request value.
func (r *Request) Upstream(vendorModel string, maxTokens int64, reasoningEffort string, caps Caps) ([]byte, error) {
	if vendorModel == "" {
		return nil, errors.New("inference wire: empty vendor model")
	}
	if maxTokens < 1 {
		return nil, fmt.Errorf("inference wire: max tokens %d is not positive", maxTokens)
	}
	echo, err := caps.echoSet()
	if err != nil {
		return nil, err
	}
	b := upstreamBody{
		Model:            vendorModel,
		Messages:         make([]upMessage, 0, len(r.Messages)),
		Temperature:      r.Temperature,
		TopP:             r.TopP,
		PresencePenalty:  r.PresencePenalty,
		FrequencyPenalty: r.FrequencyPenalty,
		Seed:             r.Seed,
		Stop:             r.Stop,
		Stream:           r.Stream,
		ResponseFormat:   r.ResponseFormat,
		ToolChoice:       r.ToolChoice,
		// An empty tools array is omitted: Pi sends one when no tools are
		// on, and OpenAI refuses it.
		Tools:             make([]upTool, 0, len(r.Tools)),
		ParallelToolCalls: r.ParallelToolCalls,
		ReasoningEffort:   reasoningEffort,
	}
	switch caps.MaxTokensField {
	case "", "max_completion_tokens":
		b.MaxCompletionTokens = &maxTokens
	case "max_tokens":
		b.MaxTokens = &maxTokens
	default:
		return nil, fmt.Errorf("inference wire: caps max_tokens_field %q is neither max_completion_tokens nor max_tokens", caps.MaxTokensField)
	}
	if r.Stream {
		b.StreamOptions = &upStreamOptions{IncludeUsage: true}
	}
	if caps.PromptCacheKey {
		b.PromptCacheKey = r.PromptCacheKey
	}
	if caps.PromptCacheRetention {
		b.PromptCacheRetention = r.PromptCacheRetention
	}
	if caps.StoreFalse {
		b.Store = new(bool)
	}
	for _, m := range r.Messages {
		b.Messages = append(b.Messages, upstreamMessage(m, caps.DeveloperRole, echo))
	}
	for _, t := range r.Tools {
		var u upTool
		u.Type = "function"
		u.Function.Name, u.Function.Description = t.Name, t.Description
		u.Function.Parameters, u.Function.Strict = t.Parameters, t.Strict
		b.Tools = append(b.Tools, u)
	}
	return encode(b)
}

// Validate refuses the caps Upstream would refuse, with Upstream's error:
// a reasoning_echo entry that is not a reasoning field, or a
// max_tokens_field that is neither max_completion_tokens nor max_tokens.
// Plan 3's key-file loader calls it, so bad caps stop the gateway at start
// instead of failing every request (plan 3 preflight F4).
func (c Caps) Validate() error {
	if _, err := c.echoSet(); err != nil {
		return err
	}
	switch c.MaxTokensField {
	case "", "max_completion_tokens", "max_tokens":
		return nil
	}
	return fmt.Errorf("inference wire: caps max_tokens_field %q is neither max_completion_tokens nor max_tokens", c.MaxTokensField)
}

// echoSet is caps.ReasoningEcho as a set; a name outside the three
// reasoning fields is a caps error.
func (c Caps) echoSet() (map[string]bool, error) {
	out := make(map[string]bool, len(c.ReasoningEcho))
	for _, f := range c.ReasoningEcho {
		known := false
		for _, k := range reasoningFields {
			known = known || f == k
		}
		if !known {
			return nil, fmt.Errorf("inference wire: caps reasoning_echo %q is not a reasoning field", f)
		}
		out[f] = true
	}
	return out, nil
}

func upstreamMessage(m Message, developerRole bool, echo map[string]bool) upMessage {
	u := upMessage{Role: m.Role, ToolCallID: m.ToolCallID, Name: m.Name}
	if u.Role == "developer" && !developerRole {
		u.Role = "system"
	}
	switch {
	case m.Content == nil:
		u.Content = nil
	case m.Content.Text != nil:
		u.Content = *m.Content.Text
	default:
		parts := make([]upTextPart, 0, len(m.Content.Parts))
		for _, p := range m.Content.Parts {
			parts = append(parts, upTextPart{Type: "text", Text: p})
		}
		u.Content = parts
	}
	for _, tc := range m.ToolCalls {
		var c upToolCall
		c.ID, c.Type = tc.ID, "function"
		c.Function.Name, c.Function.Arguments = tc.Name, tc.Arguments
		u.ToolCalls = append(u.ToolCalls, c)
	}
	// The echo goes back in the field it arrived in, and only if the
	// vendor takes that field; otherwise it is dropped.
	if m.ReasoningField != "" && echo[m.ReasoningField] {
		text := m.Reasoning
		switch m.ReasoningField {
		case "reasoning_content":
			u.ReasoningContent = &text
		case "reasoning":
			u.Reasoning = &text
		case "reasoning_text":
			u.ReasoningText = &text
		}
	}
	return u
}

// encode marshals v compactly without HTML escaping, so text and raw
// schemas reach the vendor (and the client) as written. Struct and sorted
// map encoding make the bytes deterministic.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("inference wire: encode: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
