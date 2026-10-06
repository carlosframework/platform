package hostclaim

import (
	"errors"
	"fmt"
)

var (
	ErrStaleOp      = errors.New("hostclaim: the claim is under a different operation")
	ErrWrongState   = errors.New("hostclaim: transition not legal from the claim's state")
	ErrPendingChore = errors.New("hostclaim: an obligation is pending in a location this operation writes")
)

func RequireOp(id string) func(*Claim) error {
	return func(c *Claim) error {
		if id == "" || c.Op.ID != id {
			return fmt.Errorf("%w: have %q, want %q", ErrStaleOp, c.Op.ID, id)
		}
		return nil
	}
}

// StartGuard is §4: one operation at a time, started from serving, and
// CC11: never over a chore in a region or box the operation will write.
func StartGuard(c *Claim, regions, boxes []string) error {
	if c.Holder == nil || c.Op.Kind != KindServing {
		return fmt.Errorf("%w: kind %q", ErrWrongState, c.Op.Kind)
	}
	inR, inB := set(regions), set(boxes)
	for _, o := range c.Obligations {
		if (o.Region != "" && inR[o.Region]) || (o.Box != "" && inB[o.Box]) {
			return fmt.Errorf("%w: %s %s%s", ErrPendingChore, o.Kind, o.Region, o.Box)
		}
	}
	return nil
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}
