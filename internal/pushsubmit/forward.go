package pushsubmit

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

// SocketForwarder is the agent's client to the pusher (design §4.3): one
// HTTP POST of /v1/send over a fresh unix dial per push. The zero value
// dials PusherSocket with a 30 s timeout.
type SocketForwarder struct {
	Path    string
	Timeout time.Duration
}

// maxAnswer bounds what the agent reads of a pusher answer.
const maxAnswer = 16 << 10

func (f SocketForwarder) Send(ctx context.Context, req SendRequest) (int, Answer, string, error) {
	path := f.Path
	if path == "" {
		path = PusherSocket
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	// Encode, not json.Marshal: the payload's bytes stay as they are.
	body, err := Encode(req)
	if err != nil {
		return 0, Answer{}, "", errors.New("pushsubmit: the request could not be encoded")
	}
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://pusher/v1/send", bytes.NewReader(body))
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
		return 0, Answer{}, "", errors.New("pushsubmit: pusher answer too large")
	}
	var ans Answer
	if err := json.Unmarshal(b, &ans); err != nil {
		return 0, Answer{}, "", fmt.Errorf("pushsubmit: pusher answered %d with no answer: %w", resp.StatusCode, err)
	}
	return resp.StatusCode, ans, resp.Header.Get("Retry-After"), nil
}
