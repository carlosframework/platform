package wire

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

const piDir = "../testdata/pi"

func mustParse(t *testing.T, body string) *Request {
	t.Helper()
	r, err := Parse([]byte(body))
	if err != nil {
		t.Fatalf("Parse(%s): %v", body, err)
	}
	return r
}

func parseErr(t *testing.T, body string) *FieldError {
	t.Helper()
	r, err := Parse([]byte(body))
	if err == nil {
		t.Fatalf("Parse(%s) = %+v, want an error", body, r)
	}
	var fe *FieldError
	if !errors.As(err, &fe) {
		t.Fatalf("Parse(%s): %v is not a *FieldError", body, err)
	}
	return fe
}

// wantRefusal asserts the error names param with m's approved message.
func wantRefusal(t *testing.T, body, param string, m Msg) {
	t.Helper()
	fe := parseErr(t, body)
	if fe.Param != param {
		t.Errorf("Parse(%s): param %q, want %q", body, fe.Param, param)
	}
	if want := m.Err(param).Message; fe.Message != want {
		t.Errorf("Parse(%s): message %q, want %q (%s)", body, fe.Message, want, m.Key)
	}
}

// body is a minimal valid request with extra top-level members.
func body(extra string) string {
	return `{"model":"fast","messages":[{"role":"user","content":"hi"}]` + extra + `}`
}

func withMessages(msgs string) string {
	return `{"model":"fast","messages":[` + msgs + `]}`
}

func TestParseAcceptsForwardedFields(t *testing.T) {
	b := body(`,"max_completion_tokens":100,"temperature":0.5,"top_p":0.9,
		"stop":["x","y"],"seed":7,"presence_penalty":0.1,"frequency_penalty":-0.2,
		"stream":true,"stream_options":{"include_usage":true},
		"response_format":{"type":"json_schema","json_schema":{"name":"s","strict":true,"schema":{"type":"object","properties":{"b":{},"a":{}}}}},
		"tools":[{"type":"function","function":{"name":"f","description":"d","parameters":{"type":"object"},"strict":true}}],
		"tool_choice":{"type":"function","function":{"name":"f"}},"parallel_tool_calls":false,
		"reasoning_effort":"high","prompt_cache_key":"k","prompt_cache_retention":"24h"`)
	r := mustParse(t, b)
	if r.Model != "fast" || len(r.Messages) != 1 || r.Messages[0].Role != "user" ||
		r.Messages[0].Content == nil || r.Messages[0].Content.Text == nil || *r.Messages[0].Content.Text != "hi" {
		t.Errorf("model/messages: %+v", r)
	}
	if r.MaxTokens == nil || *r.MaxTokens != 100 || r.MaxTokensParam != "max_completion_tokens" {
		t.Errorf("max tokens %v %q", r.MaxTokens, r.MaxTokensParam)
	}
	if r.Temperature == nil || *r.Temperature != 0.5 || r.TopP == nil || *r.TopP != 0.9 ||
		r.PresencePenalty == nil || *r.PresencePenalty != 0.1 || r.FrequencyPenalty == nil || *r.FrequencyPenalty != -0.2 {
		t.Errorf("sampling fields %+v", r)
	}
	if r.Seed == nil || *r.Seed != 7 {
		t.Errorf("seed %v", r.Seed)
	}
	if string(r.Stop) != `["x","y"]` {
		t.Errorf("stop %s", r.Stop)
	}
	if !r.Stream || !r.ClientUsage {
		t.Errorf("stream %v, client usage %v", r.Stream, r.ClientUsage)
	}
	// The schema keeps its key order: structured output follows it.
	if string(r.ResponseFormat) != `{"type":"json_schema","json_schema":{"name":"s","schema":{"type":"object","properties":{"b":{},"a":{}}},"strict":true}}` {
		t.Errorf("response_format %s", r.ResponseFormat)
	}
	if len(r.Tools) != 1 || r.Tools[0].Name != "f" || r.Tools[0].Description != "d" ||
		string(r.Tools[0].Parameters) != `{"type":"object"}` || r.Tools[0].Strict == nil || !*r.Tools[0].Strict {
		t.Errorf("tools %+v", r.Tools)
	}
	if string(r.ToolChoice) != `{"type":"function","function":{"name":"f"}}` {
		t.Errorf("tool_choice %s", r.ToolChoice)
	}
	if r.ParallelToolCalls == nil || *r.ParallelToolCalls {
		t.Errorf("parallel_tool_calls %v", r.ParallelToolCalls)
	}
	if r.ReasoningEffort != "high" || r.PromptCacheKey != "k" || r.PromptCacheRetention != "24h" {
		t.Errorf("reasoning/cache %+v", r)
	}
	if r.BodyBytes != len(b) {
		t.Errorf("BodyBytes %d, want %d", r.BodyBytes, len(b))
	}

	// The other accepted forms.
	r = mustParse(t, body(`,"stop":"x","tool_choice":"required","response_format":{"type":"text"},"stream":false`))
	if string(r.Stop) != `"x"` || string(r.ToolChoice) != `"required"` || string(r.ResponseFormat) != `{"type":"text"}` || r.Stream || r.ClientUsage {
		t.Errorf("string forms %+v", r)
	}
	// Pi sends tools: [] when the history has tool calls and no tools are on.
	if r := mustParse(t, body(`,"tools":[]`)); len(r.Tools) != 0 {
		t.Errorf("empty tools %+v", r.Tools)
	}
	// null is the same as absent for an optional field.
	r = mustParse(t, body(`,"temperature":null,"stop":null,"tools":null,"stream_options":null`))
	if r.Temperature != nil || r.Stop != nil || r.Tools != nil || r.ClientUsage {
		t.Errorf("nulls %+v", r)
	}
}

