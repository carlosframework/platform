package wire

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// openAICaps is a vendor that takes every optional field.
var openAICaps = Caps{
	DeveloperRole:        true,
	PromptCacheKey:       true,
	PromptCacheRetention: true,
	StoreFalse:           true,
	ReasoningEcho:        []string{"reasoning_content", "reasoning", "reasoning_text"},
	MaxTokensField:       "max_completion_tokens",
}

// upstream parses body and encodes it for the vendor, decoding the result
// one level deep.
func upstream(t *testing.T, body string, caps Caps) (map[string]json.RawMessage, []byte) {
	t.Helper()
	r := mustParse(t, body)
	b, err := r.Upstream("vendor-model-x", 1000, "", caps)
	if err != nil {
		t.Fatalf("Upstream: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatalf("upstream body is not a JSON object: %v\n%s", err, b)
	}
	return top, b
}

// upMessages decodes the upstream messages as generic objects.
func upMessages(t *testing.T, top map[string]json.RawMessage) []map[string]json.RawMessage {
	t.Helper()
	var msgs []map[string]json.RawMessage
	if err := json.Unmarshal(top["messages"], &msgs); err != nil {
		t.Fatalf("messages: %v", err)
	}
	return msgs
}

func TestCapsJSONTags(t *testing.T) {
	b, err := json.Marshal(openAICaps)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"developer_role", "max_tokens_field", "prompt_cache_key", "prompt_cache_retention", "reasoning_echo", "store_false"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("Caps JSON keys %v, want %v", keys, want)
	}
	var back Caps
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, openAICaps) {
		t.Fatalf("round trip %+v, want %+v", back, openAICaps)
	}
}

func TestUpstreamForcesIncludeUsage(t *testing.T) {
	for _, so := range []string{``, `,"stream_options":{"include_usage":false}`, `,"stream_options":{"include_usage":true}`, `,"stream_options":{}`} {
		top, _ := upstream(t, body(`,"stream":true`+so), openAICaps)
		if got := string(top["stream"]); got != "true" {
			t.Errorf("%q: stream %s, want true", so, got)
		}
		if got := string(top["stream_options"]); got != `{"include_usage":true}` {
			t.Errorf("%q: stream_options %s, want {\"include_usage\":true}", so, got)
		}
	}
	// Not streaming: no stream_options at all, even when the client sent one.
	for _, b := range []string{body(``), body(`,"stream":false,"stream_options":{"include_usage":true}`)} {
		top, _ := upstream(t, b, openAICaps)
		if _, ok := top["stream_options"]; ok {
			t.Errorf("%s: stream_options sent on a non-streaming request", b)
		}
		if _, ok := top["stream"]; ok {
			t.Errorf("%s: stream sent on a non-streaming request", b)
		}
	}
}

func TestUpstreamRewritesModel(t *testing.T) {
	top, raw := upstream(t, body(``), openAICaps)
	if got := string(top["model"]); got != `"vendor-model-x"` {
		t.Fatalf("model %s, want the vendor model", got)
	}
	if bytes.Contains(raw, []byte(`"fast"`)) {
		t.Fatalf("the alias reached the vendor: %s", raw)
	}
}

func TestUpstreamAlwaysCapsTokens(t *testing.T) {
	for _, b := range []string{body(``), body(`,"max_completion_tokens":50`), body(`,"max_tokens":50`), body(`,"max_tokens":50,"max_completion_tokens":50`)} {
		r := mustParse(t, b)
		out, err := r.Upstream("v", 777, "", openAICaps)
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(out, &top); err != nil {
			t.Fatal(err)
		}
		if got := string(top["max_completion_tokens"]); got != "777" {
			t.Errorf("%s: max_completion_tokens %q, want the caller's effective 777", b, got)
		}
		if _, ok := top["max_tokens"]; ok {
			t.Errorf("%s: max_tokens sent beside max_completion_tokens", b)
		}
	}
	for _, n := range []int64{0, -1} {
		if _, err := mustParse(t, body(``)).Upstream("v", n, "", openAICaps); err == nil {
			t.Errorf("Upstream with maxTokens %d: no error", n)
		}
	}
}

