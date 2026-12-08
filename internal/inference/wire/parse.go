// Package wire is the inference gateway's client-facing format: the strict
// spec §2.2 request parser, the §2.3 error envelope and its approved
// messages, and (Task 7) the upstream bodies and response rewriting.
//
// The parse decodes each object level as map[string]json.RawMessage and
// checks every key against §2.2's three groups (forwarded, accepted and
// dropped, refused). The upstream body is always re-encoded from Request,
// never forwarded raw, so neither an unknown key nor a duplicate one can
// smuggle a value to the vendor. Every refusal is a *FieldError naming the
// field's path; none repeats a value the caller sent.
package wire

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"unicode/utf8"
)

// Request is a chat-completions request that passed the strict parse.
type Request struct {
	Model    string
	Messages []Message

	// MaxTokens is the client's cap, and MaxTokensParam the field it came
	// in: "max_completion_tokens", "max_tokens" (the deprecated spelling)
	// or "" when absent. Both present and equal reads as the first.
	MaxTokens      *int64
	MaxTokensParam string

	Temperature, TopP, PresencePenalty, FrequencyPenalty *float64
	Seed                                                 *int64
	Stop                                                 json.RawMessage // re-encoded string or array of strings; nil when absent

	Stream bool
	// ClientUsage is stream_options.include_usage as the client sent it.
	// Upstream always asks for usage (§8.4); this says whether the client
	// sees it.
	ClientUsage bool

	// ResponseFormat and ToolChoice are re-encoded from their checked
	// fields, never the client's bytes; nil when absent.
	ResponseFormat, ToolChoice json.RawMessage
	Tools                      []Tool
	ParallelToolCalls          *bool

	ReasoningEffort, PromptCacheKey, PromptCacheRetention string

	BodyBytes int
}

// Tool is one function tool. Parameters is the client's JSON Schema object,
// compacted but in its own key order (structured output follows it).
type Tool struct {
	Name, Description string
	Parameters        json.RawMessage
	Strict            *bool
}

// FieldError is a 400 invalid_request_error from Parse. Param is the
// field's path ("" when the body is not one JSON object); Message is its
// approved text. Neither ever holds a value from the body.
type FieldError struct{ Param, Message string }

func (e *FieldError) Error() string { return e.Message }

// Refusal is the error envelope for e.
func (e *FieldError) Refusal() Error {
	return Error{Status: StatusOf[badRequest], Code: badRequest, Message: e.Message, Param: e.Param}
}

func fail(m Msg, param string, fills ...string) *FieldError {
	e := m.Err(param, fills...)
	return &FieldError{Param: e.Param, Message: e.Message}
}

// The top-level groups of §2.2. A key in none of them is unknown_field.
var (
	forwardedKeys = set("model", "messages", "max_completion_tokens", "max_tokens",
		"temperature", "top_p", "stop", "seed", "presence_penalty", "frequency_penalty",
		"stream", "stream_options", "response_format", "tools", "tool_choice",
		"parallel_tool_calls", "reasoning_effort", "prompt_cache_key")
	// droppedKeys are accepted and never carried; n and store are checked
	// by value, prompt_cache_retention is carried for the vendor caps.
	droppedKeys = set("metadata", "user", "store", "n", "prompt_cache_retention")
	refusedKeys = map[string]Msg{
		"logprobs": MsgRefusedLogprobs, "top_logprobs": MsgRefusedLogprobs,
		"functions": MsgRefusedToolKind, "function_call": MsgRefusedToolKind,
		// The vendor extras Pi sends only under non-default thinkingFormat.
		"thinking": MsgRefusedVendorExtra, "enable_thinking": MsgRefusedVendorExtra,
		"chat_template_kwargs": MsgRefusedVendorExtra, "chat_template_args": MsgRefusedVendorExtra,
		"reasoning": MsgRefusedVendorExtra, "thinking_budget": MsgRefusedVendorExtra,
		"provider": MsgRefusedVendorExtra, "providerOptions": MsgRefusedVendorExtra,
		"tool_stream": MsgRefusedVendorExtra, "priority": MsgRefusedVendorExtra,
		"modalities": MsgRefusedFeature, "audio": MsgRefusedFeature, "prediction": MsgRefusedFeature,
		"service_tier": MsgRefusedFeature, "web_search_options": MsgRefusedFeature,
	}
)