// TestParseDropsAccepted: the accepted-and-dropped fields parse, and none
// of their values is carried anywhere in the Request.
func TestParseDropsAccepted(t *testing.T) {
	r := mustParse(t, body(`,"metadata":{"k":"CANARY-meta"},"user":"CANARY-user","store":false,"n":1,"prompt_cache_retention":"24h"`))
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"CANARY-meta", "CANARY-user", `"n"`, `"store"`, "metadata"} {
		if strings.Contains(string(out), c) {
			t.Errorf("Request carries %s: %s", c, out)
		}
	}
	if r.PromptCacheRetention != "24h" {
		t.Errorf("prompt_cache_retention %q: parsed for the vendor caps to decide", r.PromptCacheRetention)
	}
	mustParse(t, body(`,"metadata":null,"user":null,"store":null,"n":null`))
}

func TestParseRefusesUnknownField(t *testing.T) {
	cases := []struct{ body, param string }{
		{body(`,"foo":1`), "foo"},
		{withMessages(`{"role":"user","content":"hi","foo":1}`), "messages[0].foo"},
		{withMessages(`{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"assistant","content":"c","reasoning_details":[]}`), "messages[2].reasoning_details"},
		{withMessages(`{"role":"user","content":[{"type":"text","text":"hi","cache_control":{}}]}`), "messages[0].content[0].cache_control"},
		{body(`,"tools":[{"type":"function","function":{"name":"f","foo":1}}]`), "tools[0].function.foo"},
		{body(`,"tools":[{"type":"function","function":{"name":"f"},"foo":1}]`), "tools[0].foo"},
		{body(`,"stream":true,"stream_options":{"include_usage":true,"foo":1}`), "stream_options.foo"},
		{body(`,"response_format":{"type":"text","foo":1}`), "response_format.foo"},
		{body(`,"response_format":{"type":"json_schema","json_schema":{"name":"s","foo":1}}`), "response_format.json_schema.foo"},
		{body(`,"tool_choice":{"type":"function","function":{"name":"f","foo":1}}`), "tool_choice.function.foo"},
		{withMessages(`{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"},"foo":1}]}`), "messages[0].tool_calls[0].foo"},
		{withMessages(`{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}","foo":1}}]}`), "messages[0].tool_calls[0].function.foo"},
	}
	for _, c := range cases {
		wantRefusal(t, c.body, c.param, MsgUnknownField)
	}
}

