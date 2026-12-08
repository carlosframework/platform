package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// readAll drains an SSEReader, returning the events and the final error.
func readAll(r *SSEReader) ([]string, error) {
	var out []string
	for {
		ev, err := r.Next()
		if err != nil {
			return out, err
		}
		out = append(out, string(ev))
	}
}

func TestSSEReader(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     []string
		err      error
	}{
		{"lf", "data: {\"a\":1}\n\ndata: [DONE]\n\n", []string{`{"a":1}`, "[DONE]"}, io.EOF},
		{"crlf", "data: {\"a\":1}\r\n\r\ndata: [DONE]\r\n\r\n", []string{`{"a":1}`, "[DONE]"}, io.EOF},
		{"comments", ": OPENROUTER PROCESSING\n\n: keep-alive\ndata: x\n\n:\n\n", []string{"x"}, io.EOF},
		{"multi-line data", "data: line1\ndata: line2\r\ndata:line3\n\n", []string{"line1\nline2\nline3"}, io.EOF},
		{"other fields ignored", "event: message\nid: 7\nretry: 100\ndata: x\n\n", []string{"x"}, io.EOF},
		{"one space stripped", "data:  two\n\n", []string{" two"}, io.EOF},
		{"no events", "", nil, io.EOF},
		{"blank lines only", "\n\n\r\n", nil, io.EOF},
		{"eof mid-event", "data: a\n\ndata: b\n", []string{"a"}, io.ErrUnexpectedEOF},
		{"eof mid-line", "data: a\n\ndata: {\"trunc", []string{"a"}, io.ErrUnexpectedEOF},
		{"eof after comment line", "data: a\n\n: ping", []string{"a"}, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// One byte at a time too, so a CRLF split across reads is seen.
			for _, src := range []io.Reader{strings.NewReader(tc.in), iotest.OneByteReader(strings.NewReader(tc.in))} {
				got, err := readAll(NewSSEReader(src, 1024))
				if !errors.Is(err, tc.err) {
					t.Errorf("err %v, want %v", err, tc.err)
				}
				if strings.Join(got, "|") != strings.Join(tc.want, "|") || len(got) != len(tc.want) {
					t.Errorf("events %q, want %q", got, tc.want)
				}
			}
		})
	}

	t.Run("over-size event", func(t *testing.T) {
		for _, in := range []string{
			"data: " + strings.Repeat("x", 65) + "\n\n",                                        // one line
			"data: " + strings.Repeat("x", 40) + "\ndata: " + strings.Repeat("y", 40) + "\n\n", // joined
			"data: " + strings.Repeat("x", 5000),                                               // a line with no end
		} {
			r := NewSSEReader(strings.NewReader("data: ok\n\n"+in), 64)
			if ev, err := r.Next(); err != nil || string(ev) != "ok" {
				t.Fatalf("first event %q, %v", ev, err)
			}
			if _, err := r.Next(); !errors.Is(err, ErrEventTooLarge) {
				t.Errorf("%.20q...: err %v, want ErrEventTooLarge", in, err)
			}
		}
		// Exactly the limit is fine.
		r := NewSSEReader(strings.NewReader("data: "+strings.Repeat("x", 64)+"\n\n"), 64)
		if ev, err := r.Next(); err != nil || len(ev) != 64 {
			t.Errorf("64-byte event: %d bytes, %v", len(ev), err)
		}
	})

	t.Run("read error", func(t *testing.T) {
		boom := errors.New("boom")
		r := NewSSEReader(io.MultiReader(strings.NewReader("data: a\n\n"), iotest.ErrReader(boom)), 64)
		if ev, err := r.Next(); err != nil || string(ev) != "a" {
			t.Fatalf("first event %q, %v", ev, err)
		}
		if _, err := r.Next(); !errors.Is(err, boom) {
			t.Fatalf("err %v, want the reader's", err)
		}
	})
}

// chunk is an OpenAI stream chunk from the vendor.
func chunk(model, choices, usage string) string {
	s := `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"` + model + `","system_fingerprint":"fp_1","choices":` + choices
	if usage != "" {
		s += `,"usage":` + usage
	}
	return s + `}`
}

const (
	deltaChoices = `[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]`
	usageFull    = `{"prompt_tokens":120,"completion_tokens":40,"total_tokens":160,"prompt_tokens_details":{"cached_tokens":100},"completion_tokens_details":{"reasoning_tokens":25}}`
)

func decodeObj(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not a JSON object: %v: %s", err, b)
	}
	return m
}

