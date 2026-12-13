package fakevendor_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// scripted parses doc, which must be valid.
func scripted(t *testing.T, doc string) *fakevendor.Scripts {
	t.Helper()
	s, err := fakevendor.ParseScripts([]byte(doc))
	if err != nil {
		t.Fatalf("ParseScripts: %v", err)
	}
	return s
}

// ask is a request body: the messages, as "role:text", and stream.
func ask(stream bool, msgs ...string) string {
	var ms []map[string]any
	for _, m := range msgs {
		role, text, _ := strings.Cut(m, ":")
		ms = append(ms, map[string]any{"role": role, "content": text})
	}
	b, _ := json.Marshal(map[string]any{"model": "m", "stream": stream, "messages": ms})
	return string(b)
}

// answer is one response read whole.
type answer struct {
	status  int
	body    string // a plain body, or a refusal's
	deltas  []string
	content string
	reason  string
	calls   []wire.ToolCall
	pieces  []int // per call, how many argument chunks
	finish  string
	usage   *wire.Usage
	done    bool
	err     error    // how the stream ended, when not cleanly
	order   []string // each event's kind, in wire order: body, finish, usage, done
}

// post sends body and reads a stream through the gateway's own rewriter,
// so a chunk the gateway would refuse fails here.
func post(t *testing.T, base, body string) answer {
	t.Helper()
	resp, err := http.Post(base+"/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	a := answer{status: resp.StatusCode}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		b, err := io.ReadAll(resp.Body)
		a.body, a.err = string(b), err
		return a
	}
	sr := wire.NewSSEReader(resp.Body, 1<<20)
	rw := &wire.StreamRewriter{Alias: "m", ClientUsage: true}
	for {
		ev, err := sr.Next()
		if err == io.EOF {
			return a
		}
		if err != nil {
			a.err = err
			return a
		}
		if string(ev) == "[DONE]" {
			a.done = true
			a.order = append(a.order, "done")
			continue
		}
		out, u, err := rw.Event(ev)
		if err != nil {
			t.Fatalf("event %s: %v", ev, err)
		}
		if u != nil {
			a.usage = u
			a.order = append(a.order, "usage")
		}
		var c struct {
			Choices []struct {
				Delta struct {
					Content   string
					Reasoning string `json:"reasoning_content"`
					ToolCalls []struct {
						Index    int
						ID       string
						Function struct{ Name, Arguments string }
					} `json:"tool_calls"`
				}
				Finish *string `json:"finish_reason"`
			}
		}
		if err := json.Unmarshal(out, &c); err != nil {
			t.Fatalf("chunk %s: %v", out, err)
		}
		for _, ch := range c.Choices {
			a.content += ch.Delta.Content
			a.reason += ch.Delta.Reasoning
			if ch.Finish != nil {
				a.finish = *ch.Finish
				a.order = append(a.order, "finish")
				continue
			}
			a.deltas = append(a.deltas, string(out))
			a.order = append(a.order, "body")
			for _, tc := range ch.Delta.ToolCalls {
				if tc.Index == len(a.calls) {
					a.calls, a.pieces = append(a.calls, wire.ToolCall{ID: tc.ID, Name: tc.Function.Name}), append(a.pieces, 0)
				}
				a.calls[tc.Index].Arguments += tc.Function.Arguments
				if tc.Function.Arguments != "" {
					a.pieces[tc.Index]++
				}
			}
		}
	}
}

const taskDoc = `{"scripts": [
  {"name": "edit-one-file", "replies": [
    {"tool_calls": [{"id": "e1", "name": "edit", "arguments": {"path": "greet.txt", "edits": [{"oldText": "teh", "newText": "the"}]}}],
     "usage": {"prompt_tokens": 100, "cached_tokens": 40, "completion_tokens": 20, "reasoning_tokens": 5}},
    {"tool_calls": [{"id": "b1", "name": "bash", "arguments": {"command": "cat greet.txt"}}], "reasoning": "Check the edit."},
    {"text": "Fixed the typo in greet.txt."}]},
  {"name": "two-at-once", "replies": [
    {"tool_calls": [{"id": "r1", "name": "read", "arguments": {}}, {"id": "r2", "name": "read", "arguments": {"path": "b"}}]},
    {"text": "Read both."}]}]}`

