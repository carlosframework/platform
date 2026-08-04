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

// String implements fmt.Stringer so a %v/%s of a Haiku — or of anything
// that logs one, e.g. an error type embedding it, or a %+v of BuildOpts —
// never prints the raw API key.
func (h *Haiku) String() string {
	if h == nil {
		return "summarise.Haiku(nil)"
	}
	return "summarise.Haiku{APIKey: " + redactKeyForDisplay(h.APIKey) + "}"
}

// GoString implements fmt.GoStringer for the same reason under %#v.
func (h *Haiku) GoString() string { return h.String() }

func redactKeyForDisplay(key string) string {
	if key == "" {
		return "<empty>"
	}
	if len(key) <= 8 {
		return "<redacted>"
	}
	return key[:4] + "…<redacted>"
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

// maxResponseBytes bounds how much of a /v1/messages response body this
// client will buffer into memory. A session line or a batch of twelve gists
// is at most a few KB of JSON; anything past this is not a response shape
// this client should try to hold, whatever produced it.
const maxResponseBytes = 1 << 20 // 1 MiB

// maxRetryDelay caps how long a single retry backs off for. Retry-After is
// server-controlled and Sleep is not context-aware, so an uncapped
// "Retry-After: 86400" would stall the whole build for a day with no way to
// cancel it. The cap applies identically to the seconds form and the
// HTTP-date form — neither is trusted past it.
const maxRetryDelay = 120 * time.Second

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
// block. 429, 5xx/529 and transport-level errors (a dropped connection, a
// DNS failure) retry with backoff honouring Retry-After; any other 4xx fails
// immediately — that costs the caller's one item, never the whole build.
func (h *Haiku) call(ctx context.Context, prompt string, maxTokens int) (string, error) {
	if h.Do == nil {
		return "", fmt.Errorf("summarise: Haiku.Do is nil — no request transport configured")
	}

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

	// made is the number of attempts actually tried when the loop ends,
	// whether that is because retries were exhausted or because a
	// non-retryable response ended it early — the "giving up" error below
	// reports THIS, not MaxRetries unconditionally, so a single 400 doesn't
	// claim three attempts it never made.
	var lastErr error
	var made int
	for made = 1; made <= MaxRetries; made++ {
		text, retryAfter, retryable, cerr := h.attempt(ctx, body)
		if cerr == nil {
			return text, nil
		}
		lastErr = cerr
		if !retryable || made == MaxRetries {
			break
		}
		sleep(retryDelay(made, retryAfter))
	}
	return "", fmt.Errorf("summarise: giving up after %d attempt(s): %w", made, lastErr)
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
		// A transport-level failure (connection reset, DNS, timeout) is the
		// same class of "try again" as a 5xx — nothing about the request
		// was rejected, the attempt just didn't complete.
		return "", "", true, fmt.Errorf("summarise: request: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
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
	// The response body is deliberately NOT included in this error: it is
	// attacker- or server-controlled text that would otherwise land verbatim
	// in build logs and error chains.
	return "", resp.Header.Get("Retry-After"), retryable,
		fmt.Errorf("summarise: haiku returned %d", resp.StatusCode)
}

// retryDelay honours Retry-After (seconds, or an HTTP-date) when present,
// else backs off exponentially: 1s, 2s, 4s, ... Either form is capped at
// maxRetryDelay — Retry-After is server-controlled and Sleep cannot be
// interrupted, so nothing from a response header may stall the build longer
// than that.
func retryDelay(attempt int, retryAfter string) time.Duration {
	d := time.Duration(1<<uint(attempt-1)) * time.Second
	if parsed, ok := parseRetryAfter(retryAfter); ok {
		d = parsed
	}
	if d > maxRetryDelay {
		d = maxRetryDelay
	}
	if d < 0 {
		d = 0
	}
	return d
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