func TestStreamRewriterModelEverywhere(t *testing.T) {
	const vendor = "acme-secret-model-7b"
	events := []string{
		chunk(vendor, `[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]`, "null"),
		chunk(vendor, deltaChoices, "null"),
		chunk(vendor, `[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},"finish_reason":null}]`, "null"),
		chunk(vendor, `[{"index":0,"delta":{},"finish_reason":"stop"}]`, "null"),
		chunk(vendor, `[]`, usageFull),
		`{"choices":[{"index":0,"delta":{"content":"x"}}]}`, // a chunk without a model gets the alias too
	}
	for _, clientUsage := range []bool{false, true} {
		sr := &StreamRewriter{Alias: "fast", ClientUsage: clientUsage}
		for i, ev := range events {
			out, _, err := sr.Event([]byte(ev))
			if err != nil {
				t.Fatalf("event %d: %v", i, err)
			}
			if out == nil {
				continue
			}
			if bytes.Contains(out, []byte(vendor)) {
				t.Errorf("clientUsage %v, event %d: vendor model in output: %s", clientUsage, i, out)
			}
			if got := string(decodeObj(t, out)["model"]); got != `"fast"` {
				t.Errorf("clientUsage %v, event %d: model %s, want the alias", clientUsage, i, got)
			}
		}
	}
	// [DONE] passes through.
	sr := &StreamRewriter{Alias: "fast"}
	if out, u, err := sr.Event([]byte("[DONE]")); err != nil || u != nil || string(out) != "[DONE]" {
		t.Fatalf("[DONE]: %q, %v, %v", out, u, err)
	}
}

func TestStreamRewriterStripsUsage(t *testing.T) {
	sr := &StreamRewriter{Alias: "fast", ClientUsage: false}

	// The usage-only chunk is dropped; its usage comes back.
	out, u, err := sr.Event([]byte(chunk("v", `[]`, usageFull)))
	if err != nil || out != nil {
		t.Fatalf("usage-only chunk: out %s, err %v; want dropped", out, err)
	}
	if u == nil || u.Prompt != 120 {
		t.Fatalf("usage-only chunk: usage %+v", u)
	}

	// usage: null on an ordinary chunk is removed.
	out, u, err = sr.Event([]byte(chunk("v", deltaChoices, "null")))
	if err != nil || u != nil {
		t.Fatalf("delta chunk: %v, %+v", err, u)
	}
	if _, ok := decodeObj(t, out)["usage"]; ok {
		t.Errorf("usage key kept: %s", out)
	}

	// Usage on a chunk with choices: the chunk is kept, its usage key removed
	// and returned.
	out, u, err = sr.Event([]byte(chunk("v", `[{"index":0,"delta":{},"finish_reason":"stop"}]`, usageFull)))
	if err != nil || out == nil {
		t.Fatalf("final chunk with usage: %s, %v", out, err)
	}
	m := decodeObj(t, out)
	if _, ok := m["usage"]; ok {
		t.Errorf("usage key kept: %s", out)
	}
	if string(m["choices"]) != `[{"index":0,"delta":{},"finish_reason":"stop"}]` {
		t.Errorf("choices changed: %s", m["choices"])
	}
	if u == nil || u.Completion != 40 {
		t.Errorf("usage %+v", u)
	}

	// Empty choices but null usage is not a usage chunk: kept, no usage key.
	out, u, err = sr.Event([]byte(chunk("v", `[]`, "null")))
	if err != nil || out == nil || u != nil {
		t.Fatalf("empty choices, null usage: %s, %+v, %v", out, u, err)
	}
	if bytes.Contains(out, []byte("usage")) {
		t.Errorf("usage key kept: %s", out)
	}
}

func TestStreamRewriterKeepsUsageWhenAsked(t *testing.T) {
	sr := &StreamRewriter{Alias: "fast", ClientUsage: true}
	out, u, err := sr.Event([]byte(chunk("v", `[]`, usageFull)))
	if err != nil || out == nil || u == nil {
		t.Fatalf("usage-only chunk: %s, %+v, %v", out, u, err)
	}
	m := decodeObj(t, out)
	if string(m["usage"]) != usageFull {
		t.Errorf("usage %s, want the vendor's as sent", m["usage"])
	}
	if string(m["choices"]) != `[]` {
		t.Errorf("choices %s", m["choices"])
	}
	out, _, err = sr.Event([]byte(chunk("v", deltaChoices, "null")))
	if err != nil || string(decodeObj(t, out)["usage"]) != "null" {
		t.Errorf("usage: null removed when asked: %s, %v", out, err)
	}
}

