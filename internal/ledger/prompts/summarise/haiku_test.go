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

	// The destination and protocol version are pinned to LITERALS, not to
	// the Endpoint/APIVersion constants under test — comparing against the
	// constants would keep this test green even if either constant's value
	// changed to point somewhere else. On an exfiltration path the
	// destination deserves a literal pin.
	const wantEndpoint = "https://api.anthropic.com/v1/messages"
	const wantAPIVersion = "2023-06-01"

	if got.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", got.Method)
	}
	if got.URL.String() != wantEndpoint {
		t.Errorf("url = %s, want %s", got.URL.String(), wantEndpoint)
	}
	if v := got.Header.Get("x-api-key"); v != "sk-ant-test-key" {
		t.Errorf("x-api-key = %q, want sk-ant-test-key", v)
	}
	if v := got.Header.Get("anthropic-version"); v != wantAPIVersion {
		t.Errorf("anthropic-version = %q, want %q", v, wantAPIVersion)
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
	_, err := h.Session(context.Background(), []string{"x"})
	if err == nil {
		t.Fatal("want an error for a 400 response")
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 — a 400 fails that item only, it does not retry", calls)
	}
	// The error must report how many attempts actually happened (one), not
	// the retry ceiling — a hard-coded MaxRetries here would misreport a
	// single non-retryable failure as three attempts.
	if !strings.Contains(err.Error(), "1 attempt") {
		t.Fatalf("error = %q, want it to mention 1 attempt, not the retry ceiling", err)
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

// TestHaikuRetriesOnTransportError covers a dropped connection or DNS
// failure — Do returning an error rather than a response. That is the same
// "try again" class as a 5xx: nothing about the request was rejected, the
// attempt just didn't complete.
func TestHaikuRetriesOnTransportError(t *testing.T) {
	var calls int
	h := &Haiku{
		APIKey: "k",
		Sleep:  noopSleep,
		Do: func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return nil, fmt.Errorf("connection reset by peer")
			}
			return okResponse("recovered after transport error"), nil
		},
	}
	got, err := h.Session(context.Background(), []string{"x"})
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got != "recovered after transport error" {
		t.Fatalf("got %q", got)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 — a transport error should retry", calls)
	}
}

// TestHaikuNilDoReturnsErrorNotPanic guards against a Haiku constructed
// without a Do (a mistake, not the no-key path — that is a nil *Haiku, not a
// non-nil one with a nil field): it must error, not panic the build. Do is
// set to nil explicitly (rather than omitted) so this reads as the
// intentional case it is, and so it still satisfies
// TestNoTestTouchesTheNetwork's "every Haiku{} literal names Do" check.
func TestHaikuNilDoReturnsErrorNotPanic(t *testing.T) {
	h := &Haiku{APIKey: "k", Sleep: noopSleep, Do: nil}
	if _, err := h.Session(context.Background(), []string{"x"}); err == nil {
		t.Fatal("want an error when Do is nil")
	}
}

// TestHaikuCapsRetryAfterSeconds proves a server cannot stall the build
// arbitrarily long via Retry-After: Sleep is not context-aware, so an
// uncapped multi-hour value would block with no way to cancel it.
func TestHaikuCapsRetryAfterSeconds(t *testing.T) {
	var calls int
	var slept []time.Duration
	h := &Haiku{
		APIKey: "k",
		Sleep:  func(d time.Duration) { slept = append(slept, d) },
		Do: func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				hdr := http.Header{}
				hdr.Set("Retry-After", "86400") // one day
				return statusResponse(http.StatusTooManyRequests, hdr, `{"error":"rate limited"}`), nil
			}
			return okResponse("ok"), nil
		},
	}
	if _, err := h.Session(context.Background(), []string{"x"}); err != nil {
		t.Fatalf("Session: %v", err)
	}
	if len(slept) != 1 {
		t.Fatalf("slept = %v, want exactly one sleep", slept)
	}
	if slept[0] != maxRetryDelay {
		t.Fatalf("slept[0] = %v, want the cap %v (Retry-After: 86400 must be clamped)", slept[0], maxRetryDelay)
	}
}

// TestHaikuCapsRetryAfterHTTPDate proves the HTTP-date form of Retry-After is
// clamped identically to the seconds form.
func TestHaikuCapsRetryAfterHTTPDate(t *testing.T) {
	var calls int
	var slept []time.Duration
	future := time.Now().Add(365 * 24 * time.Hour).UTC().Format(http.TimeFormat)
	h := &Haiku{
		APIKey: "k",
		Sleep:  func(d time.Duration) { slept = append(slept, d) },
		Do: func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				hdr := http.Header{}
				hdr.Set("Retry-After", future)
				return statusResponse(http.StatusTooManyRequests, hdr, `{"error":"rate limited"}`), nil
			}
			return okResponse("ok"), nil
		},
	}
	if _, err := h.Session(context.Background(), []string{"x"}); err != nil {
		t.Fatalf("Session: %v", err)
	}
	if len(slept) != 1 || slept[0] != maxRetryDelay {
		t.Fatalf("slept = %v, want [%v] (a year-out HTTP-date must be clamped identically to the seconds form)", slept, maxRetryDelay)
	}
}

// TestHaikuStringRedactsAPIKey guards against the API key leaking through a
// %v/%+v of a Haiku (or of anything that embeds one, e.g. a BuildOpts log
// line) — String/GoString must never print it in full. Do is named nil
// explicitly: this test never calls a method that would dial out, but it
// still satisfies TestNoTestTouchesTheNetwork's "every Haiku{} literal names
// Do" check by saying so.
func TestHaikuStringRedactsAPIKey(t *testing.T) {
	h := &Haiku{APIKey: "sk-ant-abcdefghijklmnopqrstuvwxyz", Do: nil}
	for _, got := range []string{h.String(), h.GoString(), fmt.Sprintf("%v", h), fmt.Sprintf("%#v", h)} {
		if strings.Contains(got, h.APIKey) {
			t.Fatalf("the raw API key leaked through a Haiku's string representation: %q", got)
		}
	}

	var nilH *Haiku
	if nilH.String() == "" {
		t.Fatal("nil *Haiku.String() should describe the nil, not panic or return empty")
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
