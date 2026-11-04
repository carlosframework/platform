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
	"os/exec"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/hairpin"
)

type hairpinLeaseKey struct{}
type hairpinRequest struct {
	Enable  *bool           `json:"enable"`
	Process hairpin.Process `json:"process"`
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
	if err := errors.Join(l.Verify(ctx), l.CheckAddresses(ctx, true)); err != nil {
		// A failed readback revokes both pieces of authority immediately. Even if
		// address removal fails, the caller still applies the complete local deny.
		l.State.Active = false
		l.State.Closed = true
		saved := l.Save(l.State)
		removed := l.Addresses(ctx, false)
		current, readErr := s.localPrefixes()
		if readErr == nil && len(current) > 0 {
			local = current
		}
		return local, errors.Join(err, saved, removed, readErr)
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
	return hairpin.Operations{Install: l.Install, Verify: l.Verify, Addresses: l.Addresses,
		Exempt: func(ctx context.Context, on bool) error { l.State.Active = on; return s.denyLocalAddrs(ctx) },
		Save:   func(on bool) error { return l.Save(hairpin.State{Process: p, Active: on, Closed: !on}) },
	}
}
func (s *Server) handleHairpin(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	conn := RequestConn(r.Context())
	if conn == nil || conn.SetReadDeadline(time.Now().Add(5*time.Second)) != nil || conn.SetWriteDeadline(time.Now().Add(75*time.Second)) != nil {
		http.Error(w, "group_hairpin_peer", 403)
		return
	}
	var req hairpinRequest
	d := json.NewDecoder(io.LimitReader(r.Body, 1025))
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF || req.Enable == nil {
		http.Error(w, "group_hairpin_request", 400)
		return
	}
	// Revalidate the exact kernel peer and live MainPID after taking the lock;
	// a delayed connection from an earlier process cannot alter its successor.
	ctx, unlock, err := hairpinLocked(ctx)
	if err != nil {
		http.Error(w, "group_hairpin_unavailable", 503)
		return
	}
	defer unlock()
	l, ok := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease)
	if !ok || hairpin.Authenticate(ctx, conn, req.Process) != nil {
		http.Error(w, "group_hairpin_peer", 403)
		return
	}
	op := s.hairpinOperations(ctx, l, req.Process)
	if *req.Enable {
		if l.State.Process == req.Process && l.State.Closed {
			http.Error(w, "group_hairpin_closed", 409)
			return
		}
		if l.State.Active && l.State.Process == req.Process {
			if err := errors.Join(l.Verify(ctx), l.CheckAddresses(ctx, true)); err != nil {
				_ = op.Disable(ctx)
				http.Error(w, "group_hairpin_unavailable", 503)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if l.State.Active {
			if err := op.Disable(ctx); err != nil {
				http.Error(w, "group_hairpin_unavailable", 503)
				return
			}
		}
		// Open the descriptor before making the first EIP local. The callback also
		// checks the saved identity, so an old exit cannot close a new process.
		stop, watchErr := hairpin.WatchExit(req.Process, func() { s.hairpinExited(req.Process) })
		if watchErr != nil {
			http.Error(w, "group_hairpin_peer", 403)
			return
		}
		err = op.Enable(ctx)
		if err != nil {
			stop()
		}
	} else {
		err = op.Disable(ctx)
	}
	if err != nil {
		http.Error(w, "group_hairpin_unavailable", 503)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) hairpinExited(p hairpin.Process) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	if err = s.hairpinOperations(ctx, l, p).Disable(ctx); err != nil {
		s.logf("group hairpin exit cleanup failed: %v", err)
	}
}

// ClearGroupHairpin is a root-only pre-start/pre-maintenance operation. The
// state remains closed for the old process. Only a different current MainPID
// may subsequently enable. The group-only reset unit also runs after a crash.
func ClearGroupHairpin(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("%w: hairpin reset requires root", hairpin.ErrConfig)
	}
	s := &Server{LocalAddrs: LocalAddresses, Systemctl: func(ctx context.Context, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		return string(out), err
	}}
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
	process, lookupErr := hairpin.MainProcess(ctx)
	if process.PID == 0 {
		process = l.State.Process
	}
	if err := errors.Join(s.hairpinOperations(ctx, l, process).Disable(ctx), lookupErr); err != nil {
		return err
	}
	return l.Prepare(ctx)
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
		return errors.New("group_hairpin_unavailable")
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
	if !l.State.Active || hairpin.Current(ctx, p) != nil || l.Verify(ctx) != nil || l.CheckAddresses(ctx, true) != nil {
		return s.hairpinOperations(ctx, l, p).Disable(ctx)
	}
	_, err = hairpin.WatchExit(p, func() { s.hairpinExited(p) })
	return err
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
	if current, err := hairpin.MainProcess(ctx); err != nil || current.PID != 0 {
		return fmt.Errorf("%w: dormant install agent lookup failed or agent exists", hairpin.ErrConfig)
	}
	if err := l.Prepare(ctx); err != nil {
		return err
	}
	if err := l.CheckAddresses(ctx, false); err != nil {
		return err
	}
	return l.Save(hairpin.State{Closed: true})
}
