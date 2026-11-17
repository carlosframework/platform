package instancectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hairpin"
	"github.com/carlosframework/platform/internal/systemd"
)

var (
	hairpinAuthenticate = hairpin.Authenticate
	hairpinWatchExit    = hairpin.WatchExit
	hairpinSave         = (*hairpin.Lease).Save
	hairpinAddresses    = (*hairpin.Lease).Addresses
	hairpinEUID         = os.Geteuid
	hairpinInstall      = (*hairpin.Lease).Install
	hairpinVerify       = (*hairpin.Lease).Verify
	hairpinCheck        = (*hairpin.Lease).CheckAddresses
	hairpinMainProcess  = hairpin.MainProcess
	hairpinPrepare      = (*hairpin.Lease).Prepare
	hairpinResetServer  = newHairpinResetServer
)

type hairpinLeaseKey struct{}
type hairpinEnablingKey struct{}
type hairpinRequest struct {
	Enable  *bool           `json:"enable"`
	Process hairpin.Process `json:"process"`
}

// Operator diagnostics are kept together for the later copy pass.
const (
	groupHairpinErrorText         = "%s (HTTP %d)"
	groupHairpinFailureText       = "group hairpin: step=%s code=%s status=%d: %v"
	groupHairpinClosedText        = "pid=%d: %w"
	groupHairpinMissingPeerText   = "missing peer connection"
	groupHairpinMissingLeaseText  = "missing group lease"
	groupHairpinTrailingValueText = "trailing request value"
	groupHairpinMissingEnableText = "missing enable field"
)

var ErrGroupHairpinClosed = errors.New("group_hairpin_closed")

// GroupHairpinError preserves the control service's refusal for callers and logs.
type GroupHairpinError struct {
	StatusCode int
	Code       string
}

func (e *GroupHairpinError) Error() string {
	return fmt.Sprintf(groupHairpinErrorText, e.Code, e.StatusCode)
}

func (e *GroupHairpinError) Is(target error) bool {
	return target == ErrGroupHairpinClosed && e.StatusCode == http.StatusConflict && e.Code == ErrGroupHairpinClosed.Error()
}