// Parse checks body against §2.2. Every error is a *FieldError (errors.As).
// Keys are checked in sorted order, so a body with several faults always
// names the same one.
func Parse(body []byte) (*Request, error) {
	r, fe := parse(body)
	if fe != nil {
		return nil, fe
	}
	return r, nil
}

func parse(body []byte) (*Request, *FieldError) {
	var top obj
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return nil, fail(MsgNotJSON, "")
	}
	for _, k := range sortedKeys(top) {
		if m, ok := refusedKeys[k]; ok {
			return nil, fail(m, k)
		}
		if !forwardedKeys[k] && !droppedKeys[k] {
			return nil, fail(MsgUnknownField, echoName(k))
		}
	}
	r := &Request{BodyBytes: len(body)}
	var fe *FieldError
	if fe = acceptDropped(top); fe != nil {
		return nil, fe
	}
	if absent(top["model"]) {
		return nil, fail(MsgRequired, "model")
	}
	if r.Model, fe = nonEmpty(top["model"], "model"); fe != nil {
		return nil, fe
	}
	if r.Messages, fe = parseMessages(top["messages"]); fe != nil {
		return nil, fe
	}
	if fe = parseMaxTokens(r, top); fe != nil {
		return nil, fe
	}
	if fe = parseSampling(r, top); fe != nil {
		return nil, fe
	}
	if fe = parseStream(r, top); fe != nil {
		return nil, fe
	}
	if r.ResponseFormat, fe = parseResponseFormat(top["response_format"]); fe != nil {
		return nil, fe
	}
	if r.Tools, fe = parseTools(top["tools"]); fe != nil {
		return nil, fe
	}
	if r.ToolChoice, fe = parseToolChoice(top["tool_choice"]); fe != nil {
		return nil, fe
	}
	if r.ParallelToolCalls, fe = optBool(top["parallel_tool_calls"], "parallel_tool_calls"); fe != nil {
		return nil, fe
	}
	for _, f := range []struct {
		dst *string
		key string
	}{{&r.ReasoningEffort, "reasoning_effort"}, {&r.PromptCacheKey, "prompt_cache_key"}, {&r.PromptCacheRetention, "prompt_cache_retention"}} {
		if *f.dst, fe = optStr(top[f.key], f.key); fe != nil {
			return nil, fe
		}
	}
	return r, nil
}

// acceptDropped checks the accepted-and-dropped fields' values: n must be
// 1, store false, metadata an object and user a string. None is carried.
func acceptDropped(top obj) *FieldError {
	if !absent(top["n"]) {
		var n int64
		if err := json.Unmarshal(top["n"], &n); err != nil {
			return fail(MsgInvalidValue, "n")
		}
		if n != 1 {
			return fail(MsgRefusedN, "n")
		}
	}
	store, fe := optBool(top["store"], "store")
	if fe != nil {
		return fe
	}
	if store != nil && *store {
		return fail(MsgRefusedStore, "store")
	}
	if !absent(top["metadata"]) {
		if _, fe := object(top["metadata"], "metadata"); fe != nil {
			return fe
		}
	}
	_, fe = optStr(top["user"], "user")
	return fe
}

// parseMaxTokens: max_tokens is the deprecated spelling of
// max_completion_tokens; both present and different is 400 max_tokens.
func parseMaxTokens(r *Request, top obj) *FieldError {
	mct, fe := positiveInt(top["max_completion_tokens"], "max_completion_tokens")
	if fe != nil {
		return fe
	}
	mt, fe := positiveInt(top["max_tokens"], "max_tokens")
	if fe != nil {
		return fe
	}
	switch {
	case mct != nil && mt != nil && *mct != *mt:
		return fail(MsgMaxTokensConflict, "max_tokens", "max_tokens", "max_completion_tokens")
	case mct != nil:
		r.MaxTokens, r.MaxTokensParam = mct, "max_completion_tokens"
	case mt != nil:
		r.MaxTokens, r.MaxTokensParam = mt, "max_tokens"
	}
	return nil
}

