// Package fakevendor is a scripted OpenAI-compatible model provider: the
// chat completions surface the gateway's vendor client calls
// (internal/inference/vendor), streaming and not, with usage. It is a
// plain http.Handler and imports neither testing nor net/http/httptest,
// so the carlos binary can link it: `carlos inference fake-vendor` serves
// it on loopback for a dev gateway, and vendortest wraps it for tests, so
// the two write the same bytes and cannot drift.
//
// Every zero value in a Script means "off" (preflight F9): Script{} is a
// complete stream of DefaultChunks with DefaultUsage, [DONE] and a clean
// close. The response events (the reasoning, the content chunks, then the
// tool calls) are numbered from 1; Gate and FailAfter count them.
package fakevendor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/inference/wire"
)

// BeforeHeaders, as Script.Gate, holds the request before any byte of the
// response, the status line included: the gateway's Send blocks.
const BeforeHeaders = -1

// Canary is in every vendor-written error text the fake sends: refusal
// bodies and error events. A test asserts it never reaches a client or a
// log.
const Canary = "vendortest-canary-3b9e"

// DefaultChunks is the content of a Script with neither Chunks nor
// ToolCall.
func DefaultChunks() []string { return []string{"Hello", ", world"} }

// DefaultUsage is the usage of a Script with neither Usage nor OmitUsage.
func DefaultUsage() wire.Usage {
	return wire.Usage{Prompt: 20, Cached: 5, Completion: 10, Reasoning: 3}
}

// Script is one response.
type Script struct {
	// Status 0 is 200. Any 2xx is a success with that status. 300-599 is a
	// refusal: an error body naming Canary, Retry-After and nothing else.
	Status int
	// RetryAfter is a refusal's Retry-After header, sent as written; "" is
	// none.
	RetryAfter string
	// Param is a refusal body's error.param; "" sends null.
	Param string
	// Body is a refusal's whole body, in place of the one naming Canary.
	Body []byte

	// NonStream answers one chat.completion JSON body instead of a stream.
	NonStream bool
	// Reasoning are reasoning_content deltas before the content, one event
	// each.
	Reasoning []string
	// Chunks are the content deltas, one event each. Nil (with no tool
	// call) is DefaultChunks(); an empty non-nil slice is no content.
	Chunks []string
	// ToolCall is one tool-call event after the chunks.
	ToolCall *wire.ToolCall
	// ToolCalls are tool calls as providers stream them, after ToolCall:
	// an event with the id and name, then the arguments over several.
	ToolCalls []wire.ToolCall
	// Usage nil is DefaultUsage() unless OmitUsage. A stream carries it in
	// a usage-only chunk before [DONE].
	Usage     *wire.Usage
	OmitUsage bool

	// FirstByteDelay waits before the status line, and ChunkDelay between
	// one numbered event and the next. A wait ends when the client goes
	// away, and the script is then abandoned.
	FirstByteDelay, ChunkDelay time.Duration

	// FailAfter N > 0 aborts the connection after event N: the client sees
	// N events, then io.ErrUnexpectedEOF (no finish, usage or [DONE]). For
	// NonStream it counts bytes: the first N of the body (at most all but
	// one), then the abort. 0 never fails.
	FailAfter int
	// Gate N > 0 holds the response after event N has been flushed, until
	// Release is closed: Gate 1 means the client has read the first
	// content chunk and nothing after it. BeforeHeaders holds before the
	// status line. 0, or a nil Release, is no gate. A hold also ends when
	// the client goes away (or Handler.Hold says so); the script is then
	// abandoned.
	Gate    int
	Release chan struct{}

	// ErrorEvent sends data: {"error":{...}} after the chunks and ends the
	// stream cleanly, with no finish, usage or [DONE]. For NonStream the
	// 200 body is that error object.
	ErrorEvent bool
}

// events is how many numbered events the script's stream has, counted
// without writing any.
func (s Script) events() int {
	n := len(s.Reasoning) + len(s.chunks())
	if s.ToolCall != nil {
		n++
	}
	for _, tc := range s.ToolCalls {
		n += 1 + len(pieces(tc.Arguments))
	}
	return n
}

