package summarise

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func noopSleep(time.Duration) {}

// okResponse builds a 200 OK /v1/messages response carrying one text block.
func okResponse(text string) *http.Response {
	body := fmt.Sprintf(`{"content":[{"type":"text","text":%s}]}`, mustJSONString(text))
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func mustJSONString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func statusResponse(code int, header http.Header, body string) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{
		StatusCode: code,
		Status:     fmt.Sprintf("%d", code),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestHaikuRequestShape(t *testing.T) {
	var got *http.Request
	var bodyBytes []byte
	h := &Haiku{
		APIKey: "sk-ant-test-key",
		Sleep:  noopSleep,
		Do: func(req *http.Request) (*http.Response, error) {
			got = req
			b, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("reading request body: %v", err)
			}
			bodyBytes = b
			return okResponse("a test summary"), nil
		},
	}

	if _, err := h.Session(context.Background(), []string{"do the thing"}); err != nil {
		t.Fatalf("Session: %v", err)
	}

	if got.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", got.Method)
	}
	if got.URL.String() != Endpoint {
		t.Errorf("url = %s, want %s", got.URL.String(), Endpoint)
	}
	if v := got.Header.Get("x-api-key"); v != "sk-ant-test-key" {
		t.Errorf("x-api-key = %q, want sk-ant-test-key", v)
	}
	if v := got.Header.Get("anthropic-version"); v != APIVersion {
		t.Errorf("anthropic-version = %q, want %q", v, APIVersion)
	}
	if v := got.Header.Get("content-type"); v != "application/json" {
		t.Errorf("content-type = %q, want application/json", v)
	}

	var payload struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Messages  []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		t.Fatalf("decoding request body: %v\nbody: %s", err, bodyBytes)
	}
	if payload.Model != Model {
		t.Errorf("model = %q, want %q", payload.Model, Model)
	}
	if payload.MaxTokens != SummaryTokens {
		t.Errorf("max_tokens = %d, want %d", payload.MaxTokens, SummaryTokens)
	}
	if len(payload.Messages) != 1 {
		t.Fatalf("messages = %+v, want exactly one", payload.Messages)
	}
	if payload.Messages[0].Role != "user" {
		t.Errorf("messages[0].role = %q, want user", payload.Messages[0].Role)
	}
	if !strings.Contains(payload.Messages[0].Content, "do the thing") {
		t.Errorf("messages[0].content missing the prompt text: %q", payload.Messages[0].Content)
	}
}

func TestHaikuModelIDHasNoDateSuffix(t *testing.T) {
	if Model != "claude-haiku-4-5" {
		t.Fatalf("Model = %q, want claude-haiku-4-5", Model)
	}
	// A date suffix looks like -20250101 (an 8-digit run); the bare id's own
	// "-4-5" version digits must not be mistaken for one.
	if strings.Contains(Model, "-2025") || strings.Contains(Model, "-2026") {
		t.Fatalf("Model %q looks like it carries a date suffix", Model)
	}
}

func TestHaikuReadsFirstTextBlock(t *testing.T) {
	h := &Haiku{
		APIKey: "k",
		Sleep:  noopSleep,
		Do: func(req *http.Request) (*http.Response, error) {
			body := `{"content":[` +
				`{"type":"tool_use","text":"ignored"},` +
				`{"type":"text","text":"first summary line"},` +
				`{"type":"text","text":"second, also ignored"}` +
				`]}`
			return statusResponse(http.StatusOK, nil, body), nil
		},
	}
	got, err := h.Session(context.Background(), []string{"x"})
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got != "first summary line" {
		t.Fatalf("got %q, want %q", got, "first summary line")
	}
}

func TestHaikuRetriesOn429HonouringRetryAfter(t *testing.T) {
	var calls int
	var slept []time.Duration
	h := &Haiku{
		APIKey: "k",
		Sleep:  func(d time.Duration) { slept = append(slept, d) },
		Do: func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				hdr := http.Header{}
				hdr.Set("Retry-After", "2")
				return statusResponse(http.StatusTooManyRequests, hdr, `{"error":"rate limited"}`), nil
			}
			return okResponse("ok after retry"), nil
		},
	}
	got, err := h.Session(context.Background(), []string{"x"})
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got != "ok after retry" {
		t.Fatalf("got %q, want %q", got, "ok after retry")
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if len(slept) != 1 || slept[0] != 2*time.Second {
		t.Fatalf("slept = %v, want [2s] (Retry-After honoured)", slept)
	}
}