// TestParseRefusedGroups: each §2.2 refused field gets its group's message.
func TestParseRefusedGroups(t *testing.T) {
	cases := []struct {
		extra, param string
		m            Msg
	}{
		{`,"n":2`, "n", MsgRefusedN},
		{`,"n":0`, "n", MsgRefusedN},
		{`,"logprobs":false`, "logprobs", MsgRefusedLogprobs},
		{`,"top_logprobs":2`, "top_logprobs", MsgRefusedLogprobs},
		{`,"functions":[]`, "functions", MsgRefusedToolKind},
		{`,"function_call":"none"`, "function_call", MsgRefusedToolKind},
		{`,"tools":[{"type":"custom","custom":{"name":"g"}}]`, "tools[0].type", MsgRefusedToolKind},
		{`,"thinking":{"type":"enabled"}`, "thinking", MsgRefusedVendorExtra},
		{`,"reasoning":"high"`, "reasoning", MsgRefusedVendorExtra},
		{`,"providerOptions":{}`, "providerOptions", MsgRefusedVendorExtra},
		{`,"service_tier":"auto"`, "service_tier", MsgRefusedFeature},
		{`,"store":true`, "store", MsgRefusedStore},
	}
	for _, c := range cases {
		wantRefusal(t, body(c.extra), c.param, c.m)
	}
	wantRefusal(t, withMessages(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}`), "messages[0].content[0].type", MsgRefusedMedia)
	wantRefusal(t, withMessages(`{"role":"tool","tool_call_id":"c","content":[{"type":"file","file":{}}]}`), "messages[0].content[0].type", MsgRefusedMedia)
	wantRefusal(t, withMessages(`{"role":"assistant","tool_calls":[{"id":"c","type":"custom","custom":{"name":"g","input":"x"}}]}`), "messages[0].tool_calls[0].type", MsgRefusedToolKind)
}

func TestParseMessages(t *testing.T) {
	ok := []struct{ name, msgs string }{
		{"every role", `{"role":"system","content":"s"},{"role":"developer","content":"d"},{"role":"user","content":"u"},
			{"role":"assistant","content":"a"},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"c","content":"r","name":"f"}`},
		{"text parts", `{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`},
		{"assistant text parts", `{"role":"assistant","content":[{"type":"text","text":"a"}]}`},
		{"tool text parts", `{"role":"tool","tool_call_id":"c","content":[{"type":"text","text":"r"}]}`},
		{"empty user string", `{"role":"user","content":""}`},
	}
	for _, c := range ok {
		mustParse(t, withMessages(c.msgs))
	}

	call := `"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]`
	for _, content := range []string{`"content":null,`, `"content":"",`, ``} {
		r := mustParse(t, withMessages(`{"role":"assistant",`+content+call+`}`))
		m := r.Messages[0]
		if len(m.ToolCalls) != 1 || m.ToolCalls[0] != (ToolCall{ID: "c", Name: "f", Arguments: "{}"}) {
			t.Errorf("%s: tool calls %+v", content, m.ToolCalls)
		}
		if content != `"content":"",` && m.Content != nil {
			t.Errorf("%s: Content %+v, want nil", content, m.Content)
		}
		for _, field := range []string{"reasoning_content", "reasoning", "reasoning_text"} {
			r := mustParse(t, withMessages(`{"role":"assistant",`+content+`"`+field+`":"why"}`))
			if m := r.Messages[0]; m.ReasoningField != field || m.Reasoning != "why" {
				t.Errorf("%s %s: %+v", content, field, m)
			}
		}
		empty := `{"role":"assistant"}`
		if content != "" {
			empty = `{"role":"assistant",` + strings.TrimSuffix(content, ",") + `}`
		}
		wantRefusal(t, withMessages(empty), "messages[0].content", MsgEmptyAssistant)
	}
	r := mustParse(t, withMessages(`{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`))
	if c := r.Messages[0].Content; c == nil || c.Text != nil || strings.Join(c.Parts, "|") != "a|b" {
		t.Errorf("parts %+v", c)
	}

	bad := []struct {
		name, msgs, param string
		m                 Msg
	}{
		{"empty assistant at 1", `{"role":"user","content":"u"},{"role":"assistant","content":""}`, "messages[1].content", MsgEmptyAssistant},
		{"empty tool_calls", `{"role":"assistant","tool_calls":[]}`, "messages[0].content", MsgEmptyAssistant},
		{"two reasoning", `{"role":"assistant","content":"a","reasoning_content":"x","reasoning_text":"y"}`, "messages[0].reasoning_text", MsgTwoReasoningFields},
		{"two reasoning b", `{"role":"assistant","content":"a","reasoning":"x","reasoning_content":"y"}`, "messages[0].reasoning", MsgTwoReasoningFields},
		{"tool without id", `{"role":"tool","content":"r"}`, "messages[0].tool_call_id", MsgRequired},
		{"tool without content", `{"role":"tool","tool_call_id":"c"}`, "messages[0].content", MsgRequired},
		{"name on user", `{"role":"user","content":"u","name":"n"}`, "messages[0].name", MsgInvalidValue},
		{"name on assistant", `{"role":"assistant","content":"a","name":"n"}`, "messages[0].name", MsgInvalidValue},
		{"tool_calls on user", `{"role":"user","content":"u",` + call + `}`, "messages[0].tool_calls", MsgInvalidValue},
		{"reasoning on user", `{"role":"user","content":"u","reasoning_content":"x"}`, "messages[0].reasoning_content", MsgInvalidValue},
		{"unknown role", `{"role":"function","content":"u"}`, "messages[0].role", MsgUnknownRole},
		{"no role", `{"content":"u"}`, "messages[0].role", MsgRequired},
		{"user null content", `{"role":"user","content":null}`, "messages[0].content", MsgRequired},
		{"user no content", `{"role":"system"}`, "messages[0].content", MsgRequired},
		{"content number", `{"role":"user","content":5}`, "messages[0].content", MsgInvalidValue},
		{"empty parts", `{"role":"user","content":[]}`, "messages[0].content", MsgInvalidValue},
		{"part without type", `{"role":"user","content":[{"text":"a"}]}`, "messages[0].content[0].type", MsgRequired},
		{"text part without text", `{"role":"user","content":[{"type":"text"}]}`, "messages[0].content[0].text", MsgRequired},
		{"message not object", `"hi"`, "messages[0]", MsgInvalidValue},
		{"tool call without id", `{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"f","arguments":"{}"}}]}`, "messages[0].tool_calls[0].id", MsgRequired},
		{"tool call args object", `{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":{}}}]}`, "messages[0].tool_calls[0].function.arguments", MsgInvalidValue},
		{"reasoning number", `{"role":"assistant","reasoning":5}`, "messages[0].reasoning", MsgInvalidValue},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) { wantRefusal(t, withMessages(c.msgs), c.param, c.m) })
	}
	wantRefusal(t, `{"model":"fast","messages":[]}`, "messages", MsgInvalidValue)
	wantRefusal(t, `{"model":"fast"}`, "messages", MsgRequired)
	wantRefusal(t, `{"messages":[{"role":"user","content":"u"}]}`, "model", MsgRequired)
	wantRefusal(t, `{"model":"","messages":[{"role":"user","content":"u"}]}`, "model", MsgInvalidValue)
}