// The first user message's marker picks the script; the tool results since
// the last user message pick the reply. The same request gets the same
// reply, whatever was asked in between.
func TestScriptsChooseTheReply(t *testing.T) {
	base, _ := serveScripts(t, scripted(t, taskDoc))
	const edit, hello = "user:[fake-script:edit-one-file] go", "Hello, world"
	for _, tc := range []struct {
		name string
		msgs []string
		want string // the tool called, or the text
	}{
		{"first reply", []string{edit}, "edit"},
		{"one result", []string{edit, "assistant:", "tool:ok"}, "bash"},
		{"two results", []string{edit, "assistant:", "tool:ok", "assistant:", "tool:ok"}, "Fixed the typo in greet.txt."},
		{"a retry of the first", []string{edit}, "edit"},
		{"a system message first", []string{"system:be brief", edit}, "edit"},
		{"a second user message starts again", []string{edit, "assistant:", "tool:ok", "user:again"}, "edit"},
		{"both results of one reply", []string{"user:[fake-script:two-at-once]", "assistant:", "tool:a", "tool:b"}, "Read both."},
		{"no marker", []string{"user:go"}, hello},
		{"an unknown script", []string{"user:[fake-script:nope]"}, hello},
		{"not an exact marker", []string{"user:[fake-script: edit-one-file]"}, hello},
		{"a marker in a later user message", []string{"user:go", "user:[fake-script:edit-one-file]"}, hello},
		{"a marker from the system", []string{"system:[fake-script:edit-one-file]", "user:go"}, hello},
	} {
		a := post(t, base, ask(true, tc.msgs...))
		got := a.content
		if len(a.calls) > 0 {
			got = a.calls[0].Name
		}
		if got != tc.want || !a.done || a.err != nil {
			t.Errorf("%s: %q done %v err %v, want %q", tc.name, got, a.done, a.err, tc.want)
		}
	}

	parts := `{"model":"m","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"[fake-script:"},{"type":"text","text":"edit-one-file] go"}]}]}`
	if a := post(t, base, parts); len(a.calls) != 1 || a.calls[0].Name != "edit" {
		t.Errorf("a marker over text parts: calls %v, want edit", a.calls)
	}
	// Only text parts count: a marker in another kind of part, or content
	// that is neither a string nor parts, picks nothing.
	for _, content := range []string{
		`[{"type":"image_url","text":"[fake-script:edit-one-file]","image_url":{"url":"data:,"}}]`,
		`{"text":"[fake-script:edit-one-file]"}`,
	} {
		b := `{"model":"m","stream":true,"messages":[{"role":"user","content":` + content + `}]}`
		if a := post(t, base, b); a.content != hello {
			t.Errorf("content %s: %q, want the default reply", content, a.content)
		}
	}
	many := strings.Repeat(`{"type":"text","text":"x"},`, 100_000)
	b := `{"model":"m","stream":true,"messages":[{"role":"user","content":[` + many + `{"type":"text","text":"[fake-script:edit-one-file]"}]}]}`
	start := time.Now()
	if a := post(t, base, b); len(a.calls) != 1 || time.Since(start) > 5*time.Second {
		t.Errorf("100,000 text parts: calls %v after %v", a.calls, time.Since(start))
	}
	// Results no reply waits for are refused by name, not papered over with
	// the default answer.
	for _, msgs := range [][]string{{"user:[fake-script:two-at-once]", "tool:a"}, {"user:[fake-script:two-at-once]", "tool:a", "tool:b", "tool:c"}} {
		if a := post(t, base, ask(true, msgs...)); a.status != http.StatusBadRequest || !strings.Contains(a.body, "two-at-once") {
			t.Errorf("%d results: %d %s, want a 400 naming the script", len(msgs)-1, a.status, a.body)
		}
	}
}

