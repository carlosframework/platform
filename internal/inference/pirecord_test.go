package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/wire"
)

// ---- §17: recording Pi's request bodies (Task 15a) ----

// piRecordedTurns are §17's turns, in the order TestRecordPi drives Pi and
// so in the order the recorder numbers the bodies: <n>.json is
// piRecordedTurns[n-1] + ".json" in testdata/pi/recorded/.
var piRecordedTurns = []string{"plain", "tools-request", "tools-result", "reasoning", "reasoning-echo"}

// piModelsJSON is the models.json §2.2 publishes, with the recorder as the
// base URL. Pi reads apiKey as a literal; the recorder never logs it.
func piModelsJSON(baseURL string) string {
	return `{
  "providers": {
    "carlos": {
      "baseUrl": "` + baseURL + `",
      "api": "openai-completions",
      "apiKey": "recorder",
      "compat": {
        "supportsDeveloperRole": false,
        "maxTokensField": "max_completion_tokens",
        "thinkingFormat": "openai"
      },
      "models": [
        {"id": "fast", "input": ["text"], "compat": {"supportsReasoningEffort": false}},
        {"id": "think", "reasoning": true, "input": ["text"], "compat": {"supportsReasoningEffort": true}}
      ]
    }
  }
}
`
}

// piRecorder is the stand-in vendor Pi talks to. It saves each request
// body verbatim as <dir>/<n>.json and answers with a scripted stream. It
// reads no header, so it logs none, the bearer included.
type piRecorder struct {
	t   *testing.T
	dir string

	mu sync.Mutex
	n  int
}