func TestParseMaxTokensSpellings(t *testing.T) {
	cases := []struct {
		extra, param string
		want         int64
	}{
		{`,"max_completion_tokens":10`, "max_completion_tokens", 10},
		{`,"max_tokens":20`, "max_tokens", 20},
		{`,"max_tokens":30,"max_completion_tokens":30`, "max_completion_tokens", 30},
	}
	for _, c := range cases {
		r := mustParse(t, body(c.extra))
		if r.MaxTokens == nil || *r.MaxTokens != c.want || r.MaxTokensParam != c.param {
			t.Errorf("%s: %v %q", c.extra, r.MaxTokens, r.MaxTokensParam)
		}
	}
	if r := mustParse(t, body(``)); r.MaxTokens != nil || r.MaxTokensParam != "" {
		t.Errorf("absent: %v %q", r.MaxTokens, r.MaxTokensParam)
	}
	fe := parseErr(t, body(`,"max_tokens":10,"max_completion_tokens":20`))
	if want := MsgMaxTokensConflict.Err("max_tokens", "max_tokens", "max_completion_tokens"); fe.Param != "max_tokens" || fe.Message != want.Message {
		t.Errorf("conflict: %+v", fe)
	}
	for _, v := range []string{`0`, `-1`, `1.5`, `"10"`, `1e3`, `99999999999999999999`} {
		wantRefusal(t, body(`,"max_completion_tokens":`+v), "max_completion_tokens", MsgInvalidValue)
		wantRefusal(t, body(`,"max_tokens":`+v), "max_tokens", MsgInvalidValue)
	}
}