func TestUpstreamMaxTokensField(t *testing.T) {
	for _, tc := range []struct{ field, want, not string }{
		{"max_completion_tokens", "max_completion_tokens", "max_tokens"},
		{"max_tokens", "max_tokens", "max_completion_tokens"},
		{"", "max_completion_tokens", "max_tokens"}, // §2.2: the cap field is max_completion_tokens
	} {
		caps := openAICaps
		caps.MaxTokensField = tc.field
		// The client's spelling does not matter; the vendor's does.
		for _, b := range []string{body(`,"max_tokens":10`), body(`,"max_completion_tokens":10`)} {
			top, _ := upstream(t, b, caps)
			if got := string(top[tc.want]); got != "1000" {
				t.Errorf("caps %q, %s: %s = %q, want 1000", tc.field, b, tc.want, got)
			}
			if _, ok := top[tc.not]; ok {
				t.Errorf("caps %q, %s: %s also sent", tc.field, b, tc.not)
			}
		}
	}
	caps := openAICaps
	caps.MaxTokensField = "max_output_tokens"
	if _, err := mustParse(t, body(``)).Upstream("v", 10, "", caps); err == nil {
		t.Fatal("an unknown MaxTokensField gave no error")
	}
}

func TestUpstreamDeveloperRole(t *testing.T) {
	b := withMessages(`{"role":"developer","content":"be brief"},{"role":"system","content":"s"},{"role":"user","content":"hi"}`)
	for _, tc := range []struct {
		takes bool
		want  string
	}{{true, `"developer"`}, {false, `"system"`}} {
		caps := openAICaps
		caps.DeveloperRole = tc.takes
		msgs := upMessages(t, func() map[string]json.RawMessage { top, _ := upstream(t, b, caps); return top }())
		if got := string(msgs[0]["role"]); got != tc.want {
			t.Errorf("DeveloperRole %v: role %s, want %s", tc.takes, got, tc.want)
		}
		if got := string(msgs[0]["content"]); got != `"be brief"` {
			t.Errorf("DeveloperRole %v: content %s", tc.takes, got)
		}
		if got := string(msgs[1]["role"]); got != `"system"` {
			t.Errorf("DeveloperRole %v: system became %s", tc.takes, got)
		}
	}
}

func TestUpstreamDropsAccepted(t *testing.T) {
	b := body(`,"prompt_cache_key":"pck-1","prompt_cache_retention":"24h","store":false`)
	none := Caps{MaxTokensField: "max_completion_tokens"}
	top, raw := upstream(t, b, none)
	for _, k := range []string{"prompt_cache_key", "prompt_cache_retention", "store"} {
		if _, ok := top[k]; ok {
			t.Errorf("caps off: %s sent: %s", k, raw)
		}
	}
	if bytes.Contains(raw, []byte("pck-1")) || bytes.Contains(raw, []byte("24h")) {
		t.Errorf("caps off: a dropped value reached the vendor: %s", raw)
	}

	top, _ = upstream(t, b, openAICaps)
	for k, want := range map[string]string{"prompt_cache_key": `"pck-1"`, "prompt_cache_retention": `"24h"`, "store": `false`} {
		if got := string(top[k]); got != want {
			t.Errorf("caps on: %s = %q, want %s", k, got, want)
		}
	}

	// Each cap alone.
	for _, k := range []string{"prompt_cache_key", "prompt_cache_retention", "store"} {
		caps := none
		switch k {
		case "prompt_cache_key":
			caps.PromptCacheKey = true
		case "prompt_cache_retention":
			caps.PromptCacheRetention = true
		case "store":
			caps.StoreFalse = true
		}
		top, _ := upstream(t, b, caps)
		for _, other := range []string{"prompt_cache_key", "prompt_cache_retention", "store"} {
			if _, ok := top[other]; ok != (other == k) {
				t.Errorf("only %s on: %s present %v", k, other, ok)
			}
		}
	}

	// store: false is the gateway's, sent whether or not the client sent it.
	top, _ = upstream(t, body(``), openAICaps)
	if got := string(top["store"]); got != "false" {
		t.Errorf("StoreFalse without a client store: store = %q, want false", got)
	}
	// Caps on, client silent: no prompt-cache fields.
	for _, k := range []string{"prompt_cache_key", "prompt_cache_retention"} {
		if _, ok := top[k]; ok {
			t.Errorf("client sent no %s, but it was sent", k)
		}
	}
}