func parseSampling(r *Request, top obj) *FieldError {
	var fe *FieldError
	for _, f := range []struct {
		dst **float64
		key string
	}{{&r.Temperature, "temperature"}, {&r.TopP, "top_p"}, {&r.PresencePenalty, "presence_penalty"}, {&r.FrequencyPenalty, "frequency_penalty"}} {
		if *f.dst, fe = optFloat(top[f.key], f.key); fe != nil {
			return fe
		}
	}
	if r.Seed, fe = optInt(top["seed"], "seed"); fe != nil {
		return fe
	}
	r.Stop, fe = parseStop(top["stop"])
	return fe
}

// parseStop: a string or an array of strings, re-encoded. An empty array
// is the same as absent.
func parseStop(raw json.RawMessage) (json.RawMessage, *FieldError) {
	if absent(raw) {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return mustMarshal(s), nil
	}
	// Element by element: a null element would decode as "" and change
	// where the completion stops.
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fail(MsgInvalidValue, "stop")
	}
	if len(items) == 0 {
		return nil, nil
	}
	list := make([]string, 0, len(items))
	for _, item := range items {
		s, fe := str(item, "stop")
		if fe != nil {
			return nil, fe
		}
		list = append(list, s)
	}
	return mustMarshal(list), nil
}

func parseStream(r *Request, top obj) *FieldError {
	stream, fe := optBool(top["stream"], "stream")
	if fe != nil {
		return fe
	}
	r.Stream = stream != nil && *stream
	if absent(top["stream_options"]) {
		return nil
	}
	o, fe := object(top["stream_options"], "stream_options")
	if fe != nil {
		return fe
	}
	if fe := onlyKeys(o, "stream_options", "include_usage"); fe != nil {
		return fe
	}
	usage, fe := optBool(o["include_usage"], "stream_options.include_usage")
	if fe != nil {
		return fe
	}
	r.ClientUsage = usage != nil && *usage
	return nil
}

type jsonSchemaOut struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

type responseFormatOut struct {
	Type       string         `json:"type"`
	JSONSchema *jsonSchemaOut `json:"json_schema,omitempty"`
}

// parseResponseFormat: text, json_object, or json_schema with its schema.
func parseResponseFormat(raw json.RawMessage) (json.RawMessage, *FieldError) {
	const path = "response_format"
	if absent(raw) {
		return nil, nil
	}
	o, fe := object(raw, path)
	if fe != nil {
		return nil, fe
	}
	if absent(o["type"]) {
		return nil, fail(MsgRequired, join(path, "type"))
	}
	typ, fe := str(o["type"], join(path, "type"))
	if fe != nil {
		return nil, fe
	}
	out := responseFormatOut{Type: typ}
	switch typ {
	case "text", "json_object":
		if fe := onlyKeys(o, path, "type"); fe != nil {
			return nil, fe
		}
	case "json_schema":
		if fe := onlyKeys(o, path, "type", "json_schema"); fe != nil {
			return nil, fe
		}
		sp := join(path, "json_schema")
		if absent(o["json_schema"]) {
			return nil, fail(MsgRequired, sp)
		}
		so, fe := object(o["json_schema"], sp)
		if fe != nil {
			return nil, fe
		}
		if fe := onlyKeys(so, sp, "name", "description", "schema", "strict"); fe != nil {
			return nil, fe
		}
		js := &jsonSchemaOut{}
		if js.Name, fe = requiredNonEmpty(so["name"], join(sp, "name")); fe != nil {
			return nil, fe
		}
		if js.Description, fe = optStr(so["description"], join(sp, "description")); fe != nil {
			return nil, fe
		}
		if js.Schema, fe = optObjectRaw(so["schema"], join(sp, "schema")); fe != nil {
			return nil, fe
		}
		if js.Strict, fe = optBool(so["strict"], join(sp, "strict")); fe != nil {
			return nil, fe
		}
		out.JSONSchema = js
	default:
		return nil, fail(MsgInvalidValue, join(path, "type"))
	}
	return mustMarshal(out), nil
}