func (s Script) callsTools() bool { return s.ToolCall != nil || len(s.ToolCalls) > 0 }

func (s Script) chunks() []string {
	if s.Chunks == nil && !s.callsTools() {
		return DefaultChunks()
	}
	return s.Chunks
}

func (s Script) refusal() bool { return s.Status >= 300 }

// Valid reports a script that cannot mean anything.
func (s Script) Valid() error {
	switch {
	case s.Status != 0 && (s.Status < 200 || s.Status > 599):
		return fmt.Errorf("vendortest: status %d is not 0 or 200-599", s.Status)
	case s.Usage != nil && s.OmitUsage:
		return errors.New("vendortest: Usage and OmitUsage both set")
	case s.FailAfter < 0:
		return errors.New("vendortest: FailAfter is negative; 0 is never")
	case s.Gate < BeforeHeaders:
		return errors.New("vendortest: Gate below BeforeHeaders")
	case s.refusal() && (s.Gate > 0 || s.FailAfter > 0):
		return errors.New("vendortest: a refusal has no events to gate or fail after")
	case s.NonStream && s.Gate > 0:
		return errors.New("vendortest: a non-stream body has no events to gate after")
	case !s.NonStream && !s.refusal() && s.FailAfter > s.events():
		return fmt.Errorf("vendortest: FailAfter %d past the last of %d events", s.FailAfter, s.events())
	case !s.NonStream && !s.refusal() && s.Gate > s.events():
		return fmt.Errorf("vendortest: Gate %d past the last of %d events", s.Gate, s.events())
	}
	return nil
}

// DefaultFor is the script for a request with none chosen: Script{} if
// body has "stream": true, else Script{NonStream: true}.
func DefaultFor(body []byte) Script {
	var req struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	return Script{NonStream: !req.Stream}
}

// Handler serves POST /v1/chat/completions. Its zero value answers every
// request with DefaultFor its body. Each hook is optional; vendortest sets
// them all. Use a Handler by pointer.
type Handler struct {
	// Next chooses a request's script from its body; nil is DefaultFor.
	Next func(body []byte) Script
	// Received sees each request once its body is read, before any hold,
	// with the id it is answered with (X-Request-Id).
	Received func(id string, r *http.Request, body []byte)
	// Hold waits at a script's gate; false abandons the script. nil waits
	// for Release to close or the request to end.
	Hold func(r *http.Request, s Script, id string) bool
	// Done marks a request's script as run to its end: its last byte
	// written, or, for FailAfter, just before the abort.
	Done func(r *http.Request, id string)
	// Unexpected sees a request other than POST /v1/chat/completions,
	// before its 404.
	Unexpected func(r *http.Request)

	seq atomic.Int64
}

// maxBody bounds a request body ServeHTTP reads.
const maxBody = 16 << 20

// ServeHTTP answers one request with its script.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := fmt.Sprintf("vreq-%d", h.seq.Add(1))
	// A loopback client is still any local user: the body is bounded
	// (maxBody), far above any request the gateway relays.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		http.Error(w, "request body over 16 MiB", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		return // the client left mid-body
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
		if h.Unexpected != nil {
			h.Unexpected(r)
		}
		http.NotFound(w, r)
		return
	}
	if h.Received != nil {
		h.Received(id, r, body)
	}

	s := h.next(body)
	gated := s.Gate != 0 && s.Release != nil
	if gated && s.Gate == BeforeHeaders && !h.hold(r, s, id) {
		return
	}
	if !wait(r, s.FirstByteDelay) {
		return
	}
	w.Header().Set("X-Request-Id", id)
	model := modelOf(body)
	var ok bool
	switch {
	case s.refusal():
		ok = writeRefusal(w, s)
	case s.NonStream:
		ok = h.writeNonStream(w, r, s, model, id)
	default:
		ok = h.writeStream(w, r, s, model, id, gated)
	}
	if ok {
		h.done(r, id)
	}
}

