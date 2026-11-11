package console

// The home console's client for the serving console it links to (linked
// deployments spec §5.1-§5.3): the device-code start and poll, and the link
// doors under /api/link (apilinks.go on the serving side).
//
// It talks to the serving console and nothing else: it follows no
// redirect (a 3xx is an answer, refused like any other non-2xx), so the link
// credential is never sent to a host the operator did not name, and every
// call is bounded to linkClientTimeout. It never logs a request or answer
// body: the credential travels in both.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// linkClientTimeout bounds every call to the serving console.
const linkClientTimeout = 30 * time.Second

// linkClientMaxBody bounds an answer the client reads.
const linkClientMaxBody = 1 << 20

// linkClient is bound to one serving console and, for the link doors, one
// link credential (pattern: Keymail, keymail.go).
type linkClient struct {
	base  string // the serving console's origin, no trailing slash
	token string // the link credential; "" for Start and Poll
	httpc *http.Client
}

// newLinkClient builds a client for base (a value servingConsoleURL
// accepted) bearing token.
func newLinkClient(base, token string) *linkClient {
	return &linkClient{
		base:  strings.TrimSuffix(base, "/"),
		token: token,
		httpc: &http.Client{
			Timeout: linkClientTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// servingConsoleURL validates the address an operator gave for the serving
// console and returns its origin: https, or http to a loopback host only (a
// console on the same machine), with no user info, query or fragment, and
// no path beyond "/".
func servingConsoleURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || u.Opaque != "" {
		return "", false
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", false
		}
	default:
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// linkServingError is a non-2xx answer from the serving console. Msg is its
// {"error": ...} text, "" when it gave none.
type linkServingError struct {
	Status int
	Msg    string
}

func (e *linkServingError) Error() string {
	return fmt.Sprintf("serving console answered %d: %s", e.Status, e.Msg)
}

// errLinkUnreachable wraps a transport failure: no answer at all.
var errLinkUnreachable = errors.New("serving console unreachable")

// do sends one request and decodes a 2xx JSON answer into out (when out is
// not nil and the answer has a body). It returns the status.
func (c *linkClient) do(ctx context.Context, method, path string, body, out any, bearer bool) (int, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if bearer {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.httpc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errLinkUnreachable, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, linkClientMaxBody))
	if err != nil {
		return res.StatusCode, fmt.Errorf("%w: %s %s: reading the answer: %v", errLinkUnreachable, method, path, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return res.StatusCode, &linkServingError{Status: res.StatusCode, Msg: e.Error}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return res.StatusCode, fmt.Errorf("serving console: %s %s: unreadable answer: %v", method, path, err)
		}
	}
	return res.StatusCode, nil
}

// linkStartAnswer is the serving console's answer to a link start.
type linkStartAnswer struct {
	UserCode                string `json:"user_code"`
	DeviceCode              string `json:"device_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	Interval                int    `json:"interval"`
	ExpiresIn               int    `json:"expires_in"`
	Purpose                 string `json:"purpose"`
}

// Start opens a link request on the serving console for the home named
// name. The caller checks the answer's Purpose: a console that predates
// links answers a person login without it.
func (c *linkClient) Start(ctx context.Context, name, label string) (*linkStartAnswer, error) {
	var out linkStartAnswer
	_, err := c.do(ctx, http.MethodPost, "/auth/cli/start",
		map[string]string{"purpose": cliPurposeLink, "name": name, "label": label}, &out, false)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// linkPollAnswer is the serving console's answer to a poll. Token is the
// link credential once approved.
type linkPollAnswer struct {
	Status     string `json:"status"`
	Interval   int    `json:"interval"`
	Token      string `json:"token"`
	Purpose    string `json:"purpose"`
	LinkID     string `json:"link_id"`
	Account    string `json:"account"`
	TunnelURL  string `json:"tunnel_url"`
	AppsDomain string `json:"apps_domain"`
	Console    string `json:"console"`
}

// Poll asks whether the link request is decided.
func (c *linkClient) Poll(ctx context.Context, deviceCode string) (*linkPollAnswer, error) {
	var out linkPollAnswer
	_, err := c.do(ctx, http.MethodPost, "/auth/cli/poll", map[string]string{"device_code": deviceCode}, &out, false)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// linkStatusAnswer is GET /api/link: the link as the serving console has it.
type linkStatusAnswer struct {
	LinkID       string `json:"link_id"`
	Account      string `json:"account"`
	Name         string `json:"name"`
	Publications []struct {
		App string `json:"app"`
		URL string `json:"url"`
	} `json:"publications"`
}

// Status reads the link from the serving console.
func (c *linkClient) Status(ctx context.Context) (*linkStatusAnswer, error) {
	var out linkStatusAnswer
	if _, err := c.do(ctx, http.MethodGet, "/api/link", nil, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// Publish publishes app on the serving console and returns the name it
// holds there, its public URL, and whether this call created it (201)
// rather than finding it already published (200).
func (c *linkClient) Publish(ctx context.Context, app string) (name, publicURL string, created bool, err error) {
	var out struct {
		App string `json:"app"`
		URL string `json:"url"`
	}
	status, err := c.do(ctx, http.MethodPost, "/api/link/publications", map[string]string{"app": app}, &out, true)
	if err != nil {
		return "", "", false, err
	}
	if out.App == "" {
		out.App = app
	}
	return out.App, out.URL, status == http.StatusCreated, nil
}

// Unpublish takes app off the serving console. A name it does not hold is
// no error there.
func (c *linkClient) Unpublish(ctx context.Context, app string) error {
	_, err := c.do(ctx, http.MethodDelete, "/api/link/publications/"+url.PathEscape(app), nil, nil, true)
	return err
}

// Rotate replaces the link credential and returns the new one. The serving
// console stops taking the old one at its doors as soon as this answers;
// pending is its "revocation":"pending": its hub registry had not yet
// dropped the old one, so the hub may still accept it until the serving
// console's own retry gets the change through.
func (c *linkClient) Rotate(ctx context.Context) (token string, pending bool, err error) {
	var out struct {
		Token      string `json:"token"`
		Revocation string `json:"revocation"`
	}
	if _, err := c.do(ctx, http.MethodPost, "/api/link/rotate", nil, &out, true); err != nil {
		return "", false, err
	}
	if out.Token == "" {
		return "", false, errors.New("serving console: rotate answered no key")
	}
	return out.Token, out.Revocation == "pending", nil
}

// Remove unlinks on the serving console. pending is its 202: the link is
// revoked there but its connection is not cut yet; calling Remove again
// with the same credential finishes it.
func (c *linkClient) Remove(ctx context.Context) (pending bool, err error) {
	status, err := c.do(ctx, http.MethodDelete, "/api/link", nil, nil, true)
	if err != nil {
		return false, err
	}
	return status == http.StatusAccepted, nil
}