func TestHaikuRetriesOn529(t *testing.T) {
	var calls int
	var slept []time.Duration
	h := &Haiku{
		APIKey: "k",
		Sleep:  func(d time.Duration) { slept = append(slept, d) },
		Do: func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return statusResponse(529, nil, `{"error":"overloaded"}`), nil
			}
			return okResponse("recovered"), nil
		},
	}
	got, err := h.Session(context.Background(), []string{"x"})
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got != "recovered" {
		t.Fatalf("got %q, want %q", got, "recovered")
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if len(slept) != 1 || slept[0] != 1*time.Second {
		t.Fatalf("slept = %v, want [1s] (exponential backoff, no Retry-After)", slept)
	}
}

func TestHaikuDoesNotRetryOn400(t *testing.T) {
	var calls int
	h := &Haiku{
		APIKey: "k",
		Sleep:  func(time.Duration) { t.Fatal("must not sleep on a non-retryable status") },
		Do: func(req *http.Request) (*http.Response, error) {
			calls++
			return statusResponse(http.StatusBadRequest, nil, `{"error":"bad request"}`), nil
		},
	}
	if _, err := h.Session(context.Background(), []string{"x"}); err == nil {
		t.Fatal("want an error for a 400 response")
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 — a 400 fails that item only, it does not retry", calls)
	}
}

func TestHaikuGivesUpAfterMaxRetries(t *testing.T) {
	var calls int
	h := &Haiku{
		APIKey: "k",
		Sleep:  noopSleep,
		Do: func(req *http.Request) (*http.Response, error) {
			calls++
			return statusResponse(http.StatusInternalServerError, nil, `{"error":"boom"}`), nil
		},
	}
	if _, err := h.Session(context.Background(), []string{"x"}); err == nil {
		t.Fatal("want an error once retries are exhausted")
	}
	if calls != MaxRetries {
		t.Fatalf("calls = %d, want %d", calls, MaxRetries)
	}
}

func TestGistBatchWrongLengthFailsTheWholeBatch(t *testing.T) {
	h := &Haiku{
		APIKey: "k",
		Sleep:  noopSleep,
		Do: func(req *http.Request) (*http.Response, error) {
			return okResponse(`["only one line"]`), nil
		},
	}
	_, err := h.Gists(context.Background(), []string{"reply one", "reply two"})
	if err == nil {
		t.Fatal("want an error when the array length does not match the request")
	}
}

func TestGistBatchToleratesProseAroundTheJSONArray(t *testing.T) {
	h := &Haiku{
		APIKey: "k",
		Sleep:  noopSleep,
		Do: func(req *http.Request) (*http.Response, error) {
			return okResponse("Here you go:\n[\"line one\", \"line two\"]\nHope that helps!"), nil
		},
	}
	got, err := h.Gists(context.Background(), []string{"reply one", "reply two"})
	if err != nil {
		t.Fatalf("Gists: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %v, want 2 lines", got)
	}
	if got[0] != "line one" || got[1] != "line two" {
		t.Fatalf("got %v", got)
	}
}

func TestNoKeyMeansNilSummariser(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	if h := NewHaiku(); h != nil {
		t.Fatalf("NewHaiku() with no key = %#v, want nil", h)
	}
}

func TestNilSummariserProducesNoError(t *testing.T) {
	var h *Haiku
	line, err := h.Session(context.Background(), []string{"anything"})
	if err != nil {
		t.Fatalf("nil Haiku.Session returned an error: %v", err)
	}
	if line != "" {
		t.Fatalf("nil Haiku.Session = %q, want empty", line)
	}

	gists, err := h.Gists(context.Background(), []string{"a", "b", "c"})
	if err != nil {
		t.Fatalf("nil Haiku.Gists returned an error: %v", err)
	}
	if len(gists) != 3 {
		t.Fatalf("nil Haiku.Gists returned %d lines, want 3 (one per requested reply)", len(gists))
	}
	for i, g := range gists {
		if g != "" {
			t.Fatalf("gists[%d] = %q, want empty", i, g)
		}
	}
}