// All group operations, the ordinary deny refresh and the entire binary/rootfs
// probe share this root lock. No second per-box polling loop is introduced.
func hairpinLocked(ctx context.Context) (context.Context, func(), error) {
	if _, ok := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease); ok {
		return ctx, func() {}, nil
	}
	bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
	l, err := hairpin.Acquire(bounded)
	if err != nil {
		cancel()
		return ctx, func() {}, err
	}
	if l == nil {
		cancel()
		return ctx, func() {}, nil
	}
	return context.WithValue(bounded, hairpinLeaseKey{}, l), func() { l.Close(); cancel() }, nil
}
func (s *Server) hairpinDeny(ctx context.Context, local []netip.Prefix) ([]netip.Prefix, error) {
	l, ok := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease)
	if !ok || !l.State.Active {
		return local, nil
	}
	if err := errors.Join(hairpinVerify(l, ctx), hairpinCheck(l, ctx, true)); err != nil {
		op := s.hairpinOperations(ctx, l, l.State.Process)
		// denyLocalAddrs already holds denyMu. Restore the full deny directly,
		// using the deactivation context, without entering the refresher again.
		op.Exempt = func(cleanup context.Context, _ bool) error {
			current, readErr := s.localPrefixes()
			if readErr == nil && len(current) > 0 {
				local = current
			}
			return errors.Join(readErr, s.applyLocalDeny(cleanup, local, true))
		}
		if enabling, _ := ctx.Value(hairpinEnablingKey{}).(bool); enabling || hairpinContextError(ctx, err) {
			return local, errors.Join(err, op.Rollback(ctx))
		}
		return local, errors.Join(err, op.Revoke(ctx))
	}
	out := make([]netip.Prefix, 0, len(local))
	for _, p := range local {
		if p.IsSingleIP() && slices.Contains(l.Config.PublicIPs, p.Addr().String()) {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}
func (s *Server) hairpinOperations(ctx context.Context, l *hairpin.Lease, p hairpin.Process) hairpin.Operations {
	return hairpin.Operations{Install: func(ctx context.Context) error { return hairpinInstall(l, ctx) },
		Verify:    func(ctx context.Context) error { return hairpinVerify(l, ctx) },
		Addresses: func(ctx context.Context, on bool) error { return hairpinAddresses(l, ctx, on) },
		Exempt: func(ctx context.Context, on bool) error {
			if on {
				l.State = hairpin.State{Process: p, Active: true}
				ctx = context.WithValue(ctx, hairpinEnablingKey{}, true)
			} else {
				l.State.Active = false
			}
			return s.denyLocalAddrs(ctx)
		},
		Save: func(on, closed bool) error {
			// Rollback cannot undo an existing revocation for this process.
			closed = closed || (l.State.Process == p && l.State.Closed)
			state := hairpin.State{Process: p, Active: on && !closed, Closed: closed}
			l.State = state
			if !state.Active && s.hairpinWatch.process == p {
				s.stopHairpinWatch()
			}
			return hairpinSave(l, state)
		},
	}
}

func hairpinContextError(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

type groupHairpinWatch struct {
	process hairpin.Process
	stop    func()
}

// The root hairpin lock protects the watch along with the lease state.
func (s *Server) stopHairpinWatch() {
	if s.hairpinWatch.stop != nil {
		s.hairpinWatch.stop()
	}
	s.hairpinWatch = groupHairpinWatch{}
}

func (s *Server) watchGroupHairpin(p hairpin.Process) error {
	if s.hairpinWatch.stop != nil && s.hairpinWatch.process == p {
		return nil
	}
	s.stopHairpinWatch()
	stop, err := hairpinWatchExit(p, func() { s.hairpinExited(p) })
	if err == nil {
		s.hairpinWatch = groupHairpinWatch{process: p, stop: stop}
	}
	return err
}

func (s *Server) handleHairpin(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	refuse := func(step, code string, status int, err error) {
		s.logf(groupHairpinFailureText, step, code, status, err)
		http.Error(w, code, status)
	}
	conn := RequestConn(r.Context())
	if conn == nil {
		refuse("peer", "group_hairpin_peer", 403, errors.New(groupHairpinMissingPeerText))
		return
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		refuse("peer", "group_hairpin_peer", 403, err)
		return
	}
	if err := conn.SetWriteDeadline(time.Now().Add(75 * time.Second)); err != nil {
		refuse("peer", "group_hairpin_peer", 403, err)
		return
	}
	var req hairpinRequest
	d := json.NewDecoder(io.LimitReader(r.Body, 1025))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		refuse("request", "group_hairpin_request", 400, err)
		return
	}
	if err := d.Decode(new(any)); err != io.EOF {
		if err == nil {
			err = errors.New(groupHairpinTrailingValueText)
		}
		refuse("request", "group_hairpin_request", 400, err)
		return
	}
	if req.Enable == nil {
		refuse("request", "group_hairpin_request", 400, errors.New(groupHairpinMissingEnableText))
		return
	}
	// Revalidate the exact kernel peer and live MainPID after taking the lock;
	// a delayed connection from an earlier process cannot alter its successor.
	ctx, unlock, err := hairpinLocked(ctx)
	if err != nil {
		refuse("lock", "group_hairpin_unavailable", 503, err)
		return
	}
	defer unlock()
	l, ok := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease)
	if !ok {
		refuse("peer", "group_hairpin_peer", 403, errors.New(groupHairpinMissingLeaseText))
		return
	}
	if err := hairpinAuthenticate(ctx, conn, req.Process); err != nil {
		refuse("peer", "group_hairpin_peer", 403, err)
		return
	}
	op := s.hairpinOperations(ctx, l, req.Process)
	if *req.Enable {
		if l.State.Process == req.Process && l.State.Closed {
			if cleanupErr := op.Rollback(ctx); cleanupErr != nil {
				s.logf(groupHairpinFailureText, "disable", "group_hairpin_unavailable", 503, cleanupErr)
			}
			refuse("closed", "group_hairpin_closed", 409, fmt.Errorf(groupHairpinClosedText, req.Process.PID, ErrGroupHairpinClosed))
			return
		}
		if l.State.Active && l.State.Process == req.Process {
			if err := errors.Join(hairpinVerify(l, ctx), hairpinCheck(l, ctx, true)); err != nil {
				if disableErr := op.Rollback(ctx); disableErr != nil {
					s.logf(groupHairpinFailureText, "disable", "group_hairpin_unavailable", 503, disableErr)
				}
				refuse("verify", "group_hairpin_unavailable", 503, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := op.Rollback(ctx); err != nil {
			refuse("disable", "group_hairpin_unavailable", 503, err)
			return
		}
		// Open the descriptor before making the first EIP local. The callback also
		// checks the saved identity, so an old exit cannot close a new process.
		if watchErr := s.watchGroupHairpin(req.Process); watchErr != nil {
			refuse("watch", "group_hairpin_peer", 403, watchErr)
			return
		}
		err = op.Enable(ctx)
		if err != nil {
			s.stopHairpinWatch()
		}
	} else {
		err = op.Revoke(ctx)
	}
	if err != nil {
		step := "disable"
		if *req.Enable {
			step = "enable"
		}
		refuse(step, "group_hairpin_unavailable", 503, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) hairpinExited(p hairpin.Process) {
	s.cleanupHairpinExit(context.Background(), p)
}

func (s *Server) cleanupHairpinExit(ctx context.Context, p hairpin.Process) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	ctx, unlock, err := hairpinLocked(ctx)
	if err != nil {
		s.logf("group hairpin exit cleanup failed: %v", err)
		return
	}
	defer unlock()
	l, ok := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease)
	if !ok || l.State.Process != p {
		return
	}
	if err = s.hairpinOperations(ctx, l, p).Revoke(ctx); err != nil {
		s.logf("group hairpin exit cleanup failed: %v", err)
	}
}

// ClearGroupHairpin is a root-only pre-start/pre-maintenance operation. The
// state remains closed for the old process. Only a different current MainPID
// may subsequently enable. The group-only reset unit also runs after a crash.
func ClearGroupHairpin(ctx context.Context) error {
	if hairpinEUID() != 0 {
		return fmt.Errorf("%w: hairpin reset requires root", hairpin.ErrConfig)
	}
	s := hairpinResetServer()
	ctx, unlock, err := hairpinLocked(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	l, ok := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease)
	if !ok {
		return nil
	}
	// Tombstone the current process even if it has never enabled hairpin.
	// A booting agent must not race a maintenance stop by enabling afterward.
	process, lookupErr := hairpinMainProcess(ctx)
	if process.PID == 0 {
		process = l.State.Process
	}
	if err := errors.Join(s.hairpinOperations(ctx, l, process).Revoke(ctx), lookupErr); err != nil {
		return err
	}
	return hairpinPrepare(l, ctx)
}
func newHairpinResetServer() *Server {
	return &Server{LocalAddrs: LocalAddresses, Systemctl: func(ctx context.Context, args ...string) (string, error) {
		out, err := systemd.Command(systemd.Systemctl, args...).CombinedOutput(ctx)
		return string(out), err
	}}
}

func groupHairpinMarker() bool { return hairpin.GroupPresent() }

func (c *Client) GroupHairpin(ctx context.Context, enable bool, p hairpin.Process) error {
	body, err := json.Marshal(hairpinRequest{Enable: &enable, Process: p})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://control/group-hairpin", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1025))
		code := strings.TrimSpace(string(body))
		switch code {
		case "group_hairpin_closed", "group_hairpin_peer", "group_hairpin_request", "group_hairpin_unavailable":
		default:
			code = "group_hairpin_unavailable"
		}
		return errors.Join(&GroupHairpinError{StatusCode: resp.StatusCode, Code: code}, readErr)
	}
	return nil
}

// The control service may restart while the agent remains admitted. Reattach
// the kernel exit watch from root's state; interrupted inactive operations are
// rolled back before this service answers requests or refreshes an exemption.
func (s *Server) resumeGroupHairpin(ctx context.Context) error {
	ctx, unlock, err := hairpinLocked(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	l, ok := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease)
	if !ok {
		return nil
	}
	p := l.State.Process
	op := s.hairpinOperations(ctx, l, p)
	current, lookupErr := hairpinMainProcess(ctx)
	if lookupErr != nil {
		return op.Rollback(ctx)
	}
	if p.PID <= 0 || current != p {
		return op.Revoke(ctx)
	}
	if !l.State.Active {
		return op.Rollback(ctx)
	}
	if err := errors.Join(hairpinVerify(l, ctx), hairpinCheck(l, ctx, true)); err != nil {
		if hairpinContextError(ctx, err) {
			return op.Rollback(ctx)
		}
		return op.Revoke(ctx)
	}
	if err := s.watchGroupHairpin(p); err != nil {
		return errors.Join(err, op.Rollback(ctx))
	}
	return nil
}

// InstallDormantGroupHairpin is the initial root boot stage, before bootstrap
// has installed instance units. It cannot grant an exemption or assign an EIP.
// A saved state requires reset/maintenance, never another initial install.
func InstallDormantGroupHairpin(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("%w: dormant install requires root", hairpin.ErrConfig)
	}
	ctx, unlock, err := hairpinLocked(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	l, ok := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease)
	if !ok {
		return fmt.Errorf("%w: dormant install has no group lease", hairpin.ErrConfig)
	}
	if l.State != (hairpin.State{}) {
		return fmt.Errorf("%w: dormant install found saved state", hairpin.ErrConfig)
	}
	if current, err := hairpinMainProcess(ctx); err != nil || current.PID != 0 {
		return fmt.Errorf("%w: dormant install agent lookup failed or agent exists", hairpin.ErrConfig)
	}
	if err := hairpinPrepare(l, ctx); err != nil {
		return err
	}
	if err := l.CheckAddresses(ctx, false); err != nil {
		return err
	}
	op := hairpin.Operations{
		Save:      func(_, closed bool) error { return hairpinSave(l, hairpin.State{Closed: closed}) },
		Addresses: func(ctx context.Context, on bool) error { return hairpinAddresses(l, ctx, on) },
		// Initial install has never granted an exemption.
		Exempt: func(context.Context, bool) error { return nil },
	}
	return op.Revoke(ctx)
}
