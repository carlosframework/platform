package wire

import (
	"encoding/json"
	"strconv"
)

// Message is one chat message after the strict parse (spec §2.2).
type Message struct {
	Role    string
	Content *Content // nil: null or absent (allowed on an assistant turn only)

	ToolCalls []ToolCall
	// ReasoningField is which of reasoning_content, reasoning and
	// reasoning_text the client used (Pi echoes reasoning in the field it
	// arrived in), and Reasoning its text. Both empty: none.
	ReasoningField, Reasoning string

	ToolCallID, Name string // tool messages only
}

// Content is a string, or an array of text parts. Exactly one of Text and
// Parts is set.
type Content struct {
	Text  *string
	Parts []string
}

// ToolCall is one function call on an assistant turn.
type ToolCall struct{ ID, Name, Arguments string }

var roles = map[string]bool{"system": true, "developer": true, "user": true, "assistant": true, "tool": true}

// reasoningFields is fixed so a message with two of them always names the
// same one as the second.
var reasoningFields = []string{"reasoning_content", "reasoning", "reasoning_text"}

// roleKeys is which message keys each role may carry. A key in no role's
// set is unknown_field; a key another role may carry is invalid_value
// (the copy note: "name on a non-tool message: invalid_value").
var roleKeys = map[string]map[string]bool{
	"system":    set("role", "content"),
	"developer": set("role", "content"),
	"user":      set("role", "content"),
	"assistant": set("role", "content", "tool_calls", "reasoning_content", "reasoning", "reasoning_text"),
	"tool":      set("role", "content", "tool_call_id", "name"),
}

var messageKeys = set("role", "content", "name", "tool_calls", "tool_call_id", "reasoning_content", "reasoning", "reasoning_text")

func parseMessages(raw json.RawMessage) ([]Message, *FieldError) {
	if absent(raw) {
		return nil, fail(MsgRequired, "messages")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return nil, fail(MsgInvalidValue, "messages")
	}
	out := make([]Message, 0, len(items))
	for i, item := range items {
		m, fe := parseMessage(item, "messages["+strconv.Itoa(i)+"]")
		if fe != nil {
			return nil, fe
		}
		out = append(out, m)
	}
	return out, nil
}

func parseMessage(raw json.RawMessage, path string) (Message, *FieldError) {
	var m Message
	o, fe := object(raw, path)
	if fe != nil {
		return m, fe
	}
	// The role decides which keys are allowed, so it is checked first.
	if absent(o["role"]) {
		return m, fail(MsgRequired, join(path, "role"))
	}
	if m.Role, fe = str(o["role"], join(path, "role")); fe != nil {
		return m, fe
	}
	if !roles[m.Role] {
		return m, fail(MsgUnknownRole, join(path, "role"))
	}
	allowed := roleKeys[m.Role]
	for _, k := range sortedKeys(o) {
		switch {
		case !messageKeys[k]:
			return m, fail(MsgUnknownField, join(path, echoName(k)))
		case !allowed[k]:
			return m, fail(MsgInvalidValue, join(path, k))
		}
	}
	if m.Content, fe = parseContent(o["content"], join(path, "content")); fe != nil {
		return m, fe
	}
	switch m.Role {
	case "assistant":
		return parseAssistant(m, o, path)
	case "tool":
		if absent(o["tool_call_id"]) {
			return m, fail(MsgRequired, join(path, "tool_call_id"))
		}
		if m.ToolCallID, fe = nonEmpty(o["tool_call_id"], join(path, "tool_call_id")); fe != nil {
			return m, fe
		}
		if m.Name, fe = optStr(o["name"], join(path, "name")); fe != nil {
			return m, fe
		}
	}
	if m.Content == nil {
		return m, fail(MsgRequired, join(path, "content"))
	}
	return m, nil
}

// parseAssistant: content may be null, "" or absent when the turn carries
// tool calls or one reasoning field (Pi's tool-only turn is content: null);
// with none of the three it is empty_assistant.
func parseAssistant(m Message, o obj, path string) (Message, *FieldError) {
	var fe *FieldError
	if m.ToolCalls, fe = parseToolCalls(o["tool_calls"], join(path, "tool_calls")); fe != nil {
		return m, fe
	}
	for _, f := range reasoningFields {
		if absent(o[f]) {
			continue
		}
		if m.ReasoningField != "" {
			return m, fail(MsgTwoReasoningFields, join(path, f))
		}
		if m.Reasoning, fe = str(o[f], join(path, f)); fe != nil {
			return m, fe
		}
		m.ReasoningField = f
	}
	if !m.Content.hasText() && len(m.ToolCalls) == 0 && m.Reasoning == "" {
		return m, fail(MsgEmptyAssistant, join(path, "content"))
	}
	return m, nil
}

func (c *Content) hasText() bool {
	if c == nil {
		return false
	}
	if c.Text != nil {
		return *c.Text != ""
	}
	for _, p := range c.Parts {
		if p != "" {
			return true
		}
	}
	return false
}

// parseContent: null or absent is nil; a string; or a non-empty array of
// text parts. Any other part type is refused_media, checked before the
// part's other keys so an image part names its type, not its image_url.
func parseContent(raw json.RawMessage, path string) (*Content, *FieldError) {
	if absent(raw) {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return &Content{Text: &s}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return nil, fail(MsgInvalidValue, path)
	}
	c := &Content{Parts: make([]string, 0, len(items))}
	for j, item := range items {
		pp := path + "[" + strconv.Itoa(j) + "]"
		o, fe := object(item, pp)
		if fe != nil {
			return nil, fe
		}
		if fe := kind(o, pp, "text", MsgRefusedMedia); fe != nil {
			return nil, fe
		}
		if fe := onlyKeys(o, pp, "type", "text"); fe != nil {
			return nil, fe
		}
		if absent(o["text"]) {
			return nil, fail(MsgRequired, join(pp, "text"))
		}
		text, fe := str(o["text"], join(pp, "text"))
		if fe != nil {
			return nil, fe
		}
		c.Parts = append(c.Parts, text)
	}
	return c, nil
}

func parseToolCalls(raw json.RawMessage, path string) ([]ToolCall, *FieldError) {
	if absent(raw) {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fail(MsgInvalidValue, path)
	}
	out := make([]ToolCall, 0, len(items))
	for j, item := range items {
		pp := path + "[" + strconv.Itoa(j) + "]"
		o, fe := object(item, pp)
		if fe != nil {
			return nil, fe
		}
		if fe := kind(o, pp, "function", MsgRefusedToolKind); fe != nil {
			return nil, fe
		}
		if fe := onlyKeys(o, pp, "id", "type", "function"); fe != nil {
			return nil, fe
		}
		var tc ToolCall
		if tc.ID, fe = requiredNonEmpty(o["id"], join(pp, "id")); fe != nil {
			return nil, fe
		}
		fp := join(pp, "function")
		if absent(o["function"]) {
			return nil, fail(MsgRequired, fp)
		}
		fo, fe := object(o["function"], fp)
		if fe != nil {
			return nil, fe
		}
		if fe := onlyKeys(fo, fp, "name", "arguments"); fe != nil {
			return nil, fe
		}
		if tc.Name, fe = requiredNonEmpty(fo["name"], join(fp, "name")); fe != nil {
			return nil, fe
		}
		if absent(fo["arguments"]) {
			return nil, fail(MsgRequired, join(fp, "arguments"))
		}
		if tc.Arguments, fe = str(fo["arguments"], join(fp, "arguments")); fe != nil {
			return nil, fe
		}
		out = append(out, tc)
	}
	return out, nil
}