// A scripted stream has the shape real providers send: reasoning, then
// content or tool calls whose arguments come in several chunks, a finish
// reason, the scripted usage and [DONE].
func TestScriptedStream(t *testing.T) {
	base, _ := serveScripts(t, scripted(t, taskDoc))
	a := post(t, base, ask(true, "user:[fake-script:edit-one-file]"))
	wantArgs := `{"path":"greet.txt","edits":[{"oldText":"teh","newText":"the"}]}`
	if len(a.calls) != 1 || a.calls[0] != (wire.ToolCall{ID: "e1", Name: "edit", Arguments: wantArgs}) || a.pieces[0] < 2 || a.finish != "tool_calls" {
		t.Errorf("calls %+v in %v chunks, finish %q", a.calls, a.pieces, a.finish)
	}
	if want := (wire.Usage{Prompt: 100, Cached: 40, Completion: 20, Reasoning: 5}); a.usage == nil || *a.usage != want {
		t.Errorf("usage %+v, want %+v", a.usage, want)
	}
	// The order real providers send and Pi requires: every body event, the
	// finish reason, the usage, then [DONE], and nothing after it.
	want := append(slices.Repeat([]string{"body"}, len(a.deltas)), "finish", "usage", "done")
	if !slices.Equal(a.order, want) || a.err != nil {
		t.Errorf("wire order %v (%v), want %v", a.order, a.err, want)
	}

	a = post(t, base, ask(true, "user:[fake-script:edit-one-file]", "tool:ok"))
	if a.reason != "Check the edit." || a.usage == nil || *a.usage != fakevendor.DefaultUsage() {
		t.Errorf("reasoning %q usage %+v, want the scripted reasoning and the default usage", a.reason, a.usage)
	}

	a = post(t, base, ask(true, "user:[fake-script:two-at-once]"))
	if len(a.calls) != 2 || a.calls[0].Arguments != "{}" || a.calls[1] != (wire.ToolCall{ID: "r2", Name: "read", Arguments: `{"path":"b"}`}) || a.pieces[1] < 2 {
		t.Errorf("two calls: %+v in %v chunks", a.calls, a.pieces)
	}

	// The same reply to a request that does not stream.
	a = post(t, base, ask(false, "user:[fake-script:edit-one-file]", "tool:ok"))
	var plain struct {
		Choices []struct {
			Message struct {
				Content   *string
				Reasoning string `json:"reasoning_content"`
				ToolCalls []struct {
					ID       string
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
			Finish string `json:"finish_reason"`
		}
	}
	if err := json.Unmarshal([]byte(a.body), &plain); err != nil || len(plain.Choices) != 1 {
		t.Fatalf("plain body %s: %v", a.body, err)
	}
	m := plain.Choices[0].Message
	if len(m.ToolCalls) != 1 || m.ToolCalls[0].ID != "b1" || m.ToolCalls[0].Function.Arguments != `{"command":"cat greet.txt"}` ||
		m.Content != nil || m.Reasoning != "Check the edit." || plain.Choices[0].Finish != "tool_calls" {
		t.Errorf("plain body %s", a.body)
	}
}

// Each way a reply can misbehave.
func TestScriptedFaults(t *testing.T) {
	base, _ := serveScripts(t, scripted(t, `{"scripts": [
	  {"name": "busy", "replies": [{"status": 429, "body": {"error": {"message": "slow down"}}}]},
	  {"name": "down", "replies": [{"status": 503}]},
	  {"name": "cut", "replies": [{"text": "Hello there", "fail_after": 1}]},
	  {"name": "cut-call", "replies": [{"tool_calls": [{"id": "a", "name": "bash", "arguments": {"command": "ls"}}], "fail_after": 2}]},
	  {"name": "unmetered", "replies": [{"text": "Free", "no_usage": true}]},
	  {"name": "slow", "replies": [{"text": "Slow", "first_byte_delay": "150ms", "chunk_delay": "150ms"}]}]}`))
	get := func(name string) answer { return post(t, base, ask(true, "user:[fake-script:"+name+"]")) }

	if a := get("busy"); a.status != 429 || a.body != `{"error": {"message": "slow down"}}` {
		t.Errorf("busy: %d %s", a.status, a.body)
	}
	if a := get("down"); a.status != 503 || !strings.Contains(a.body, `"error"`) {
		t.Errorf("down: %d %s", a.status, a.body)
	}
	if a := get("cut"); a.status != 200 || a.err == nil || a.done || a.finish != "" || len(a.deltas) != 1 || !strings.HasPrefix("Hello there", a.content) {
		t.Errorf("cut: %+v, want one chunk and a broken stream", a)
	}
	if a := get("cut-call"); a.err == nil || a.done || len(a.deltas) != 2 || len(a.calls) != 1 || json.Valid([]byte(a.calls[0].Arguments)) {
		t.Errorf("cut-call: %+v, want half the arguments and a broken stream", a)
	}
	if a := get("unmetered"); a.usage != nil || !a.done || a.content != "Free" {
		t.Errorf("unmetered: %+v, want a whole stream with no usage", a)
	}
	start := time.Now()
	if a := get("slow"); a.content != "Slow" || !a.done || time.Since(start) < 450*time.Millisecond {
		t.Errorf("slow: %+v after %v, want the first-byte delay, one between the chunks and one before the finish", a, time.Since(start))
	}
}

// A scripted wait ends when the client goes away: the handler returns
// while its timer still has an hour to run, at the gap between chunks
// and before the first byte.
func TestScriptedWaitEndsWithTheClient(t *testing.T) {
	scripts := scripted(t, `{"scripts": [
	  {"name": "gap", "replies": [{"text": "xy", "chunk_delay": "1h"}]},
	  {"name": "late", "replies": [{"text": "xy", "first_byte_delay": "1h"}]}]}`)
	returned, arrived := make(chan string, 2), make(chan struct{}, 2)
	h := &fakevendor.Handler{Next: scripts.Next, Received: func(string, *http.Request, []byte) { arrived <- struct{}{} }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { returned <- r.Header.Get("X-Case") }()
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	for _, name := range []string{"gap", "late"} {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(ask(true, "user:[fake-script:"+name+"]")))
		req.Header.Set("X-Case", name)
		resp := make(chan *http.Response, 1)
		go func() {
			r, err := http.DefaultClient.Do(req)
			if err != nil {
				r = nil
			}
			resp <- r
		}()
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the request never reached the handler", name)
		}
		if name == "gap" {
			r := <-resp
			if r == nil {
				t.Fatal("gap: no response")
			}
			if ev, err := wire.NewSSEReader(r.Body, 1<<20).Next(); err != nil || !strings.Contains(string(ev), `"content":"x"`) {
				t.Fatalf("gap: first chunk %s: %v", ev, err)
			}
			defer r.Body.Close()
		}
		cancel()
		select {
		case got := <-returned:
			if got != name {
				t.Errorf("%s: %s returned instead", name, got)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the handler still waits after the client left", name)
		}
	}
}

// Serve stops in its grace period though a scripted silence is longer,
// and the handler itself returns, its hour's timer still pending: not
// only the socket closing under it. The first chunk has arrived, so the
// request is inside the wait.
func TestServeStopsDuringASilence(t *testing.T) {
	scripts := scripted(t, `{"scripts": [{"name": "slow", "replies": [{"text": "xy", "chunk_delay": "1h"}]}]}`)
	ln, err := fakevendor.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &fakevendor.Handler{Next: scripts.Next}
	returned := make(chan time.Time, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() {
		served <- fakevendor.ServeWith(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() { returned <- time.Now() }()
			h.ServeHTTP(w, r)
		}))
	}()
	resp, err := http.Post("http://"+ln.Addr().String()+"/v1/chat/completions", "application/json", strings.NewReader(ask(true, "user:[fake-script:slow]")))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sr := wire.NewSSEReader(resp.Body, 1<<20)
	if ev, err := sr.Next(); err != nil || !strings.Contains(string(ev), `"content":"x"`) {
		t.Fatalf("first chunk %s: %v", ev, err)
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(15 * time.Second):
		t.Fatal("the handler still waits after Serve was told to stop")
	}
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Serve did not stop during the silence")
	}
	if _, err := sr.Next(); err == nil {
		t.Error("the silent stream went on after Serve stopped")
	}
}