func (h *Handler) next(body []byte) Script {
	if h.Next != nil {
		return h.Next(body)
	}
	return DefaultFor(body)
}

func (h *Handler) hold(r *http.Request, s Script, id string) bool {
	if h.Hold != nil {
		return h.Hold(r, s, id)
	}
	select {
	case <-s.Release:
		return true
	case <-r.Context().Done():
		return false
	}
}

// wait is d, or false if the client went away first.
func wait(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.Context().Done():
		return false
	}
}

func (h *Handler) done(r *http.Request, id string) {
	if h.Done != nil {
		h.Done(r, id)
	}
}

func modelOf(body []byte) string {
	var req struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &req) != nil || req.Model == "" {
		return "vendortest-model"
	}
	return req.Model
}

// writeRefusal writes the refusal; false means a write failed.
func writeRefusal(w http.ResponseWriter, s Script) bool {
	if s.RetryAfter != "" {
		w.Header().Set("Retry-After", s.RetryAfter)
	}
	var param any
	if s.Param != "" {
		param = s.Param
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": "scripted refusal " + Canary, "type": "invalid_request_error", "param": param, "code": nil,
	}})
	if s.Body != nil {
		b = s.Body
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(s.Status)
	_, err := w.Write(b)
	return err == nil
}

// writeNonStream writes the body; false means a write failed and the
// script is abandoned. For FailAfter it writes the scripted part, marks
// the script done and aborts the connection; it does not return.
func (h *Handler) writeNonStream(w http.ResponseWriter, r *http.Request, s Script, model, id string) bool {
	var b []byte
	if s.ErrorEvent {
		b = errorObject()
	} else {
		b = completion(s, model, id)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status(s))
	if s.FailAfter > 0 {
		if _, err := w.Write(b[:min(s.FailAfter, len(b)-1)]); err != nil {
			return false
		}
		if http.NewResponseController(w).Flush() != nil {
			return false
		}
		h.done(r, id)
		panic(http.ErrAbortHandler)
	}
	_, err := w.Write(b)
	return err == nil
}

func status(s Script) int {
	if s.Status == 0 {
		return http.StatusOK
	}
	return s.Status
}

// writeStream writes the events, holding at the gate and aborting at
// FailAfter. false means the script was abandoned: the client left or the
// hold ended without a release.
func (h *Handler) writeStream(w http.ResponseWriter, r *http.Request, s Script, model, id string, gated bool) bool {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status(s))
	if rc.Flush() != nil {
		return false
	}
	sent := 0
	send := func(data []byte) bool {
		sent++
		_, err := fmt.Fprintf(w, "data: %s\n\n", data)
		return err == nil && rc.Flush() == nil
	}
	// paced is send after ChunkDelay, unless nothing has been sent: the
	// gap between chunks, and before the finish chunk.
	paced := func(data []byte) bool {
		if sent > 0 && !wait(r, s.ChunkDelay) {
			return false
		}
		return send(data)
	}
	// Each event is built as it is sent, so a long reply is never held
	// whole, and nothing is built past a cut or a client that left.
	ok := eachEvent(s, model, id, func(n int, ev []byte) bool {
		if !paced(ev) {
			return false
		}
		if gated && s.Gate == n && !h.hold(r, s, id) {
			return false
		}
		if s.FailAfter == n {
			h.done(r, id)
			panic(http.ErrAbortHandler)
		}
		return true
	})
	if !ok {
		return false
	}
	if s.ErrorEvent {
		return send(errorObject())
	}
	finish := "stop"
	if s.callsTools() {
		finish = "tool_calls"
	}
	if !paced(chunk(model, id, map[string]any{}, finish)) {
		return false
	}
	if u := usage(s); u != nil {
		b, _ := json.Marshal(chunkBody{ID: "chatcmpl-" + id, Object: "chat.completion.chunk", Model: model, Choices: []chunkChoice{}, Usage: u})
		if !send(b) {
			return false
		}
	}
	return send([]byte("[DONE]"))
}

