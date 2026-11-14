package mailsubmit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// SocketForwarder is the agent's client to the mailer: one HTTP POST of
// /v1/send over a fresh unix dial per message. The zero value dials
// MailerSocket with a 60 s timeout.
type SocketForwarder struct {
	Path    string
	Timeout time.Duration
}

// maxAnswer bounds what the agent reads of a mailer answer.
const maxAnswer = 64 << 10

func (f SocketForwarder) Send(ctx context.Context, req SendRequest) (int, Answer, string, error) {
	path := f.Path
	if path == "" {
		path = MailerSocket
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	body, err := json.Marshal(req)
	if err != nil {
		return 0, Answer{}, "", err
	}
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://mailer/v1/send", bytes.NewReader(body))
	if err != nil {
		return 0, Answer{}, "", err
	}
	hreq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(hreq)
	if err != nil {
		return 0, Answer{}, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return 0, Answer{}, "", err
	}
	if len(b) > maxAnswer {
		return 0, Answer{}, "", errors.New("mailsubmit: mailer answer too large")
	}
	var ans Answer
	if err := json.Unmarshal(b, &ans); err != nil {
		return 0, Answer{}, "", fmt.Errorf("mailsubmit: mailer answered %d with no answer: %w", resp.StatusCode, err)
	}
	return resp.StatusCode, ans, resp.Header.Get("Retry-After"), nil
}