func TestParseFieldTypes(t *testing.T) {
	cases := []struct{ extra, param string }{
		{`,"temperature":"hot"`, "temperature"},
		{`,"top_p":true`, "top_p"},
		{`,"seed":1.5`, "seed"},
		{`,"stream":"yes"`, "stream"},
		{`,"stream_options":[]`, "stream_options"},
		{`,"stream_options":{"include_usage":1}`, "stream_options.include_usage"},
		{`,"stop":5`, "stop"},
		{`,"stop":["a",1]`, "stop"},
		{`,"stop":[null]`, "stop"},
		{`,"stop":["x",null]`, "stop"},
		{`,"tool_choice":"sometimes"`, "tool_choice"},
		{`,"tool_choice":{"type":"allowed_tools"}`, "tool_choice.type"},
		{`,"tool_choice":{"type":"function"}`, "tool_choice.function"},
		{`,"response_format":{"type":"xml"}`, "response_format.type"},
		{`,"response_format":{"type":"json_schema"}`, "response_format.json_schema"},
		{`,"tools":{}`, "tools"},
		{`,"tools":[{"type":"function","function":{"name":"f","parameters":[]}}]`, "tools[0].function.parameters"},
		{`,"tools":[{"type":"function","function":{"name":"f","strict":"no"}}]`, "tools[0].function.strict"},
		{`,"tools":[{"type":"function","function":{"name":""}}]`, "tools[0].function.name"},
		{`,"parallel_tool_calls":"yes"`, "parallel_tool_calls"},
		{`,"reasoning_effort":3`, "reasoning_effort"},
		{`,"prompt_cache_key":{}`, "prompt_cache_key"},
		{`,"metadata":"m"`, "metadata"},
		{`,"user":5`, "user"},
		{`,"store":"no"`, "store"},
		{`,"n":"2"`, "n"},
		{`,"model":5`, "model"},
	}
	for _, c := range cases {
		fe := parseErr(t, body(c.extra))
		if fe.Param != c.param {
			t.Errorf("%s: param %q, want %q", c.extra, fe.Param, c.param)
		}
	}
	wantRefusal(t, body(`,"tools":[{"function":{"name":"f"}}]`), "tools[0].type", MsgRequired)
	wantRefusal(t, body(`,"tools":[{"type":"function"}]`), "tools[0].function", MsgRequired)
}

func TestParseRefusesNonObject(t *testing.T) {
	for _, b := range []string{``, `[]`, `[{}]`, `{} {}`, `{"model":"fast","messages":[{"role":"user","content":"hi"}]} x`, `{"model":`, `null`, `"x"`, `1`, `{"a":1,}`} {
		fe := parseErr(t, b)
		if fe.Param != "" || fe.Message != MsgNotJSON.Text {
			t.Errorf("Parse(%q): %+v", b, fe)
		}
	}
}