func TestUpstreamReasoningEcho(t *testing.T) {
	for _, field := range []string{"reasoning_content", "reasoning", "reasoning_text"} {
		b := withMessages(`{"role":"user","content":"q"},{"role":"assistant","content":"a","` + field + `":"thought-canary"},{"role":"user","content":"q2"}`)
		for _, tc := range []struct {
			echo []string
			want bool
		}{
			{nil, false},
			{[]string{field}, true},
			{[]string{"reasoning_content", "reasoning", "reasoning_text"}, true},
			{others(field), false},
		} {
			caps := openAICaps
			caps.ReasoningEcho = tc.echo
			top, raw := upstream(t, b, caps)
			msgs := upMessages(t, top)
			got, ok := msgs[1][field]
			if ok != tc.want {
				t.Errorf("%s with echo %v: present %v, want %v: %s", field, tc.echo, ok, tc.want, raw)
			}
			if ok && string(got) != `"thought-canary"` {
				t.Errorf("%s: %s", field, got)
			}
			if !tc.want && bytes.Contains(raw, []byte("thought-canary")) {
				t.Errorf("%s with echo %v: reasoning reached the vendor in another field: %s", field, tc.echo, raw)
			}
		}
	}
	caps := openAICaps
	caps.ReasoningEcho = []string{"thinking"}
	if _, err := mustParse(t, body(``)).Upstream("v", 10, "", caps); err == nil {
		t.Fatal("an unknown ReasoningEcho field gave no error")
	}
}

func others(field string) []string {
	var out []string
	for _, f := range reasoningFields {
		if f != field {
			out = append(out, f)
		}
	}
	return out
}

func TestUpstreamReasoningEffort(t *testing.T) {
	r := mustParse(t, body(`,"reasoning_effort":"low"`))
	for _, tc := range []struct{ effort, want string }{{"high", `"high"`}, {"", ""}} {
		out, err := r.Upstream("v", 10, tc.effort, openAICaps)
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(out, &top); err != nil {
			t.Fatal(err)
		}
		if got := string(top["reasoning_effort"]); got != tc.want {
			t.Errorf("effort %q: reasoning_effort %q, want %q", tc.effort, got, tc.want)
		}
	}
}

func TestUpstreamKeepsNullAssistantContent(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(piDir, "tools-result.json"))
	if err != nil {
		t.Fatal(err)
	}
	top, out := upstream(t, string(raw), openAICaps)
	msgs := upMessages(t, top)
	a := msgs[2]
	if got, ok := a["content"]; !ok || string(got) != "null" {
		t.Fatalf("assistant content %q (present %v), want null: %s", got, ok, out)
	}
	var calls []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(a["tool_calls"], &calls); err != nil || len(calls) != 1 {
		t.Fatalf("tool_calls %s: %v", a["tool_calls"], err)
	}
	if c := calls[0]; c.ID != "call_1" || c.Type != "function" || c.Function.Name != "read_file" || c.Function.Arguments != `{"path":"a.txt"}` {
		t.Fatalf("tool call %+v", c)
	}
	// The tool turn, the parts content and the tool schema as sent.
	if got := string(msgs[3]["tool_call_id"]); got != `"call_1"` {
		t.Errorf("tool_call_id %s", got)
	}
	if got := string(msgs[1]["content"]); got != `[{"type":"text","text":"What does a.txt say?"}]` {
		t.Errorf("parts content %s", got)
	}
	var tools []struct {
		Function struct {
			Parameters json.RawMessage `json:"parameters"`
			Strict     *bool           `json:"strict"`
		} `json:"function"`
	}
	if err := json.Unmarshal(top["tools"], &tools); err != nil || len(tools) != 1 {
		t.Fatalf("tools %s: %v", top["tools"], err)
	}
	wantSchema := `{"type":"object","properties":{"path":{"type":"string","description":"Path relative to the working directory."}},"required":["path"]}`
	if got := string(tools[0].Function.Parameters); got != wantSchema {
		t.Errorf("schema not in the client's key order:\n got %s\nwant %s", got, wantSchema)
	}
	if tools[0].Function.Strict == nil || *tools[0].Function.Strict {
		t.Errorf("strict: false lost")
	}
	if got := string(top["tool_choice"]); got != `"auto"` {
		t.Errorf("tool_choice %s", got)
	}
	if got := string(top["parallel_tool_calls"]); got != "true" {
		t.Errorf("parallel_tool_calls %s", got)
	}
}

