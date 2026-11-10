package host

// The agent's drain socket: how the group-maintenance verbs reach the
// drain driver (hadrain.go). It is a unix socket in a directory only the
// agent's user can enter (0700), and the listener serves only a peer the
// kernel reports as that user (SO_PEERCRED). The root verbs never dial it:
// they run a child that drops to the agent's user and makes the call
// (hadrain_call.go). Instances never see it: their namespaces replace
// /run/carlos with an empty tmpfs.
//
//	POST /v1/drain/withdraw {"transaction":T,"peers":[...]}  step 1; answers the report
//	POST /v1/drain/move     {"transaction":T,"peers":[...]}  steps 2-5; answers the report
//
// peers is the verb's acknowledgement population (§25.4 step 1): the boxes
// its floor counted, the member excluded. A step without it is refused
// before anything runs.
//	POST /v1/drain/cancel   {"transaction":T}  drain --cancel
//	GET  /v1/drain/status                      incarnation and drain state
//
// A step runs on the agent, not on the request: a caller that goes away
// leaves it running, and asking again with the same transaction joins it.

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

const (
	haDrainSocketDir  = "/run/carlos/.ha-drain"
	haDrainSocketPath = haDrainSocketDir + "/drain.sock"
	// haDrainBodyMax bounds a request: a transaction and up to
	// maxDrainPeers references of at most 128 bytes each.
	haDrainBodyMax = 64 << 10
	// haDrainCallBound is the verb's backstop on one step: the agent ends
	// every step by the drain deadline itself.
	haDrainCallBound = 3 * time.Hour
)

type drainAsk struct {
	Transaction string    `json:"transaction"`
	Peers       *[]string `json:"peers,omitempty"`
}

type drainError struct {
	Error string `json:"error"`
}

// handler is the socket's HTTP surface over d.
func (d *drainDriver) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/drain/status" {
			_ = json.NewEncoder(w).Encode(d.status())
			return
		}
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var step string
		switch r.URL.Path {
		case "/v1/drain/withdraw":
			step = "withdraw"
		case "/v1/drain/move":
			step = "move"
		case "/v1/drain/cancel":
			step = "cancel"
		default:
			http.NotFound(w, r)
			return
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, haDrainBodyMax+1))
		var ask drainAsk
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err != nil || len(b) > haDrainBodyMax || dec.Decode(&ask) != nil || !groupTransactionID.MatchString(ask.Transaction) ||
			(ask.Peers != nil && (step == "cancel" || !validDrainPeers(*ask.Peers))) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(drainError{Error: errGroupMaintenance.Error()})
			return
		}
		if step == "cancel" {
			ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
			defer cancel()
			if err := d.cancel(ctx, ask.Transaction); err != nil {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(drainError{Error: err.Error()})
				return
			}
			_ = json.NewEncoder(w).Encode(struct{}{})
			return
		}
		var peers []string
		if ask.Peers != nil {
			peers = *ask.Peers
		}
		done, err := d.start(ask.Transaction, step, peers)
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(drainError{Error: err.Error()})
			return
		}
		select {
		case <-done:
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(d.snapshot())
	})
}

// drainClient is the caller's side of the socket: the drain call child,
// running as the agent's user.
type drainClient struct {
	c *http.Client
}

func newDrainClient(path string) *drainClient {
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dl net.Dialer
			return dl.DialContext(ctx, "unix", path)
		}}
	return &drainClient{c: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// errDrainAgentDown is a socket nobody listens on: no agent runs, so no
// agent holds drain state.
var errDrainAgentDown = errors.New("the agent's drain socket is not answering")

func (c *drainClient) call(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, rd)
	if err != nil {
		return err
	}
	resp, err := c.c.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return errors.Join(errDrainAgentDown, err)
		}
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e drainError
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("drain socket answered %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (c *drainClient) step(ctx context.Context, step, txn string, peers []string) (*drainReport, error) {
	var rep drainReport
	ask := drainAsk{Transaction: txn}
	if peers != nil {
		ask.Peers = &peers
	}
	if err := c.call(ctx, http.MethodPost, "/v1/drain/"+step, ask, &rep); err != nil {
		return nil, err
	}
	return &rep, nil
}

func (c *drainClient) cancel(ctx context.Context, txn string) error {
	return c.call(ctx, http.MethodPost, "/v1/drain/cancel", drainAsk{Transaction: txn}, nil)
}

func (c *drainClient) status(ctx context.Context) (drainStatus, error) {
	var s drainStatus
	err := c.call(ctx, http.MethodGet, "/v1/drain/status", nil, &s)
	return s, err
}
