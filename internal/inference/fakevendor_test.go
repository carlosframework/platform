package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
)

// The dev fake vendor, served as carlos inference fake-vendor serves it
// (fakevendor.Listen and Serve on a loopback port), behind the real
// gateway through the real vendor client over plain http: a stream
// arrives whole under the alias, with the fake's usage, and a plain
// request answers 200 with its usage; both settle on the fake's figures.
func TestGatewayAgainstFakeVendor(t *testing.T) {
	rs := newFakeVendorServer(t, nil)

	s := rs.startStream(rs.key, streamBody(true))
	var content strings.Builder
	var usage *struct {
		Prompt     int64 `json:"prompt_tokens"`
		Completion int64 `json:"completion_tokens"`
	}
	for _, ev := range s.wantCleanEnd(t) {
		if string(ev) == "[DONE]" {
			continue
		}
		var c struct {
			Model   string
			Choices []struct{ Delta struct{ Content string } }
			Usage   *struct {
				Prompt     int64 `json:"prompt_tokens"`
				Completion int64 `json:"completion_tokens"`
			}
		}
		if err := json.Unmarshal(ev, &c); err != nil || c.Model != "fast" {
			t.Fatalf("event %s: %v, want a chunk under the alias fast", ev, err)
		}
		for _, ch := range c.Choices {
			content.WriteString(ch.Delta.Content)
		}
		if c.Usage != nil {
			usage = c.Usage
		}
	}
	du := fakevendor.DefaultUsage()
	if content.String() != strings.Join(fakevendor.DefaultChunks(), "") || usage == nil ||
		usage.Prompt != du.Prompt || usage.Completion != du.Completion {
		t.Fatalf("stream content %q usage %+v, want %q and the fake's usage", content.String(), usage, strings.Join(fakevendor.DefaultChunks(), ""))
	}

	r := rs.post(rs.key, chatBody("fast", ""))
	wantOK(t, r)
	var body struct {
		Usage *struct {
			Prompt int64 `json:"prompt_tokens"`
		}
	}
	if err := json.Unmarshal(r.body, &body); err != nil || body.Usage == nil || body.Usage.Prompt != du.Prompt {
		t.Fatalf("plain body %s: %v, want the fake's usage", r.body, err)
	}
	rs.quiesce()
	all := rs.settlements()
	if len(all) != 2 {
		t.Fatalf("%d settlements, want 2", len(all))
	}
	for _, st := range all {
		wantUsage75(t, st)
	}
	if got := rs.available("acme"); got != startBalance-2*75 {
		t.Fatalf("available %d, want %d", got, startBalance-2*75)
	}
}

// newFakeVendorServer is a relay server whose vendor is the dev fake,
// served with scripts as the command serves it.
func newFakeVendorServer(t *testing.T, scripts *fakevendor.Scripts) *relayServer {
	t.Helper()
	ln, err := fakevendor.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- fakevendor.Serve(ctx, ln, scripts) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	v, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: "http://" + ln.Addr().String() + "/v1", Key: func() string { return "dev" }})
	if err != nil {
		t.Fatal(err)
	}
	return newRelayServer(t, relayConfig(func(c *Config) { c.Vendors["v"] = v }))
}

// scriptedBody is a streaming request on fast whose first user message
// marks script, with results tool results after it.
func scriptedBody(script string, results int) string {
	msgs := []map[string]any{{"role": "user", "content": "[fake-script:" + script + "] go"}}
	for i := range results {
		id := fmt.Sprintf("c%d", i)
		msgs = append(msgs,
			map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": id, "type": "function", "function": map[string]any{"name": "bash", "arguments": "{}"},
			}}},
			map[string]any{"role": "tool", "tool_call_id": id, "content": "ok"})
	}
	b, _ := json.Marshal(map[string]any{
		"model": "fast", "stream": true, "stream_options": map[string]any{"include_usage": true}, "messages": msgs,
	})
	return string(b)
}

