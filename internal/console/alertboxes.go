package console

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

// What an operator has to settle about managed boxes and money (managed box
// billing, rules 10 to 12). Each is one incident per account, the rule
// naming the account and the members its boxes. They are judged from the
// console's own database, and nothing here stops a box.
const (
	// unpaidBoxesRule fires once the 7 days after a box subscription ended
	// are over and boxes are still there.
	unpaidBoxesRule = "managed_boxes_unpaid"
	// overPlacesRule fires while an account that pays has more boxes of a
	// size than places, or has boxes and never paid for any.
	overPlacesRule = "managed_boxes_over"
)

// managedBoxSignals adds both rules. Where no places are needed they have no
// members, so an open incident closes. While the box prices can't be used or
// the provider hasn't confirmed them, or when a read fails, neither is
// covered and incidents stay as they are.
func (s *Server) managedBoxSignals(ctx context.Context, sig *alertSignals, now time.Time) {
	if s.boxPlacesNeeded() {
		if s.billing.cfg.BoxesBroken || !s.billing.boxesReady.Load() {
			return
		}
		if err := s.addManagedBoxSignals(ctx, sig, now); err != nil {
			alertReadFailed(ctx, fmt.Errorf("managed boxes and places: %w", err))
			return
		}
	}
	sig.cover(unpaidBoxesRule, nil)
	sig.cover(overPlacesRule, nil)
}

func (s *Server) addManagedBoxSignals(ctx context.Context, sig *alertSignals, now time.Time) error {
	accounts, err := s.store.managedBoxAccounts(ctx)
	if err != nil {
		return err
	}
	var out []alertSignal
	for _, sqid := range accounts {
		acct, err := s.store.AccountBySqidContext(ctx, sqid)
		if err != nil {
			return err
		}
		if acct == nil || !s.boxPlacesEnforced(acct) {
			continue
		}
		boxes, err := managedPlacedBoxes(ctx, s.store.db, sqid)
		if err != nil {
			return err
		}
		unpaid, over, err := s.judgeBoxes(ctx, acct, boxes, now)
		if err != nil {
			return err
		}
		for _, b := range boxes {
			for _, r := range []struct {
				kind   string
				firing bool
			}{{unpaidBoxesRule, unpaid}, {overPlacesRule, over[b.Size]}} {
				out = append(out, alertSignal{Key: alertKey{alertScopeFleet, metrics.RuleFor(r.kind, sqid), b.Fleet + "/" + b.Label},
					Level: alertRuleLevel(r.kind), Firing: r.firing, At: now})
			}
		}
	}
	for _, sg := range out {
		sig.add(sg)
	}
	return nil
}

// judgeBoxes is whether the 7 days are over for boxes nobody pays for, and,
// for an account that pays or never did, the sizes it has too many of. The
// places are the ones bought: a renewal still being retried keeps them.
func (s *Server) judgeBoxes(ctx context.Context, acct *Account, boxes []managedBox, now time.Time) (unpaid bool, over map[string]bool, err error) {
	paid, err := s.store.BoxBilling(ctx, acct.ID)
	if err != nil {
		return false, nil, err
	}
	if paid.ended() {
		states, err := s.store.CapStatesContext(ctx, acct.ID)
		for _, st := range states {
			unpaid = unpaid || st.Cap == capUnpaidBoxes && paid.lapsed(st) && boxLapseStage(st, now) == "boxes_due"
		}
		return unpaid, nil, err
	}
	left := map[string]int{}
	if paid != nil {
		left = maps.Clone(paid.Places)
	}
	over = map[string]bool{}
	for _, b := range boxes {
		if left[b.Size]--; left[b.Size] < 0 {
			over[b.Size] = true
		}
	}
	return false, over, nil
}

// managedBoxAccounts is every account with a managed box that isn't
// terminated.
func (s *Store) managedBoxAccounts(ctx context.Context) ([]string, error) {
	return s.managedStrings(ctx, `SELECT DISTINCT account FROM managed_boxes WHERE state!='terminated' ORDER BY account`)
}

// managedBoxKeys is every managed box there ever was, as "fleet/label".
func (s *Store) managedBoxKeys() (map[string]bool, error) {
	keys, err := s.managedStrings(context.Background(), `SELECT fleet || '/' || label FROM managed_boxes`)
	out := map[string]bool{}
	for _, k := range keys {
		out[k] = true
	}
	return out, err
}

func (s *Store) managedStrings(ctx context.Context, q string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