func TestStreamRewriterUsageFields(t *testing.T) {
	for _, tc := range []struct {
		name, usage string
		want        *Usage
		bad         bool
	}{
		{"full", usageFull, &Usage{Prompt: 120, Cached: 100, Completion: 40, Reasoning: 25}, false},
		{"no details", `{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}`, &Usage{Prompt: 10, Completion: 3}, false},
		{"null details", `{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":null,"completion_tokens_details":null}`, &Usage{Prompt: 10, Completion: 3}, false},
		{"other detail keys", `{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"audio_tokens":0,"cached_tokens":4},"completion_tokens_details":{"accepted_prediction_tokens":0,"reasoning_tokens":2}}`, &Usage{Prompt: 10, Cached: 4, Completion: 3, Reasoning: 2}, false},
		{"absent", ``, nil, false},
		{"null", `null`, nil, false},
		{"not an object", `"lots"`, nil, true},
		{"no prompt_tokens", `{"completion_tokens":3}`, nil, true},
		{"no completion_tokens", `{"prompt_tokens":3}`, nil, true},
		{"negative", `{"prompt_tokens":-1,"completion_tokens":3}`, nil, true},
		{"fraction", `{"prompt_tokens":1.5,"completion_tokens":3}`, nil, true},
		{"string", `{"prompt_tokens":"10","completion_tokens":3}`, nil, true},
		{"cached over prompt", `{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":11}}`, nil, true},
		{"reasoning over completion", `{"prompt_tokens":10,"completion_tokens":3,"completion_tokens_details":{"reasoning_tokens":4}}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, clientUsage := range []bool{false, true} {
				sr := &StreamRewriter{Alias: "fast", ClientUsage: clientUsage}
				_, u, err := sr.Event([]byte(chunk("v", `[]`, tc.usage)))
				if tc.bad {
					if !errors.Is(err, ErrVendorBody) {
						t.Errorf("err %v, want ErrVendorBody", err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("err %v", err)
				}
				if (u == nil) != (tc.want == nil) || (u != nil && *u != *tc.want) {
					t.Errorf("usage %+v, want %+v", u, tc.want)
				}
			}
		})
	}
}

func TestStreamRewriterVendorErrorEvent(t *testing.T) {
	const canary = "vendor-secret-canary"
	for _, ev := range []string{
		`{"error":{"message":"` + canary + `","type":"server_error","code":"overloaded"}}`,
		`{"error":"` + canary + `"}`,
		`{"id":"x","model":"v","choices":[],"error":{"message":"` + canary + `"}}`,
	} {
		for _, clientUsage := range []bool{false, true} {
			sr := &StreamRewriter{Alias: "fast", ClientUsage: clientUsage}
			out, u, err := sr.Event([]byte(ev))
			if !errors.Is(err, ErrVendorError) {
				t.Errorf("%s: err %v, want ErrVendorError", ev, err)
			}
			if out != nil || u != nil {
				t.Errorf("%s: forwarded %s, %+v", ev, out, u)
			}
			if err != nil && strings.Contains(err.Error(), canary) {
				t.Errorf("the vendor's text is in the error: %v", err)
			}
		}
	}
	// "error": null is not an error event.
	sr := &StreamRewriter{Alias: "fast"}
	if out, _, err := sr.Event([]byte(`{"model":"v","choices":` + deltaChoices + `,"error":null}`)); err != nil || out == nil {
		t.Errorf("error: null: %s, %v", out, err)
	}
	// Not a JSON object: malformed, never forwarded.
	for _, ev := range []string{`not json`, `[1,2]`, `"s"`, `null`, ``} {
		if out, _, err := sr.Event([]byte(ev)); !errors.Is(err, ErrVendorBody) || out != nil {
			t.Errorf("%q: %s, %v; want ErrVendorBody", ev, out, err)
		}
	}
}

func TestRewriteResponse(t *testing.T) {
	const vendor = "acme-secret-model-7b"
	body := `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"` + vendor + `","choices":[{"index":0,"message":{"role":"assistant","content":"<b>hi</b> & bye"},"finish_reason":"stop"}],"usage":` + usageFull + `}`
	out, u, err := RewriteResponse([]byte(body), "fast")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte(vendor)) {
		t.Errorf("vendor model in output: %s", out)
	}
	m := decodeObj(t, out)
	if string(m["model"]) != `"fast"` {
		t.Errorf("model %s", m["model"])
	}
	if string(m["usage"]) != usageFull {
		t.Errorf("usage %s, want kept as sent", m["usage"])
	}
	if !bytes.Contains(out, []byte(`"<b>hi</b> & bye"`)) {
		t.Errorf("content re-escaped: %s", out)
	}
	if want := (Usage{Prompt: 120, Cached: 100, Completion: 40, Reasoning: 25}); u == nil || *u != want {
		t.Errorf("usage %+v, want %+v", u, want)
	}

	// No usage: nil, body still rewritten.
	for _, b := range []string{
		`{"id":"x","model":"` + vendor + `","choices":[]}`,
		`{"id":"x","model":"` + vendor + `","choices":[],"usage":null}`,
	} {
		out, u, err := RewriteResponse([]byte(b), "fast")
		if err != nil || u != nil {
			t.Errorf("%s: %+v, %v; want nil usage", b, u, err)
		}
		if bytes.Contains(out, []byte(vendor)) {
			t.Errorf("vendor model in output: %s", out)
		}
	}

	// An error object or a malformed body is an error, never forwarded.
	for _, tc := range []struct {
		b    string
		want error
	}{
		{`{"error":{"message":"vendor-secret-canary"}}`, ErrVendorError},
		{`not json`, ErrVendorBody},
		{`[]`, ErrVendorBody},
		{`{"model":"v","usage":{"prompt_tokens":-3,"completion_tokens":1}}`, ErrVendorBody},
	} {
		out, u, err := RewriteResponse([]byte(tc.b), "fast")
		if !errors.Is(err, tc.want) || out != nil || u != nil {
			t.Errorf("%s: %s, %+v, %v; want %v", tc.b, out, u, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "canary") {
			t.Errorf("vendor text in the error: %v", err)
		}
	}
}
