package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func (cfg ReconcileConfig) poolWithdrawalScope(rt registry.Route, sidecars bool) bool {
	if (cfg.PolicyScope != nil && !cfg.PolicyScope(rt.Account, rt.App)) || !rt.Provisioned || rt.IsSidecar() != sidecars || rt.IsForward() || cfg.ServedPools().Serves(rt.Pool) {
		return false
	}
	if rt.Region == cfg.Region {
		if _, fleet := registry.FleetPlacement(cfg.Region); fleet && rt.FleetBox != "" && rt.FleetBox != cfg.FleetBox {
			return false
		}
		return true
	}
	if sidecars || !everywhereRoute(rt) {
		return false
	}
	_, rf := registry.FleetPlacement(rt.Region)
	_, bf := registry.FleetPlacement(cfg.Region)
	return !rf && !bf
}

func (cfg ReconcileConfig) poolWithdrawalCandidate(rt registry.Route, sidecars bool) bool {
	return cfg.poolWithdrawalScope(rt, sidecars) && !cfg.ClaimEnabled && rt.PoolWithdrawalSupported() && (cfg.KeepParticipant == nil || !cfg.KeepParticipant(rt.Host))
}

func (cfg ReconcileConfig) withdrawalRecord(ctx context.Context, s release.Store, rt *registry.Route) error {
	if rt.IsSidecar() {
		if !ValidSidecarHost(rt.Host, rt.App, rt.Account) {
			return registry.ErrHAChanged
		}
		name, _, _ := strings.Cut(rt.Host, ".")
		rec, err := GetSidecarRecord(ctx, s, rt.Account, rt.App, name)
		if err != nil {
			return err
		}
		if ValidateSidecarShape(*rec) != nil || rec.Host != rt.Host || rec.Region != rt.Region || rec.Pool != rt.Pool || rt.Incarnation != 0 || rt.ServingSeq != 0 {
			return registry.ErrHAChanged
		}
		life, err := SidecarLifetimeEntryOf(*rec)
		if err != nil {
			return err
		}
		if rt.WakeIncarnation != "" && rt.WakeIncarnation != life.ID {
			return registry.ErrHAChanged
		}
		rt.WakeIncarnation = life.ID
		return nil
	}
	obs := cfg.Judge.Observe(ctx, s, rt.Account, rt.App, rt.Host)
	if obs.Err != nil {
		return obs.Err
	}
	if !obs.Present || obs.Verdict != LifetimeValid || obs.Rec == nil {
		return registry.ErrHAChanged
	}
	rec := obs.Rec
	if cfg.Hold != nil {
		if _, _, held := cfg.Hold(*rec); held {
			return registry.ErrHAChanged
		}
	}
	if ValidateShape(*rec) != nil || rec.Retired || rec.KindOrDefault() != rt.Kind || rec.Region != rt.Region || rec.Pool != rt.Pool || rec.Incarnation != rt.Incarnation || rec.MoveSeq != rt.ServingSeq || !cfg.ownsRecord(*rec) || rec.ReplicaAssignment != nil || rec.Role == "replica" || rec.Move != nil || len(rec.Maintenance) != 0 || rec.ActiveRun != nil || rec.Interactive != nil || rec.Demo != nil || rec.DemoClaim != nil || rec.Seed.Unfinished() || rec.Seed.BlocksRun() {
		return registry.ErrHAChanged
	}
	life, err := LifetimeEntryOf(*rec)
	if err != nil {
		return err
	}
	if rt.WakeIncarnation != "" && rt.WakeIncarnation != life.ID {
		return registry.ErrHAChanged
	}
	rt.WakeIncarnation = life.ID
	return nil
}