// The scripted gap also comes before the finish chunk, so a one-chunk
// reply still waits.
func TestChunkDelayBeforeTheFinish(t *testing.T) {
	base, _ := serveScripts(t, scripted(t, `{"scripts": [{"name": "one", "replies": [{"text": "x", "chunk_delay": "300ms"}]}]}`))
	start := time.Now()
	if a := post(t, base, ask(true, "user:[fake-script:one]")); a.content != "x" || !a.done || time.Since(start) < 300*time.Millisecond {
		t.Errorf("%+v after %v, want a wait before the finish", a, time.Since(start))
	}
}

// A long scripted reply is written as it goes: the first event arrives
// though the reply is far longer than anything held at once would allow,
// and a cut after it builds nothing more.
func TestLongReplyStreams(t *testing.T) {
	long := strings.Repeat("a", 900_000)
	base, _ := serveScripts(t, scripted(t, `{"scripts": [{"name": "long", "replies": [{"text": "`+long+`", "fail_after": 1}]}]}`))
	// Built whole, the reply's 56,250 events would each carry this model:
	// some 29 GiB.
	model := strings.Repeat("m", 512<<10)
	body := `{"model":"` + model + `","stream":true,"messages":[{"role":"user","content":"[fake-script:long]"}]}`
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	a := post(t, base, body)
	runtime.ReadMemStats(&after)
	if len(a.deltas) != 1 || a.err == nil {
		t.Fatalf("got %d events (%v), want one, then the cut", len(a.deltas), a.err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 1<<30 {
		t.Errorf("serving one cut event allocated %d MiB", grew>>20)
	}
}

// A file that cannot mean what it says is refused, naming the script and
// the reply.
func TestParseScriptsRefuses(t *testing.T) {
	one := func(reply string) string {
		return `{"scripts": [{"name": "a", "replies": [` + reply + `]}]}`
	}
	const call = `{"tool_calls": [{"id": "i", "name": "n", "arguments": {}}]}`
	for _, tc := range []struct{ doc, want string }{
		{``, "not valid JSON"},
		{`{"scripts": []`, "not valid JSON"},
		{`{"scripts": []} {}`, "not valid JSON"},
		{`{}`, "no scripts"},
		{`{"scripts": [], "extra": 1}`, `unknown field "extra"`},
		{one(`{"txt": "x"}`), `unknown field "txt"`},
		{`{"scripts": [{"name": "Bad Name", "replies": [{"text": "x"}]}]}`, `"Bad Name"`},
		{`{"scripts": [{"name": "a", "replies": [{"text": "x"}]}, {"name": "a", "replies": [{"text": "y"}]}]}`, "twice"},
		{`{"scripts": [{"name": "a", "replies": []}]}`, "no replies"},
		{one(`{}`), "reply 1"},
		{one(`{"text": ""}`), "reply 1"},
		{one(`{"text": "x", "tool_calls": [{"id": "i", "name": "n", "arguments": {}}]}`), "reply 1"},
		{one(call), "last reply"},
		{one(`{"text": "x"}, {"text": "y"}`), "reply 1"},
		{one(`{"status": 429}, {"text": "y"}`), "reply 1"},
		{one(call + `, ` + call + `, {"text": "x"}`), `"i"`},
		{one(`{"tool_calls": [{"id": "", "name": "n", "arguments": {}}]}, {"text": "x"}`), "id"},
		{one(`{"tool_calls": [{"id": "i", "name": "", "arguments": {}}]}, {"text": "x"}`), "name"},
		{one(`{"tool_calls": [{"id": "i", "name": "n"}]}, {"text": "x"}`), "arguments"},
		{one(`{"tool_calls": [{"id": "i", "name": "n", "arguments": "ls"}]}, {"text": "x"}`), "arguments"},
		{one(`{"status": 200}`), "status"},
		{one(`{"status": 600}`), "status"},
		{one(`{"status": 429, "text": "x"}`), "status"},
		{one(`{"status": 429, "no_usage": true}`), "status"},
		{one(`{"text": "x", "body": {}}`), "body"},
		{one(`{"text": "x", "no_usage": true, "usage": {"prompt_tokens": 1}}`), "no_usage"},
		{one(`{"text": "x", "usage": {"prompt_tokens": -1}}`), "usage"},
		{one(`{"text": "x", "usage": {"prompt_tokens": 1, "cached_tokens": 2}}`), "usage"},
		{one(`{"text": "x", "usage": {"completion_tokens": 1, "reasoning_tokens": 2}}`), "usage"},
		{one(`{"text": "x", "usage": {"prompt_tokens": 9223372036854775807, "completion_tokens": 1}}`), "add up"},
		{one(`{"text": "x", "first_byte_delay": "soon"}`), "first_byte_delay"},
		{one(`{"text": "x", "first_byte_delay": "-1s"}`), "first_byte_delay"},
		{one(`{"text": "x", "chunk_delay": "90"}`), "chunk_delay"},
		{one(`{"text": "hello", "fail_after": 3}`), "fail_after"},
		{one(`{"text": "hello", "fail_after": -1}`), "fail_after"},
	} {
		if _, err := fakevendor.ParseScripts([]byte(tc.doc)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s\n  got  %v\n  want a refusal with %q", tc.doc, err, tc.want)
		}
	}
	// The largest usage that still has a total is accepted.
	if _, err := fakevendor.ParseScripts([]byte(one(`{"text": "x", "usage": {"prompt_tokens": 9223372036854775806, "completion_tokens": 1}}`))); err != nil {
		t.Errorf("the largest total: %v", err)
	}
	// A tool call cut part-way never completes, so it may end a script.
	if _, err := fakevendor.ParseScripts([]byte(one(`{"tool_calls": [{"id": "i", "name": "n", "arguments": {}}], "fail_after": 1}`))); err != nil {
		t.Errorf("a cut tool call as the last reply: %v", err)
	}
}