type chunkChoice struct {
	Index        int     `json:"index"`
	Delta        any     `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

type chunkBody struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []chunkChoice `json:"choices"`
	Usage   *usageBody    `json:"usage,omitempty"`
}

func chunk(model, id string, delta any, finish string) []byte {
	c := chunkChoice{Delta: delta}
	if finish != "" {
		c.FinishReason = &finish
	}
	b, _ := json.Marshal(chunkBody{ID: "chatcmpl-" + id, Object: "chat.completion.chunk", Model: model, Choices: []chunkChoice{c}})
	return b
}

// eachEvent calls fn with each numbered event in turn, from 1: the
// reasoning, the content chunks, then the tool calls, the first naming the
// assistant role. It stops, false, as soon as fn returns false.
func eachEvent(s Script, model, id string, fn func(n int, ev []byte) bool) bool {
	n := 0
	emit := func(delta map[string]any) bool {
		if n == 0 {
			delta["role"] = "assistant"
		}
		n++
		return fn(n, chunk(model, id, delta, ""))
	}
	for _, c := range s.Reasoning {
		if !emit(map[string]any{"reasoning_content": c}) {
			return false
		}
	}
	for _, c := range s.chunks() {
		if !emit(map[string]any{"content": c}) {
			return false
		}
	}
	call := func(v map[string]any) bool { return emit(map[string]any{"tool_calls": []any{v}}) }
	index := 0
	if tc := s.ToolCall; tc != nil {
		if !call(toolCall(index, *tc, tc.Arguments)) {
			return false
		}
		index++
	}
	for _, tc := range s.ToolCalls {
		if !call(toolCall(index, tc, "")) {
			return false
		}
		for _, p := range pieces(tc.Arguments) {
			if !call(map[string]any{"index": index, "function": map[string]any{"arguments": p}}) {
				return false
			}
		}
		index++
	}
	return true
}

// toolCall is a tool call's first delta, carrying args.
func toolCall(index int, tc wire.ToolCall, args string) map[string]any {
	return map[string]any{
		"index": index, "id": tc.ID, "type": "function",
		"function": map[string]any{"name": tc.Name, "arguments": args},
	}
}

type usageBody struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	TotalTokens         int64 `json:"total_tokens"`
	PromptTokensDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func usage(s Script) *usageBody {
	if s.OmitUsage {
		return nil
	}
	u := DefaultUsage()
	if s.Usage != nil {
		u = *s.Usage
	}
	b := &usageBody{PromptTokens: u.Prompt, CompletionTokens: u.Completion, TotalTokens: u.Prompt + u.Completion}
	b.PromptTokensDetails.CachedTokens = u.Cached
	b.CompletionTokensDetails.ReasoningTokens = u.Reasoning
	return b
}

func completion(s Script, model, id string) []byte {
	msg := map[string]any{"role": "assistant", "content": nil}
	if cs := s.chunks(); len(cs) > 0 {
		msg["content"] = strings.Join(cs, "")
	}
	if len(s.Reasoning) > 0 {
		msg["reasoning_content"] = strings.Join(s.Reasoning, "")
	}
	finish := "stop"
	if s.callsTools() {
		finish = "tool_calls"
		calls := s.ToolCalls
		if s.ToolCall != nil {
			calls = append([]wire.ToolCall{*s.ToolCall}, calls...)
		}
		var out []any
		for _, tc := range calls {
			out = append(out, map[string]any{
				"id": tc.ID, "type": "function",
				"function": map[string]any{"name": tc.Name, "arguments": tc.Arguments},
			})
		}
		msg["tool_calls"] = out
	}
	body := map[string]any{
		"id": "chatcmpl-" + id, "object": "chat.completion", "created": 0, "model": model,
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
	}
	if u := usage(s); u != nil {
		body["usage"] = u
	}
	b, _ := json.Marshal(body)
	return b
}

func errorObject() []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": "scripted failure " + Canary, "type": "server_error", "code": "vendortest",
	}})
	return b
}