// parseTools: function tools only. The type is checked before the other
// keys, so a custom tool names tools[i].type, not its custom member.
// An empty array is accepted (Pi sends tools: [] when the history has
// tool calls and no tools are on).
func parseTools(raw json.RawMessage) ([]Tool, *FieldError) {
	if absent(raw) {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fail(MsgInvalidValue, "tools")
	}
	out := make([]Tool, 0, len(items))
	for i, item := range items {
		path := "tools[" + strconv.Itoa(i) + "]"
		o, fe := object(item, path)
		if fe != nil {
			return nil, fe
		}
		if fe := kind(o, path, "function", MsgRefusedToolKind); fe != nil {
			return nil, fe
		}
		if fe := onlyKeys(o, path, "type", "function"); fe != nil {
			return nil, fe
		}
		fp := join(path, "function")
		if absent(o["function"]) {
			return nil, fail(MsgRequired, fp)
		}
		fo, fe := object(o["function"], fp)
		if fe != nil {
			return nil, fe
		}
		if fe := onlyKeys(fo, fp, "name", "description", "parameters", "strict"); fe != nil {
			return nil, fe
		}
		var t Tool
		if t.Name, fe = requiredNonEmpty(fo["name"], join(fp, "name")); fe != nil {
			return nil, fe
		}
		if t.Description, fe = optStr(fo["description"], join(fp, "description")); fe != nil {
			return nil, fe
		}
		if t.Parameters, fe = optObjectRaw(fo["parameters"], join(fp, "parameters")); fe != nil {
			return nil, fe
		}
		if t.Strict, fe = optBool(fo["strict"], join(fp, "strict")); fe != nil {
			return nil, fe
		}
		out = append(out, t)
	}
	return out, nil
}