func TestUpstreamForwardsSampling(t *testing.T) {
	top, _ := upstream(t, body(`,"temperature":0,"top_p":0.9,"seed":7,"presence_penalty":0.1,"frequency_penalty":-0.2,"stop":["a","b"],
		"response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{"z":1,"a":2}}}`), openAICaps)
	for k, want := range map[string]string{
		"temperature": "0", "top_p": "0.9", "seed": "7", "presence_penalty": "0.1",
		"frequency_penalty": "-0.2", "stop": `["a","b"]`,
		"response_format": `{"type":"json_schema","json_schema":{"name":"n","schema":{"z":1,"a":2}}}`,
	} {
		if got := string(top[k]); got != want {
			t.Errorf("%s = %q, want %s", k, got, want)
		}
	}
	top, _ = upstream(t, body(`,"tools":[]`), openAICaps)
	if _, ok := top["tools"]; ok {
		t.Errorf("an empty tools array was sent")
	}
}

func TestUpstreamCarriesNoClientFields(t *testing.T) {
	b := body(`,"metadata":{"canary-key":"canary-meta"},"user":"canary-user","n":1,"store":false`)
	for _, caps := range []Caps{openAICaps, {}} {
		top, raw := upstream(t, b, caps)
		for _, k := range []string{"metadata", "user", "n"} {
			if _, ok := top[k]; ok {
				t.Errorf("%s sent: %s", k, raw)
			}
		}
		if bytes.Contains(raw, []byte("canary")) {
			t.Errorf("a dropped client value reached the vendor: %s", raw)
		}
	}
	// No key outside the forwarded set ever appears.
	allowed := set("model", "messages", "max_completion_tokens", "max_tokens", "temperature", "top_p", "stop", "seed",
		"presence_penalty", "frequency_penalty", "stream", "stream_options", "response_format", "tools", "tool_choice",
		"parallel_tool_calls", "reasoning_effort", "prompt_cache_key", "prompt_cache_retention", "store")
	for _, f := range piFixtures(t, piDir) {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		top, _ := upstream(t, string(raw), openAICaps)
		for k := range top {
			if !allowed[k] {
				t.Errorf("%s: upstream key %q", filepath.Base(f), k)
			}
		}
	}
}

func TestUpstreamDeterministic(t *testing.T) {
	for _, f := range piFixtures(t, piDir) {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var first []byte
		for i := 0; i < 20; i++ {
			r := mustParse(t, string(raw))
			out, err := r.Upstream("vendor-model-x", 1000, "medium", openAICaps)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				first = out
				if !json.Valid(out) || strings.HasSuffix(string(out), "\n") {
					t.Fatalf("%s: not one compact JSON value: %q", filepath.Base(f), out)
				}
				continue
			}
			if !bytes.Equal(out, first) {
				t.Fatalf("%s: run %d differs:\n%s\n%s", filepath.Base(f), i, first, out)
			}
		}
	}
}