// Two tasks at once, each on its own grant, get their own script's replies
// in order, and each grant is charged the sum of its scripted usage.
func TestScriptedTasksThroughTheGateway(t *testing.T) {
	scripts, err := fakevendor.ParseScripts([]byte(`{"scripts": [
	  {"name": "one", "replies": [
	    {"tool_calls": [{"id": "a1", "name": "edit", "arguments": {"path": "one.txt"}}], "usage": {"prompt_tokens": 100, "cached_tokens": 40, "completion_tokens": 20}},
	    {"tool_calls": [{"id": "a2", "name": "bash", "arguments": {"command": "cat one.txt"}}], "usage": {"prompt_tokens": 200, "completion_tokens": 10}},
	    {"text": "one done", "usage": {"prompt_tokens": 300, "completion_tokens": 5}}]},
	  {"name": "two", "replies": [
	    {"tool_calls": [{"id": "b1", "name": "bash", "arguments": {"command": "ls"}}], "usage": {"prompt_tokens": 10, "completion_tokens": 1}},
	    {"tool_calls": [{"id": "b2", "name": "edit", "arguments": {"path": "two.txt"}}], "usage": {"prompt_tokens": 20, "completion_tokens": 2}},
	    {"text": "two done", "usage": {"prompt_tokens": 30, "completion_tokens": 3}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	rs := newFakeVendorServer(t, scripts)
	// Prices per token, in micros: input 2, cached input 1, output 4.
	tasks := []struct {
		script string
		want   []string
		spent  string
	}{
		{"one", []string{`"name":"edit"`, `"name":"bash"`, "one done"}, "0.001300"},
		{"two", []string{`"name":"bash"`, `"name":"edit"`, "two done"}, "0.000144"},
	}
	var wg sync.WaitGroup
	grants := make([]minted, len(tasks))
	for i := range tasks {
		grants[i] = rs.mint(rs.key, `{"cap":"1.00"}`)
	}
	for i, task := range tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n, want := range task.want {
				// The text comes in pieces: join the content, keep the rest.
				r := rs.post(grants[i].Token, scriptedBody(task.script, n))
				var text strings.Builder
				for _, line := range strings.Split(string(r.body), "\n") {
					var c struct {
						Choices []struct{ Delta struct{ Content string } }
					}
					if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &c) == nil && len(c.Choices) == 1 {
						text.WriteString(c.Choices[0].Delta.Content)
					}
				}
				if r.status != 200 || !strings.Contains(string(r.body), want) && text.String() != want {
					t.Errorf("%s, request %d: %d %s, want %s", task.script, n+1, r.status, r.body, want)
				}
			}
		}()
	}
	wg.Wait()
	rs.quiesce()
	for i, task := range tasks {
		if v := rs.grantView(rs.key, grants[i].Grant); v["spent"] != task.spent || v["held"] != "0.000000" {
			t.Errorf("%s: spent %v held %v, want %s and nothing held", task.script, v["spent"], v["held"], task.spent)
		}
	}
}

// What each scripted fault costs (§8.4, §8.5, §8.6).
func TestScriptedFaultCharges(t *testing.T) {
	scripts, err := fakevendor.ParseScripts([]byte(`{"scripts": [
	  {"name": "busy", "replies": [{"status": 429}]},
	  {"name": "cut", "replies": [{"text": "Half of this", "fail_after": 1}]},
	  {"name": "unmetered", "replies": [{"text": "Free?", "no_usage": true}]},
	  {"name": "silent", "replies": [{"text": "Too late", "first_byte_delay": "90s"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		script, reason string
		atHold         bool
	}{
		{"busy", store.ReasonVendorRefused, false},
		{"cut", store.ReasonVendorError, true},
		{"unmetered", store.ReasonNoUsage, true},
		{"silent", store.ReasonVendorRefused, false},
	} {
		t.Run(tc.script, func(t *testing.T) {
			rs := newFakeVendorServer(t, scripts)
			ch := rs.postAsync(rs.key, scriptedBody(tc.script, 0))
			if tc.script == "silent" {
				rs.clock.advanceTo(t, DefaultFirstByte)
			}
			recv(t, ch, "the response")
			rs.quiesce()
			st := rs.settledOnly()
			if tc.atHold {
				wantAtHold(t, st, tc.reason)
			} else if st.Reason != tc.reason || st.Charge != 0 {
				t.Errorf("settled %s charge %d, want %s at 0", st.Reason, st.Charge, tc.reason)
			}
		})
	}
}