// TestFieldErrorNeverEchoesValues: whatever is wrong with a value, the
// error names its path and never repeats it.
func TestFieldErrorNeverEchoesValues(t *testing.T) {
	const canary = "CANARY-7f3a"
	q := `"` + canary + `"`
	bodies := []string{
		body(`,"temperature":` + q),
		body(`,"model":{"x":` + q + `}`),
		body(`,"stop":{"x":` + q + `}`),
		body(`,"n":` + q),
		body(`,"store":` + q),
		body(`,"stream":` + q),
		body(`,"tool_choice":` + q),
		body(`,"response_format":{"type":` + q + `}`),
		body(`,"tools":[{"type":` + q + `}]`),
		body(`,"max_tokens":` + q),
		body(`,"max_tokens":1,"max_completion_tokens":2,"user":` + q),
		body(`,"reasoning_effort":[` + q + `]`),
		body(`,"metadata":` + q),
		withMessages(`{"role":` + q + `,"content":"x"}`),
		withMessages(`{"role":"user","content":{"x":` + q + `}}`),
		withMessages(`{"role":"user","content":[{"type":` + q + `}]}`),
		withMessages(`{"role":"user","content":[{"type":"text","text":5,"x":` + q + `}]}`),
		withMessages(`{"role":"user","content":"x","name":` + q + `}`),
		withMessages(`{"role":"assistant","content":"x","reasoning":` + q + `,"reasoning_text":` + q + `}`),
		withMessages(`{"role":"assistant","tool_calls":[{"id":` + q + `,"type":` + q + `}]}`),
		withMessages(`{"role":"tool","content":` + q + `}`),
		`{"model":` + q + `,"messages":` + q + `}`,
		`[` + q + `]`,
		`{"model":` + q + `,`,
	}
	for _, b := range bodies {
		fe := parseErr(t, b)
		if strings.Contains(fe.Message, canary) || strings.Contains(fe.Param, canary) || strings.Contains(fe.Error(), canary) {
			t.Errorf("Parse(%s) echoed the value: %+v", b, fe)
		}
	}
}

// TestEchoedFieldNameCapped: a client-chosen key is echoed in param and
// the message at most 64 bytes long, cut on a rune boundary.
func TestEchoedFieldNameCapped(t *testing.T) {
	long := strings.Repeat("a", 200)
	accented := strings.Repeat("\u00e9", 40)  // 80 bytes; byte 64 is a rune start
	odd := "b" + strings.Repeat("\u00e9", 40) // byte 64 falls inside a rune
	cases := []struct{ body, param string }{
		{body(`,"` + long + `":1`), long[:64]},
		{body(`,"` + accented + `":1`), strings.Repeat("\u00e9", 32)},
		{body(`,"` + odd + `":1`), "b" + strings.Repeat("\u00e9", 31)},
		{withMessages(`{"role":"user","content":"u","` + long + `":1}`), "messages[0]." + long[:64]},
		{body(`,"tools":[{"type":"function","function":{"name":"f","` + long + `":1}}]`), "tools[0].function." + long[:64]},
		{body(`,"short":1`), "short"},
	}
	for _, c := range cases {
		fe := parseErr(t, c.body)
		if fe.Param != c.param {
			t.Errorf("param %q, want %q", fe.Param, c.param)
		}
		if want := MsgUnknownField.Err(c.param).Message; fe.Message != want {
			t.Errorf("message %q, want %q", fe.Message, want)
		}
		if !utf8.ValidString(fe.Param) {
			t.Errorf("param %q is not valid UTF-8", fe.Param)
		}
	}
}

func TestFieldErrorRefusal(t *testing.T) {
	fe := parseErr(t, body(`,"foo":1`))
	e := fe.Refusal()
	if e.Status != 400 || e.Code != "invalid_request_error" || e.Param != "foo" || e.Message != fe.Message {
		t.Errorf("Refusal %+v", e)
	}
}

