package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Deadlines per verb (design §5.3). A start or stop that exceeds its
// deadline is a failed wake or an unproven stop, never a hang: §6.7 puts
// one such call on a path that must not stall the activator. The seed's is
// long because a seed is allowed to be slow.
const (
	DeadlineControl = 30 * time.Second
	DeadlineSeed    = 150 * time.Second
	DeadlineSweep   = 60 * time.Second
	DeadlineReady   = 5 * time.Second
)

// Client is the agent's side of the control channel. It is plain HTTP over
// the unix socket at Path; unixdial's checks are for UPSTREAMS the edge
// proxies to, and this socket is the one path they refuse, so the client
// dials it directly.
type Client struct {
	Path string
	// Dial is the dialer; nil means net.Dialer. Tests do not need to override
	// it, but a caller composing several clients may.
	Dial func(ctx context.Context, path string) (net.Conn, error)
}

func NewClient(path string) *Client { return &Client{Path: path} }

// NotReadyError carries the probe verdict a 503 /ready returned.
type NotReadyError struct{ Report ProbeReport }

func (e *NotReadyError) Error() string {
	var fails []string
	for _, l := range e.Report.Lines {
		if l.Verdict != "ok" {
			fails = append(fails, l.Check+" "+l.Verdict+" "+l.Detail)
		}
	}
	if len(fails) == 0 {
		return "instance control: box not ready (no verdict yet)"
	}
	return "instance control: box not ready: " + strings.Join(fails, "; ")
}

// httpClient builds a fresh Transport per call rather than caching one on c.
// DisableKeepAlives is what makes that the right trade: a pooled idle
// connection nothing ever reuses (each call already builds its own client)
// would just sit open, leaking one file descriptor per call instead of
// closing when the response is read.
func (c *Client) httpClient() *http.Client {
	dial := c.Dial
	if dial == nil {
		dial = func(ctx context.Context, path string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}
	}
	return &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx, c.Path) },
		DisableKeepAlives: true,
	}}
}

// do issues one verb with the given deadline and decodes a JSON body when
// there is one. A non-2xx answer becomes an error carrying the server's
// message; a dial failure names the socket so a forgotten enable reads as
// what it is from carlos logs.
func (c *Client) do(ctx context.Context, deadline time.Duration, method, path string, q url.Values, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	u := "http://control" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, fmt.Errorf("instance control socket %s: %w", c.Path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusServiceUnavailable && path == "/ready" {
		var r ProbeReport
		_ = json.Unmarshal(body, &r)
		return resp.StatusCode, &NotReadyError{Report: r}
	}
	// A 502 from /sweep still carries the units it did and didn't manage to
	// stop, so it is decoded into out here even though it is about to be
	// reported as an error too; the caller needs the partial list alongside
	// the failure, not instead of it.
	if out != nil && len(body) > 0 && (resp.StatusCode/100 == 2 || (resp.StatusCode == http.StatusBadGateway && path == "/sweep")) {
		if err := json.Unmarshal(body, out); err != nil {
			return resp.StatusCode, fmt.Errorf("instance control %s: %v", path, err)
		}
	}
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("instance control %s: %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.StatusCode, nil
}

func hostRole(host string, role Role) url.Values {
	q := url.Values{"host": {host}}
	if role != "" {
		q.Set("role", string(role))
	}
	return q
}

// Start starts the run or sidecar unit for host with the memory tier and
// returns the invocation id the server read after the start.
func (c *Client) Start(ctx context.Context, host string, role Role, memoryMax int64) (string, error) {
	q := hostRole(host, role)
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	var out StartResponse
	if _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/start", q, &out); err != nil {
		return "", err
	}
	return out.InvocationID, nil
}

// Seed runs the seed unit to completion and returns its retained result.
func (c *Client) Seed(ctx context.Context, host string, memoryMax int64) (SeedResponse, error) {
	q := hostRole(host, "")
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	var out SeedResponse
	_, err := c.do(ctx, DeadlineSeed, http.MethodPost, "/seed", q, &out)
	return out, err
}

func (c *Client) Stop(ctx context.Context, host string, role Role) error {
	_, err := c.do(ctx, DeadlineControl, http.MethodPost, "/stop", hostRole(host, role), nil)
	return err
}

func (c *Client) Reset(ctx context.Context, host string, role Role) error {
	_, err := c.do(ctx, DeadlineControl, http.MethodPost, "/reset", hostRole(host, role), nil)
	return err
}

// Sweep stops every instance unit on the box (design §6.7). A 502 carries
// the units that were stopped and the ones that would not; both are
// returned with the error.
func (c *Client) Sweep(ctx context.Context) (SweepResponse, error) {
	var out SweepResponse
	status, err := c.do(ctx, DeadlineSweep, http.MethodPost, "/sweep", nil, &out)
	if err != nil && status == http.StatusBadGateway {
		return out, errors.Join(err, errors.New("some instance units would not stop"))
	}
	return out, err
}

// Ready is nil on 204 and a *NotReadyError on 503.
func (c *Client) Ready(ctx context.Context) error {
	_, err := c.do(ctx, DeadlineReady, http.MethodGet, "/ready", nil, nil)
	return err
}
