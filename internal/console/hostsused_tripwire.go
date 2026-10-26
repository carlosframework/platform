package console

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// The start-up check (nearest-region never-reuse spec §4, plan Task 8). At
// a start with the history active, every record that may hold data must be
// covered by a mark; one that is not (a restore that dropped marks, a
// console below the floor) invalidates the history before the console
// serves a data-kind create. Until the check has passed, data-kind creates
// are refused (S5) and the region switch stays off; a store error is not a
// breach, and the check runs again until it finishes. Cost per start: a
// listing of apps/ and one of control/hosts-used/ (a page per 1,000 keys),
// and a GET per record key with no mark, which is every static and service
// record. Nothing per request.

// hostsTripwireRetry is how long the check waits before running again
// after a store error.
var hostsTripwireRetry = time.Minute

// hostsTripwire is the start-up check. It returns nil once the history is
// verified, is not active, or has been invalidated; an error means the
// check could not finish.
func (s *Server) hostsTripwire(ctx context.Context) error {
	if s.cfg.Releases == nil {
		return nil
	}
	mode, err := s.hostsMode(ctx)
	if err != nil {
		return err
	}
	if mode != provision.HostsModeActive {
		return nil
	}
	marks, err := s.cfg.Releases.List(ctx, provision.HostsUsedPrefix)
	if err != nil {
		return err
	}
	marked := map[string]bool{}
	for _, k := range marks {
		marked[k] = true
	}
	keys, err := s.cfg.Releases.List(ctx, "apps/")
	if err != nil {
		return err
	}
	for _, k := range keys {
		if !provision.IsRecordKey(k) {
			continue
		}
		segs := strings.Split(k, "/")
		if segs[3] == "instances" && marked[provision.HostsUsedKey(strings.TrimSuffix(segs[4], ".json"))] {
			continue
		}
		raw, _, err := s.cfg.Releases.Get(ctx, k)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		var body struct {
			Kind string `json:"kind"`
			Host string `json:"host"`
		}
		derr := json.Unmarshal(raw, &body)
		if segs[3] == "sidecars" {
			if derr == nil && marked[provision.HostsUsedKey(body.Host)] {
				continue
			}
		} else if derr == nil && (body.Kind == "static" || body.Kind == "service") {
			continue
		}
		return s.invalidateHosts(ctx, msgHostsPageUncovered(k))
	}
	s.hosts.mu.Lock()
	s.hosts.verified = true
	s.hosts.mu.Unlock()
	return nil
}

// RunHostsTripwire runs the start-up check every hostsTripwireRetry until it
// finishes.
func (s *Server) RunHostsTripwire(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(hostsTripwireRetry):
		}
		err := s.hostsTripwire(ctx)
		if err == nil {
			return
		}
		log.Printf("console: hosts used: the start-up check could not finish: %v (trying again in %s)", err, hostsTripwireRetry)
	}
}
