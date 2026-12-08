package inferencebox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/unixdial"
)

const (
	// maxReplyBytes bounds a control answer: the evidence lists every
	// credit id the database ever applied.
	maxReplyBytes = 64 << 20
	// statusClientTimeout bounds GET /restore.
	statusClientTimeout = durableTimeout + 15*time.Second
	// confirmClientTimeout outlasts the gateway's own bounds on a confirm
	// (confirmTimeout, then up to two flag reads). Past it the result is
	// unknown, never assumed.
	confirmClientTimeout = confirmTimeout + 2*durableTimeout + 15*time.Second
)

// ConfirmRequest is one run of `carlos inference restore confirm`.
type ConfirmRequest struct {
	Euid int
	// Accept is -accept's fingerprint; "" prints the facts instead.
	Accept string
	// Out takes the printout and the confirm.ok line.
	Out io.Writer
	// Dial reaches the control socket; nil is DialControl.
	Dial func(ctx context.Context) (net.Conn, error)
}

// DialControl dials ControlSocket through unixdial.Checked, so a socket
// bound at another path (a symlink put in its place) is refused before a
// byte is sent.
func DialControl(ctx context.Context) (net.Conn, error) {
	return unixdial.Checked(ctx, &net.Dialer{Timeout: 5 * time.Second}, ControlSocket)
}

// RestoreConfirm is `carlos inference restore confirm [-accept <fp>]`, as
// root on the gateway box. With no fingerprint it prints the gateway's
// captured evidence (or that there is nothing to confirm) and returns nil.
// With one it asks the gateway to confirm, prints the approved confirm.ok
// line and returns nil, or returns the approved line for the outcome as
// its error, so the command exits non-zero on everything but a clean
// confirm.
func RestoreConfirm(ctx context.Context, req ConfirmRequest) error {
	if req.Euid != 0 {
		return errors.New(msgConfirmNotRoot)
	}
	dial := req.Dial
	if dial == nil {
		dial = DialControl
	}
	if req.Accept == "" {
		return showRestore(ctx, req.Out, dial)
	}
	return acceptRestore(ctx, req.Out, dial, req.Accept)
}

func showRestore(ctx context.Context, out io.Writer, dial func(context.Context) (net.Conn, error)) error {
	status, r, err := ask(ctx, dial, http.MethodGet, controlStatusPath, nil, statusClientTimeout)
	switch {
	case gatewayDown(err):
		return errors.New(msgConfirmGatewayDown)
	case err != nil:
		return fmt.Errorf(msgConfirmStateUnreadable, shown(err.Error()))
	case status == http.StatusForbidden:
		return errors.New(msgConfirmForbidden)
	case status == http.StatusOK && isFalse(r.Pending):
		_, err := fmt.Fprintln(out, msgConfirmNotPending)
		return err
	case status == http.StatusOK && isTrue(r.Pending) && r.Evidence != nil:
		_, err := io.WriteString(out, renderEvidence(r.Evidence))
		return err
	}
	return fmt.Errorf(msgConfirmStateUnreadable, replyDetail(status, r))
}

func acceptRestore(ctx context.Context, out io.Writer, dial func(context.Context) (net.Conn, error), fp string) error {
	body, err := json.Marshal(confirmBody{Fingerprint: fp})
	if err != nil {
		return err
	}
	status, r, err := ask(ctx, dial, http.MethodPost, controlConfirmPath, body, confirmClientTimeout)
	var df *dialFailure
	switch {
	case gatewayDown(err):
		return errors.New(msgConfirmGatewayDown)
	case errors.As(err, &df):
		return df.err // nothing was sent
	case err != nil:
		// Sent, and the answer was lost: the gateway may have confirmed.
		return fmt.Errorf(msgConfirmUnknown, shown(err.Error()))
	case status == http.StatusForbidden:
		return errors.New(msgConfirmForbidden)
	case status == http.StatusOK && isTrue(r.Confirmed) && r.RecoveryError == "":
		_, err := fmt.Fprintln(out, msgConfirmOK)
		return err
	case status == http.StatusOK && isTrue(r.Confirmed):
		return fmt.Errorf(msgConfirmRecoveryFailed, shown(r.RecoveryError))
	case status == http.StatusConflict && r.Error == codeNotPending:
		return errors.New(msgConfirmNotPending)
	case status == http.StatusConflict && r.Error == codeMismatch:
		return errors.New(msgConfirmMismatch)
	case status == http.StatusServiceUnavailable && r.State == stateUnknown:
		return fmt.Errorf(msgConfirmUnknown, shown(r.Error))
	case status == http.StatusServiceUnavailable && isFalse(r.Confirmed):
		return fmt.Errorf(msgConfirmNotConfirmed, shown(r.Error))
	}
	return fmt.Errorf(msgConfirmUnknown, replyDetail(status, r))
}

// replyDetail names an answer the client has no line for.
func replyDetail(status int, r controlReply) string {
	if r.Error != "" {
		return shown(r.Error)
	}
	return fmt.Sprintf("the gateway answered %d", status)
}

// dialFailure marks an error from dialing the socket: the request was
// never sent.
type dialFailure struct{ err error }

func (d *dialFailure) Error() string { return d.err.Error() }
func (d *dialFailure) Unwrap() error { return d.err }

// gatewayDown reports a dial that found no socket, or one nobody listens
// on: the gateway is not running.
func gatewayDown(err error) bool {
	var df *dialFailure
	return errors.As(err, &df) && (errors.Is(df.err, fs.ErrNotExist) || errors.Is(df.err, syscall.ECONNREFUSED))
}

// ask sends one request over a fresh connection and decodes the answer.
func ask(ctx context.Context, dial func(context.Context) (net.Conn, error), method, path string,
	body []byte, timeout time.Duration) (int, controlReply, error) {
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				c, err := dial(ctx)
				if err != nil {
					return nil, &dialFailure{err: err}
				}
				return c, nil
			},
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 8 << 10,
		},
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://inference-control"+path, bytes.NewReader(body))
	if err != nil {
		return 0, controlReply{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, controlReply{}, err
	}
	defer resp.Body.Close()
	var r controlReply
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReplyBytes)).Decode(&r); err != nil {
		return resp.StatusCode, controlReply{}, fmt.Errorf("the gateway's answer (%d) could not be read: %w", resp.StatusCode, err)
	}
	return resp.StatusCode, r, nil
}

func isTrue(p *bool) bool  { return p != nil && *p }
func isFalse(p *bool) bool { return p != nil && !*p }
