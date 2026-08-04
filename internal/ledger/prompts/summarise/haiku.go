package summarise

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Haiku is the raw net/http client. Do is injectable so every test is a
// fixture and no test touches the network. Raw net/http rather than the
// official Go SDK: `carlos` is one static binary on every box, the build
// sandbox runs GOPROXY=off, and this is one request shape (ruling 9).
type Haiku struct {
	Do     func(*http.Request) (*http.Response, error)
	APIKey string
	Sleep  func(time.Duration)
}

// NewHaiku returns nil when ANTHROPIC_API_KEY is unset — the no-key fallback
// is the absence of a client, not a flag inside one.
func NewHaiku() *Haiku {
	key := os.Getenv("ANTHROPIC_API_KEY")
	if key == "" {
		return nil
	}
	return &Haiku{
		Do:     http.DefaultClient.Do,
		APIKey: key,
		Sleep:  time.Sleep,
	}
}

// messageRequest is the /v1/messages body, verbatim:
// {"model":"claude-haiku-4-5","max_tokens":N,"messages":[{"role":"user","content":"…"}]}
type messageRequest struct {
	Model     string           `json:"model"`
	MaxTokens int              `json:"max_tokens"`
	Messages  []messagePayload `json:"messages"`
}

type messagePayload struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type messageResponse struct {
	Content []contentBlock `json:"content"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Session asks Haiku for one line, at most MaxSessionChars, describing a
// session — built ONLY from that session's already-redacted prompts (§8). A
// nil receiver (the no-key fallback reached anyway) is a safe no-op: it never
// panics the build, it just produces nothing to summarise with.
func (h *Haiku) Session(ctx context.Context, prompts []string) (string, error) {
	if h == nil {
		return "", nil
	}
	text, err := h.call(ctx, buildSessionPrompt(prompts), SummaryTokens)
	if err != nil {
		return "", err
	}
	return postprocessLine(text, MaxSessionChars, true), nil
}

// Gists asks Haiku for one line, at most MaxGistChars, per substantial
// assistant reply, batched into a single call (§8). A nil receiver returns
// one empty line per requested reply rather than erroring: the caller treats
// an empty gist as "no gist" and falls back to the reply's first line, so a
// no-key build still completes.
func (h *Haiku) Gists(ctx context.Context, replies []string) ([]string, error) {
	if h == nil {
		return make([]string, len(replies)), nil
	}
	text, err := h.call(ctx, buildGistPrompt(replies), GistTokens)
	if err != nil {
		return nil, err
	}
	arr, err := extractJSONArray(text)
	if err != nil {
		return nil, err
	}
	if len(arr) != len(replies) {
		return nil, fmt.Errorf("summarise: gist batch returned %d line(s) for %d repl(y/ies) — failing the whole batch", len(arr), len(replies))
	}
	out := make([]string, len(arr))
	for i, g := range arr {
		out[i] = postprocessLine(g, MaxGistChars, false)
	}
	return out, nil
}

// call sends one /v1/messages request and returns the first "text" content
// block. 429 and 5xx/529 responses retry with backoff honouring Retry-After;
// any other 4xx fails immediately — that costs the caller's one item, never
// the whole build.
func (h *Haiku) call(ctx context.Context, prompt string, maxTokens int) (string, error) {
	body, err := json.Marshal(messageRequest{
		Model:     Model,
		MaxTokens: maxTokens,
		Messages:  []messagePayload{{Role: "user", Content: prompt}},
	})
	if err != nil {
		return "", fmt.Errorf("summarise: encoding request: %w", err)
	}

	sleep := h.Sleep
	if sleep == nil {
		sleep = func(time.Duration) {}
	}

	var lastErr error
	for attempt := 1; attempt <= MaxRetries; attempt++ {
		text, retryAfter, retryable, cerr := h.attempt(ctx, body)
		if cerr == nil {
			return text, nil
		}
		lastErr = cerr
		if !retryable || attempt == MaxRetries {
			break
		}
		sleep(retryDelay(attempt, retryAfter))
	}
	return "", fmt.Errorf("summarise: giving up after %d attempt(s): %w", MaxRetries, lastErr)
}

// attempt makes one HTTP round trip. retryable and retryAfter are only
// meaningful when err != nil.
func (h *Haiku) attempt(ctx context.Context, body []byte) (text, retryAfter string, retryable bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", "", false, fmt.Errorf("summarise: building request: %w", err)
	}
	req.Header.Set("x-api-key", h.APIKey)
	req.Header.Set("anthropic-version", APIVersion)
	req.Header.Set("content-type", "application/json")

	resp, err := h.Do(req)
	if err != nil {
		return "", "", false, fmt.Errorf("summarise: request: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "", false, fmt.Errorf("summarise: reading response: %w", err)
	}

	if resp.StatusCode == http.StatusOK {
		var mr messageResponse
		if err := json.Unmarshal(data, &mr); err != nil {
			return "", "", false, fmt.Errorf("summarise: decoding response: %w", err)
		}
		for _, b := range mr.Content {
			if b.Type == "text" {
				return b.Text, "", false, nil
			}
		}
		return "", "", false, fmt.Errorf("summarise: response had no text content block")
	}

	retryable = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 529 || resp.StatusCode >= 500
	return "", resp.Header.Get("Retry-After"), retryable,
		fmt.Errorf("summarise: haiku returned %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
}

// retryDelay honours Retry-After (seconds, or an HTTP-date) when present,
// else backs off exponentially: 1s, 2s, 4s, ...
func retryDelay(attempt int, retryAfter string) time.Duration {
	if d, ok := parseRetryAfter(retryAfter); ok {
		return d
	}
	return time.Duration(1<<uint(attempt-1)) * time.Second
}

func parseRetryAfter(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			secs = 0
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d, true
		}
		return 0, true
	}
	return 0, false
}