type toolChoiceOut struct {
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

// parseToolChoice: "none", "auto", "required", or one named function.
func parseToolChoice(raw json.RawMessage) (json.RawMessage, *FieldError) {
	const path = "tool_choice"
	if absent(raw) {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch s {
		case "none", "auto", "required":
			return mustMarshal(s), nil
		}
		return nil, fail(MsgInvalidValue, path)
	}
	o, fe := object(raw, path)
	if fe != nil {
		return nil, fe
	}
	if absent(o["type"]) {
		return nil, fail(MsgRequired, join(path, "type"))
	}
	typ, fe := str(o["type"], join(path, "type"))
	if fe != nil {
		return nil, fe
	}
	if typ != "function" {
		return nil, fail(MsgInvalidValue, join(path, "type"))
	}
	if fe := onlyKeys(o, path, "type", "function"); fe != nil {
		return nil, fe
	}
	fp := join(path, "function")
	if absent(o["function"]) {
		return nil, fail(MsgRequired, fp)
	}
	fo, fe := object(o["function"], fp)
	if fe != nil {
		return nil, fe
	}
	if fe := onlyKeys(fo, fp, "name"); fe != nil {
		return nil, fe
	}
	out := toolChoiceOut{Type: typ}
	if out.Function.Name, fe = requiredNonEmpty(fo["name"], join(fp, "name")); fe != nil {
		return nil, fe
	}
	return mustMarshal(out), nil
}

// obj is one JSON object level, its members still undecoded.
type obj = map[string]json.RawMessage

func set(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

func sortedKeys(o obj) []string {
	ks := make([]string, 0, len(o))
	for k := range o {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func join(path, key string) string { return path + "." + key }

// maxEchoedName caps a client-chosen key echoed in param and the message,
// so a client cannot reflect an arbitrarily long key back (controller
// ruling, Task 6 fix round 1).
const maxEchoedName = 64

// echoName is a client key as it may appear in a path: at most
// maxEchoedName bytes, cut on a rune boundary. A path holds at most one
// client key, its last segment: the parse never descends into an unknown
// key.
func echoName(k string) string {
	if len(k) <= maxEchoedName {
		return k
	}
	i := maxEchoedName
	for i > 0 && !utf8.RuneStart(k[i]) {
		i--
	}
	return k[:i]
}

// EchoName is echoName for the gateway's other bodies (the grant
// endpoints), so every echoed client key has the same cap.
func EchoName(k string) string { return echoName(k) }

// ForwardedField reports whether k is a top-level request field the
// gateway forwards: the only param a vendor's 400 may name back to the
// client (plan reading 3).
func ForwardedField(k string) bool { return forwardedKeys[k] }

// absent: the member is missing or JSON null.
func absent(raw json.RawMessage) bool {
	return raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// object decodes one JSON object (not null); anything else is invalid_value.
func object(raw json.RawMessage, path string) (obj, *FieldError) {
	var o obj
	if err := json.Unmarshal(raw, &o); err != nil || o == nil {
		return nil, fail(MsgInvalidValue, path)
	}
	return o, nil
}

func onlyKeys(o obj, path string, keys ...string) *FieldError {
	allowed := set(keys...)
	for _, k := range sortedKeys(o) {
		if !allowed[k] {
			return fail(MsgUnknownField, join(path, echoName(k)))
		}
	}
	return nil
}

// kind checks o's "type" discriminator: missing is required, not a string
// is invalid_value, and any other string is refused with m.
func kind(o obj, path, want string, m Msg) *FieldError {
	tp := join(path, "type")
	if absent(o["type"]) {
		return fail(MsgRequired, tp)
	}
	typ, fe := str(o["type"], tp)
	if fe != nil {
		return fe
	}
	if typ != want {
		return fail(m, tp)
	}
	return nil
}

// str takes a JSON string only. null is refused here, because Go decodes
// null into a string as "" without error; callers that allow null check
// absent first.
func str(raw json.RawMessage, path string) (string, *FieldError) {
	var s string
	if absent(raw) {
		return "", fail(MsgInvalidValue, path)
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fail(MsgInvalidValue, path)
	}
	return s, nil
}

func optStr(raw json.RawMessage, path string) (string, *FieldError) {
	if absent(raw) {
		return "", nil
	}
	return str(raw, path)
}

func nonEmpty(raw json.RawMessage, path string) (string, *FieldError) {
	s, fe := str(raw, path)
	if fe == nil && s == "" {
		fe = fail(MsgInvalidValue, path)
	}
	return s, fe
}

func requiredNonEmpty(raw json.RawMessage, path string) (string, *FieldError) {
	if absent(raw) {
		return "", fail(MsgRequired, path)
	}
	return nonEmpty(raw, path)
}

func optBool(raw json.RawMessage, path string) (*bool, *FieldError) {
	if absent(raw) {
		return nil, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fail(MsgInvalidValue, path)
	}
	return &b, nil
}

func optFloat(raw json.RawMessage, path string) (*float64, *FieldError) {
	if absent(raw) {
		return nil, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fail(MsgInvalidValue, path)
	}
	return &f, nil
}

// optInt takes a JSON integer only: 1.5, 1e3 and out-of-range numbers fail.
func optInt(raw json.RawMessage, path string) (*int64, *FieldError) {
	if absent(raw) {
		return nil, nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, fail(MsgInvalidValue, path)
	}
	return &n, nil
}

func positiveInt(raw json.RawMessage, path string) (*int64, *FieldError) {
	n, fe := optInt(raw, path)
	if fe == nil && n != nil && *n < 1 {
		return nil, fail(MsgInvalidValue, path)
	}
	return n, fe
}

// optObjectRaw: a JSON object kept as the client wrote it (compacted), for
// a schema whose key order matters; null or absent is nil.
func optObjectRaw(raw json.RawMessage, path string) (json.RawMessage, *FieldError) {
	if absent(raw) {
		return nil, nil
	}
	if _, fe := object(raw, path); fe != nil {
		return nil, fe
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, fail(MsgInvalidValue, path)
	}
	return buf.Bytes(), nil
}

// mustMarshal encodes a value built here from checked strings and bools,
// which cannot fail.
func mustMarshal(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic("wire: marshal of a checked value: " + err.Error())
	}
	return b
}
