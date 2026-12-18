package host

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

var armedMintGuard atomic.Pointer[mintGuard]

func armRouteGuards(svc *activator.Service, reg *registry.Registry, ctl *instancectl.Client, swept func() bool) {
	armedPoolWithdrawal.Store(svc)
	armedMintGuard.Store(&mintGuard{svc: svc, reg: reg, control: ctl, swept: swept, query: systemctlOutput})
}

type mintGuard struct {
	svc *activator.Service
	reg interface {
		Get(string) (*registry.Route, error)
	}
	control *instancectl.Client
	swept   func() bool
	query   func(context.Context, ...string) (string, error)
}

// guard runs under reconcileMu. Never wait here for a wake or a
// checkpoint to finish: initiate retirement and retry on the next pass.
func (g *mintGuard) guard(ctx context.Context, host string, insert func() error) error {
	deferMint := func(unit, reason string) error {
		log.Printf("host_mint_deferred host=%s unit=%s reason=%s", host, unit, reason)
		return errors.New("host mint deferred: " + reason)
	}
	if !g.swept() {
		return deferMint("-", "startup")
	}
	if row, err := g.reg.Get(host); err != nil || row != nil {
		return deferMint("-", "registry")
	}
	// This is the activator's exclusive fence, also used for seed
	// preparation. Only this token can lift it, even on cancellation.
	attempt, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	fence, err := g.svc.AcquireSeedExclusion(attempt, host, nil)
	cancel()
	if err != nil {
		return deferMint("-", "fence")
	}
	defer fence.Release()
	if !fence.MintIdle() {
		// RetireExcept skips standalone workers. Bounce stops these too,
		// joining their respawns and the instance's co-spawned sidecars.
		if row, err := g.reg.Get(host); err != nil || row != nil {
			return deferMint("-", "registry")
		}
		g.svc.Bounce(host)
		return deferMint("-", "draining")
	}
	barrier, err := g.control.HoldMintBarrier(ctx, host)
	if errors.Is(err, instancectl.ErrMintStarting) {
		return deferMint("-", "starting")
	}
	if err != nil {
		return deferMint("-", "controller")
	}
	defer barrier.Release()
	check, done := context.WithTimeout(ctx, instancectl.DeadlineReady)
	defer done()
	unit, why := g.busyUnit(check, host)
	if barrier.Lost() {
		return deferMint("-", "controller")
	}
	if why != "" {
		if unit != "" {
			// Recheck absence before asking for a stop. A racing writer
			// must never have its new launch stopped by this pass.
			if row, err := g.reg.Get(host); err != nil || row != nil {
				return deferMint(unit, "registry")
			}
			if err := g.stop(check, host, unit); err != nil {
				return deferMint(unit, "stop")
			}
			return deferMint(unit, why)
		}
		return deferMint("-", why)
	}
	if check.Err() != nil || !fence.MintIdle() {
		return deferMint("-", "draining")
	}
	if err := insert(); err != nil {
		return deferMint("-", "insert")
	}
	return nil
}

// Jobs first: any already queued start that finishes before that read
// is visible in the subsequent unit list. No new start or egress restart
// can enter while the controller barrier is held.
func (g *mintGuard) busyUnit(ctx context.Context, host string) (string, string) {
	esc := instancectl.Escape(provision.InstanceID(host))
	for _, verb := range []string{"list-jobs", "list-units"} {
		args := []string{verb, "--plain", "--full", "--no-legend", "--no-pager"}
		if verb == "list-units" {
			args = append(args, "--all", "carlos-instance*@*.service")
		}
		out, err := g.query(ctx, args...)
		if err != nil {
			return "", "unreadable"
		}
		for line := range strings.SplitSeq(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			if len(fields) < 4 {
				return "", "unreadable"
			}
			unit := fields[0]
			if verb == "list-jobs" {
				unit = fields[1]
			}
			_, id, ok := instancectl.ParseUnitName(unit)
			if !ok {
				if strings.HasPrefix(unit, "carlos-instance") && strings.Contains(unit, "@") {
					return "", "unreadable"
				}
				continue
			}
			if id != esc {
				continue
			}
			if verb == "list-jobs" {
				return unit, "job"
			}
			switch fields[2] {
			case "inactive", "failed":
			case "active", "activating", "deactivating", "reloading", "refreshing", "maintenance":
				return unit, "active"
			default:
				return "", "unreadable"
			}
		}
	}
	return "", ""
}

// Existing stop verbs reconstruct their own unit from the host, role,
// generation and worker. Never pass a systemd output line to root.
func (g *mintGuard) stop(ctx context.Context, host, unit string) error {
	role, _, _ := instancectl.ParseUnitName(unit)
	if instancectl.IsRootfsUnit(unit) {
		_, gen, _ := instancectl.ParseRootfsGenUnitName(unit)
		_, worker, _ := instancectl.ParseWorkerUnitName(unit)
		return g.control.StopRootfs(ctx, host, role, gen, worker, false)
	}
	if _, gen, ok := instancectl.ParseGenUnitName(unit); ok {
		return g.control.StopGen(ctx, host, gen, false)
	}
	if role == instancectl.RoleGVisorRun {
		role = instancectl.RoleRun
	}
	return g.control.Stop(ctx, host, role)
}
