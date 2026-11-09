package billingtest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// MoneyMovements pages through the Movements at or after from and before
// to, oldest first (ties by id), one counted request per page under
// "MoneyMovements". More than billing.MaxListPages pages is
// billing.ErrIncomplete. Err or MoneyErr fail it.
func (f *Fake) MoneyMovements(ctx context.Context, from, to time.Time) ([]billing.Movement, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var in []billing.Movement
	for _, m := range f.Movements {
		if !m.At.Before(from) && m.At.Before(to) {
			in = append(in, m)
		}
	}
	slices.SortStableFunc(in, func(a, b billing.Movement) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	ids := make([]string, len(in))
	byID := make(map[string]billing.Movement, len(in))
	for i, m := range in {
		ids[i] = m.ID
		byID[m.ID] = m
	}
	if f.MoneyErr != nil && f.Err == nil {
		f.begin("MoneyMovements")
		f.end()
		return nil, f.MoneyErr
	}
	out := []billing.Movement{}
	if err := f.list(ctx, "MoneyMovements", ids, func(id string) {
		out = append(out, byID[id])
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// ChargePayments returns Charges[charge], or billing.ErrNotFound; Err,
// MoneyErr or ChargeErr[charge] fail it.
func (f *Fake) ChargePayments(ctx context.Context, charge string) (billing.ChargeRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begin("ChargePayments")
	defer f.end()
	if f.Err != nil {
		return billing.ChargeRecord{}, f.Err
	}
	if f.MoneyErr != nil {
		return billing.ChargeRecord{}, f.MoneyErr
	}
	if err := f.ChargeErr[charge]; err != nil {
		return billing.ChargeRecord{}, err
	}
	if f.timedOut() {
		return billing.ChargeRecord{}, fmt.Errorf("%w: timed out before headers", billing.ErrNoResponse)
	}
	f.respond(ctx)
	rec, ok := f.Charges[charge]
	if !ok {
		return billing.ChargeRecord{}, billing.ErrNotFound
	}
	rec.Refunds = slices.Clone(rec.Refunds)
	return rec, nil
}