func piFixtures(t testing.TB, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestPiFixturesParse: every body §2.2 says Pi sends parses, and so does
// every body a pinned Pi really sent (recorded/, Task 15a). A recorded body
// that fails is a finding against §2.2: never edit the body.
func TestPiFixturesParse(t *testing.T) {
	sets := []struct {
		dir  string
		want []string
	}{
		{piDir, []string{"plain.json", "tools-request.json", "tools-result.json", "reasoning.json",
			"reasoning-echo-reasoning.json", "reasoning-echo-text.json", "reasoning-tool-null.json", "cache-key.json"}},
		{filepath.Join(piDir, "recorded"), []string{"plain.json", "tools-request.json", "tools-result.json",
			"reasoning.json", "reasoning-echo.json"}},
	}
	for _, set := range sets {
		t.Run(filepath.Base(set.dir), func(t *testing.T) {
			files := piFixtures(t, set.dir)
			have := map[string]bool{}
			for _, f := range files {
				have[filepath.Base(f)] = true
			}
			for _, name := range set.want {
				if !have[name] {
					t.Errorf("Pi fixture %s missing from %s", name, set.dir)
				}
			}
			for _, f := range files {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				r, err := Parse(b)
				if err != nil {
					t.Errorf("%s: %v", filepath.Base(f), err)
					continue
				}
				switch filepath.Base(f) {
				case "tools-result.json":
					if m := r.Messages[2]; m.Role != "assistant" || m.Content != nil || len(m.ToolCalls) != 1 {
						t.Errorf("tools-result: assistant turn %+v", m)
					}
				case "reasoning-echo-text.json":
					if m := r.Messages[2]; m.ReasoningField != "reasoning_text" || m.Reasoning == "" {
						t.Errorf("reasoning-echo-text: %+v", m)
					}
				case "reasoning-echo.json":
					if m := r.Messages[2]; m.Role != "assistant" || m.ReasoningField != "reasoning_content" || m.Reasoning == "" {
						t.Errorf("reasoning-echo: %+v", m)
					}
				}
			}
		})
	}
}

// TestPiRefusedFixtures: every refused body names the TSV's param, every
// file has a row and every row a file.
func TestPiRefusedFixtures(t *testing.T) {
	dir := filepath.Join(piDir, "refused")
	f, err := os.Open(filepath.Join(dir, "expect.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, param, ok := strings.Cut(sc.Text(), "\t")
		if !ok || name == "" || param == "" {
			t.Fatalf("expect.tsv row %q", sc.Text())
		}
		if _, dup := want[name]; dup {
			t.Fatalf("expect.tsv lists %s twice", name)
		}
		want[name] = param
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	files := piFixtures(t, dir)
	if len(files) != len(want) {
		t.Errorf("%d refused fixtures, %d expect.tsv rows", len(files), len(want))
	}
	seen := map[string]bool{}
	for _, file := range files {
		name := filepath.Base(file)
		seen[name] = true
		param, ok := want[name]
		if !ok {
			t.Errorf("%s has no expect.tsv row", name)
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		fe := parseErr(t, string(b))
		if fe.Param != param {
			t.Errorf("%s: param %q, want %q", name, fe.Param, param)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("expect.tsv row %s has no file", name)
		}
	}
}

// FuzzParse: Parse never panics, and an error is always a *FieldError.
// Without -fuzz it runs the fixtures as a unit test.
func FuzzParse(f *testing.F) {
	for _, dir := range []string{piDir, filepath.Join(piDir, "refused")} {
		for _, file := range piFixtures(f, dir) {
			b, err := os.ReadFile(file)
			if err != nil {
				f.Fatal(err)
			}
			f.Add(b)
		}
	}
	f.Add([]byte(`{"model":"fast","messages":[{"role":"assistant","content":null}]}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := Parse(b)
		if err != nil {
			var fe *FieldError
			if !errors.As(err, &fe) {
				t.Fatalf("error %v is not a *FieldError", err)
			}
			return
		}
		if r == nil || r.Model == "" || len(r.Messages) == 0 || r.BodyBytes != len(b) {
			t.Fatalf("accepted %q as %+v", b, r)
		}
	})
}