func (cfg ReconcileConfig) withdrawPools(ctx context.Context, s release.Store, reg *registry.Registry, sidecars bool) {
	routes, err := reg.List()
	if err != nil {
		log.Printf("ha_pool_withdrawal_pending code=registry err=%v", err)
		return
	}
	now := time.Now()
	if cfg.Now != nil {
		now = cfg.Now()
	}
	pools := string(cfg.ServedPools())
	cfg.WithdrawalBackoff.prune(routes, pools)
	for _, rt := range routes {
		if !cfg.poolWithdrawalScope(rt, sidecars) {
			continue
		}
		if cfg.WithdrawalBackoff.deferred(rt, pools, now) {
			continue
		}
		row := rt
		code := ""
		var err error
		switch {
		case !cfg.poolWithdrawalCandidate(rt, sidecars):
			code = "ownership"
		case cfg.DryRun:
			continue
		case cfg.WithdrawPool == nil:
			code = "hook"
		default:
			err = cfg.withdrawalRecord(ctx, freshStore(s), &rt)
			if err != nil {
				code = "record"
				break
			}
			journal, jerr := reg.ImportJournal(rt.Host)
			if jerr != nil || journal != nil {
				err = jerr
				code = "ownership"
				break
			}
			if err = cfg.WithdrawPool(ctx, rt); err != nil {
				code = "proof"
				var pending *poolWithdrawalPendingError
				if errors.As(err, &pending) {
					code = pending.code
				}
				break
			}
			if err = cfg.withdrawalRecord(ctx, freshStore(s), &rt); err != nil {
				code = "record"
				break
			}
			var deleted bool
			deleted, err = reg.DeleteWithdrawnRoute(ctx, rt)
			if err != nil || !deleted {
				code = "changed"
				break
			}
			cfg.WithdrawalBackoff.succeeded(rt.Host)
			if cfg.PoolWithdrawn != nil {
				cfg.PoolWithdrawn()
			}
			log.Printf("ha_pool_withdrawn host=%s", rt.Host)
		}
		if code != "" {
			switch code {
			case "ownership", "hook", "record", "proof", "changed", "shutdown", "fence", "stop", "startup", "cgroup", "release", "lifetime", "duties":
				cfg.WithdrawalBackoff.pending(row, pools, now)
			}
			if err == nil {
				err = PoolWithdrawalPending(code)
			}
			log.Printf("ha_pool_withdrawal_pending code=%s host=%s error=%v", code, rt.Host, err)
		}
	}
}

var errPoolWithdrawalPending = errors.New("ha_pool_withdrawal_pending")

type poolWithdrawalPendingError struct {
	code  string
	cause error
}

func (e *poolWithdrawalPendingError) Error() string {
	return fmt.Sprintf("%s code=%s", errPoolWithdrawalPending, e.code)
}

func (e *poolWithdrawalPendingError) Unwrap() error { return e.cause }

func (e *poolWithdrawalPendingError) Is(target error) bool { return target == errPoolWithdrawalPending }

func PoolWithdrawalPending(code string, cause ...error) error {
	return &poolWithdrawalPendingError{code: code, cause: errors.Join(cause...)}
}

type PoolWithdrawalBackoff struct {
	mu    sync.Mutex
	hosts map[string]poolWithdrawalRetry
}

type poolWithdrawalRetry struct {
	row   registry.Route
	pools string
	after time.Time
	delay time.Duration
}

func poolWithdrawalRetryRow(rt registry.Route) registry.Route {
	var state map[string]json.RawMessage
	if json.Unmarshal([]byte(rt.BuildState), &state) == nil && state != nil {
		delete(state, "read_at")
		if body, err := json.Marshal(state); err == nil {
			rt.BuildState = string(body)
		}
	}
	return rt
}

func (b *PoolWithdrawalBackoff) prune(routes []registry.Route, pools string) {
	if b == nil {
		return
	}
	rows := make(map[string]registry.Route, len(routes))
	for _, rt := range routes {
		rows[rt.Host] = poolWithdrawalRetryRow(rt)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for host, retry := range b.hosts {
		if row, ok := rows[host]; !ok || row != retry.row || pools != retry.pools {
			delete(b.hosts, host)
		}
	}
}

func (b *PoolWithdrawalBackoff) deferred(rt registry.Route, pools string, now time.Time) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.hosts[rt.Host]
	return ok && r.row == poolWithdrawalRetryRow(rt) && r.pools == pools && now.Before(r.after)
}

func (b *PoolWithdrawalBackoff) pending(rt registry.Route, pools string, now time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hosts == nil {
		b.hosts = make(map[string]poolWithdrawalRetry)
	}
	row := poolWithdrawalRetryRow(rt)
	delay := 30 * time.Second
	if previous, ok := b.hosts[rt.Host]; ok && previous.row == row && previous.pools == pools {
		delay = min(previous.delay*2, 5*time.Minute)
	}
	b.hosts[rt.Host] = poolWithdrawalRetry{row: row, pools: pools, after: now.Add(delay), delay: delay}
}

func (b *PoolWithdrawalBackoff) succeeded(host string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.hosts, host)
}