func (p *piRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		p.t.Errorf("Pi asked for %s %s; the recorder serves only POST /chat/completions", r.Method, r.URL.Path)
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		p.t.Errorf("reading Pi's body: %v", err)
		http.Error(w, "read", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	p.n++
	n := p.n
	p.mu.Unlock()
	if err := os.WriteFile(filepath.Join(p.dir, fmt.Sprintf("%d.json", n)), body, 0o644); err != nil {
		p.t.Errorf("saving body %d: %v", n, err)
	}
	script := piScript(body)
	p.t.Logf("body %d: %d bytes, answered with %s", n, len(body), script)

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, chunk := range piChunks(script) {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", chunk); err != nil {
			p.t.Errorf("answering body %d: %v", n, err)
			return
		}
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

// piScript picks the answer from what the body asks: after a tool result,
// text; with tools on offer, a read of a.txt; on think, reasoning then
// text; otherwise text.
func piScript(body []byte) string {
	var req struct {
		Model    string            `json:"model"`
		Tools    []json.RawMessage `json:"tools"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &req)
	switch {
	case len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Role == "tool":
		return "text"
	case len(req.Tools) > 0:
		return "tool-call"
	case req.Model == "think":
		return "reasoning"
	}
	return "text"
}

// piChunks is a scripted chat.completion.chunk stream: the script's
// deltas, a finish, and a usage chunk with no choices.
func piChunks(script string) []string {
	chunk := func(choice string) string {
		return `{"id":"chatcmpl-rec","object":"chat.completion.chunk","created":1764547200,"model":"recorder","choices":[` + choice + `]}`
	}
	delta := func(d string) string { return chunk(`{"index":0,"delta":` + d + `,"finish_reason":null}`) }
	finish := func(reason string) string { return chunk(`{"index":0,"delta":{},"finish_reason":"` + reason + `"}`) }
	usage := `{"id":"chatcmpl-rec","object":"chat.completion.chunk","created":1764547200,"model":"recorder","choices":[],` +
		`"usage":{"prompt_tokens":120,"completion_tokens":12,"total_tokens":132}}`
	switch script {
	case "tool-call":
		return []string{
			delta(`{"role":"assistant","content":null,"tool_calls":[{"index":0,"id":"call_rec_1","type":"function","function":{"name":"read","arguments":""}}]}`),
			delta(`{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"a.txt\"}"}}]}`),
			finish("tool_calls"),
			usage,
		}
	case "reasoning":
		return []string{
			delta(`{"role":"assistant","content":null,"reasoning_content":"Two plus two is four."}`),
			delta(`{"content":"4"}`),
			finish("stop"),
			usage,
		}
	}
	return []string{
		delta(`{"role":"assistant","content":"Hello."}`),
		finish("stop"),
		usage,
	}
}

// TestRecordPi records §17's request bodies from a real Pi. It runs only
// with CARLOS_PI_RECORD_DIR (where <n>.json and models.json go) and
// CARLOS_PI_CLI (the installed pi-coding-agent's dist/bundle/cli.js, run
// with node). Pi's home and agent directory are scratch, so no Pi
// configuration of the operator's is read or written, and Pi gets no
// environment beyond PATH. The recorded bodies go to testdata/pi/recorded/
// by hand, renamed per piRecordedTurns; PROVENANCE says how.
func TestRecordPi(t *testing.T) {
	dir := os.Getenv("CARLOS_PI_RECORD_DIR")
	if dir == "" {
		t.Skip("set CARLOS_PI_RECORD_DIR and CARLOS_PI_CLI to record Pi's request bodies (Task 15a)")
	}
	cli := os.Getenv("CARLOS_PI_CLI")
	if cli == "" {
		t.Fatal("CARLOS_PI_RECORD_DIR is set but CARLOS_PI_CLI is not")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if old, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(old) > 0 {
		t.Fatalf("%s already holds %d bodies; record into an empty directory", dir, len(old))
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rec := &piRecorder{t: t, dir: dir}
	srv := &http.Server{Handler: rec, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		<-served
	})
	baseURL := "http://" + ln.Addr().String() + "/v1"

	scratch := t.TempDir()
	home, agent, work := filepath.Join(scratch, "home"), filepath.Join(scratch, "agent"), filepath.Join(scratch, "work")
	for _, d := range []string{home, agent, work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	models := piModelsJSON(baseURL)
	for _, p := range []string{filepath.Join(agent, "models.json"), filepath.Join(dir, "models.json")} {
		if err := os.WriteFile(p, []byte(models), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("hello from a.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Nothing Pi would load beyond models.json: no context files (a parent
	// directory may hold someone's AGENTS.md), skills, extensions, MCP,
	// prompt templates or themes, and no network but the recorder.
	common := []string{"--print", "--offline", "--no-context-files", "--no-skills", "--no-extensions",
		"--no-mcp", "--no-prompt-templates", "--no-themes"}
	runs := []struct {
		name string
		args []string
	}{
		{"plain", []string{"--no-session", "--model", "carlos/fast", "--no-tools", "Say hello."}},
		{"tools", []string{"--no-session", "--model", "carlos/fast", "--tools", "read", "What does a.txt say?"}},
		{"reasoning", []string{"--model", "carlos/think", "--thinking", "medium", "--no-tools", "What is 2+2?"}},
		{"reasoning echo", []string{"--continue", "--model", "carlos/think", "--thinking", "medium", "--no-tools", "And doubled?"}},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	for _, run := range runs {
		cmd := exec.CommandContext(ctx, "node", append([]string{cli}, slices.Concat(common, run.args)...)...)
		cmd.Dir = work
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + home,
			"PI_CODING_AGENT_DIR=" + agent,
			"PI_OFFLINE=1",
			"TERM=dumb",
		}
		out, err := cmd.CombinedOutput()
		t.Logf("pi %s: %s", run.name, out)
		if err != nil {
			t.Fatalf("pi %s: %v", run.name, err)
		}
	}

	rec.mu.Lock()
	n := rec.n
	rec.mu.Unlock()
	if n != len(piRecordedTurns) {
		t.Fatalf("Pi sent %d bodies, want %d (%v)", n, len(piRecordedTurns), piRecordedTurns)
	}
	for i, name := range piRecordedTurns {
		t.Logf("%d.json -> testdata/pi/recorded/%s.json", i+1, name)
	}
}

// TestPiRecordedTurns: recorded/ holds the five bodies, each carrying what
// §17 pins: store false and stream_options with include_usage on every
// streamed body, the cap as max_completion_tokens, system and never
// developer, tool_calls on an assistant turn with "content": null,
// reasoning_effort on think, and an echoed reasoning_content.
func TestPiRecordedTurns(t *testing.T) {
	dir := filepath.Join(piDir, "recorded")
	bodies := map[string]map[string]json.RawMessage{}
	raws := map[string][]byte{}
	for _, name := range piRecordedTurns {
		b, err := os.ReadFile(filepath.Join(dir, name+".json"))
		if err != nil {
			t.Fatalf("recorded/%s.json: %v", name, err)
		}
		raws[name], bodies[name] = b, jsonObject(t, name, b)
	}
	if files := piFixtures(t, dir); len(files) != len(piRecordedTurns) {
		t.Errorf("recorded/ holds %d bodies, want exactly %v", len(files), piRecordedTurns)
	}

	for _, name := range piRecordedTurns {
		o := bodies[name]
		if string(o["stream"]) != "true" {
			t.Errorf("%s: stream %s, want true", name, o["stream"])
		}
		var so struct {
			IncludeUsage *bool `json:"include_usage"`
		}
		if err := json.Unmarshal(o["stream_options"], &so); err != nil || so.IncludeUsage == nil || !*so.IncludeUsage {
			t.Errorf("%s: stream_options %s, want include_usage true", name, o["stream_options"])
		}
		if string(o["store"]) != "false" {
			t.Errorf("%s: store %s, want false", name, o["store"])
		}
		if o["max_completion_tokens"] == nil || o["max_tokens"] != nil {
			t.Errorf("%s: max_completion_tokens %s, max_tokens %s; want the first only", name, o["max_completion_tokens"], o["max_tokens"])
		}
		wantModel, wantEffort := "fast", ""
		if strings.HasPrefix(name, "reasoning") {
			wantModel, wantEffort = "think", "medium"
		}
		if got := jsonString(o["model"]); got != wantModel {
			t.Errorf("%s: model %q, want %q", name, got, wantModel)
		}
		if got := jsonString(o["reasoning_effort"]); got != wantEffort {
			t.Errorf("%s: reasoning_effort %q, want %q", name, got, wantEffort)
		}
		if (o["tools"] != nil) != strings.HasPrefix(name, "tools") {
			t.Errorf("%s: tools %s", name, o["tools"])
		}
		ms := messagesOf(t, name, o)
		if len(ms) == 0 || jsonString(ms[0]["role"]) != "system" {
			t.Errorf("%s: first message %v, want the system prompt", name, ms)
		}
		for i, m := range ms {
			if jsonString(m["role"]) == "developer" {
				t.Errorf("%s: messages[%d] is developer; supportsDeveloperRole false sends system", name, i)
			}
		}
	}

	// The tool call and its result: the assistant turn keeps "content":
	// null beside tool_calls, and exactly one tool message after it answers
	// that id with what the read returned. Checked in the fixture, in the
	// parsed request and in the body the vendor receives, so a fixture that
	// loses its tool result fails here.
	wantPiToolResult(t, "tools-result", raws["tools-result"])

	// The follow-up on think echoes the reasoning the vendor streamed.
	echoed := false
	for _, m := range messagesOf(t, "reasoning-echo", bodies["reasoning-echo"]) {
		if jsonString(m["role"]) == "assistant" && jsonString(m["reasoning_content"]) != "" {
			echoed = true
		}
	}
	if !echoed {
		t.Error("reasoning-echo has no assistant turn echoing reasoning_content")
	}
}

// piToolResult is what the recorder's read of a.txt returned to Pi.
const piToolResult = "hello from a.txt\n"

// wantPiToolResult checks the tools-result body three ways: as recorded,
// as wire.Parse reads it, and as the gateway forwards it upstream. Each
// must hold one assistant turn with one tool call and "content": null,
// then exactly one tool message carrying that call's id and piToolResult.
func wantPiToolResult(t *testing.T, name string, raw []byte) {
	t.Helper()
	o := jsonObject(t, name, raw)
	callID := wantToolTurns(t, name+" (recorded)", messagesOf(t, name, o), true)
	if callID == "" {
		return
	}

	req, err := wire.Parse(raw)
	if err != nil {
		t.Fatalf("%s: parse: %v", name, err)
	}
	tools := 0
	for i, m := range req.Messages {
		if m.Role != "tool" {
			continue
		}
		tools++
		if m.ToolCallID != callID || m.Content == nil || m.Content.Text == nil || *m.Content.Text != piToolResult {
			t.Errorf("%s (parsed) messages[%d]: tool_call_id %q content %+v, want %q and %q", name, i, m.ToolCallID, m.Content, callID, piToolResult)
		}
	}
	if tools != 1 {
		t.Errorf("%s (parsed): %d tool messages, want 1", name, tools)
	}

	rs := newPiServer(t, piCaps[0].caps)
	r := rs.post(rs.key, string(raw))
	wantOK(t, r)
	rs.quiesce()
	reqs := rs.fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%s: the fake recorded %d requests, want 1", name, len(reqs))
	}
	up := jsonObject(t, name+" (forwarded)", reqs[0].Body)
	if got := wantToolTurns(t, name+" (forwarded)", messagesOf(t, name+" (forwarded)", up), false); got != callID {
		t.Errorf("%s (forwarded): tool call id %q, want %q", name, got, callID)
	}
}

// wantToolTurns finds the one assistant turn with one tool call and
// returns its id, requiring exactly one tool message after it with that
// id and piToolResult. nullContent: the assistant turn's content must be
// present and null (Pi's shape; upstream, null or absent both pass the
// conformance test's own check).
func wantToolTurns(t *testing.T, what string, ms []map[string]json.RawMessage, nullContent bool) string {
	t.Helper()
	callID, callAt := "", -1
	tools := 0
	for i, m := range ms {
		switch jsonString(m["role"]) {
		case "assistant":
			if m["tool_calls"] == nil {
				continue
			}
			var calls []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(m["tool_calls"], &calls); err != nil || len(calls) != 1 || calls[0].ID == "" {
				t.Errorf("%s messages[%d]: tool_calls %s, want one call with an id", what, i, m["tool_calls"])
				return ""
			}
			if callID != "" {
				t.Errorf("%s messages[%d]: a second assistant turn with tool_calls", what, i)
			}
			if nullContent && !isNull(m["content"]) {
				t.Errorf("%s messages[%d]: content %s, want present and null", what, i, m["content"])
			}
			callID, callAt = calls[0].ID, i
		case "tool":
			tools++
			if callAt < 0 || i < callAt {
				t.Errorf("%s messages[%d]: a tool message before the assistant's tool call", what, i)
			}
			if got := jsonString(m["tool_call_id"]); got != callID {
				t.Errorf("%s messages[%d]: tool_call_id %q, want %q", what, i, got, callID)
			}
			if got := jsonString(m["content"]); got != piToolResult {
				t.Errorf("%s messages[%d]: content %q, want %q", what, i, got, piToolResult)
			}
		}
	}
	if callID == "" {
		t.Errorf("%s: no assistant turn with tool_calls", what)
	}
	if tools != 1 {
		t.Errorf("%s: %d tool messages, want exactly 1 answering %q", what, tools, callID)
	}
	return callID
}
