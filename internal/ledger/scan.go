package ledger

// The all-or-nothing whole-chain scan. Every accrual tool has the same
// shape of question — "what have I already appended?" — and the same
// non-negotiable answer to a chain it cannot fully read: refuse. Milestones
// dedups on a set of ids, carbon on non-overlapping intervals, contributors
// on "is this different from the head snapshot"; what they share is that a
// dedup decision made against half a chain is not a dedup decision. That
// guarantee is written once, here, rather than re-derived per feed.
//
// Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md §2.5, and
// the "all-or-nothing chain accounting" constraint carried from Plan 2.

import (
	"context"
	"fmt"
)

// PageFunc reads one page of a chain, newest first, resuming from `from`.
// Implemented by the console read door on a credential-less machine and by a
// direct Walk on a box. next is nil at genesis.
type PageFunc func(ctx context.Context, from Cursor, limit int) ([]Step, *Cursor, error)

// ScanAll walks a WHOLE chain from `from`, MaxWalk-sized page by page,
// handing every step to visit. All-or-nothing: more than maxWalk entries, a
// page error, or a visit error returns (0, err) and NO partial state — a
// dedup decision made against half a chain is not a dedup decision. Returns
// the number of entries walked, which is what lets a caller cross-check
// against HEAD's own count.
//
// ScanAll itself cannot tell a legitimate stop (genesis) from an
// illegitimate one (a page that broke and came back empty), because both
// look like "no more". Only the chain's own HEAD count can, which is why
// the walked count is returned rather than swallowed — see apimode.go's
// ledgerScan, which seeds `from` with HEAD's cursor precisely so that
// comparison is between the same two things.
func ScanAll(ctx context.Context, page PageFunc, from Cursor, maxWalk int, visit func(Step) error) (int, error) {
	cur := from
	total := 0
	for {
		steps, next, err := page(ctx, cur, MaxWalk)
		if err != nil {
			return 0, err
		}
		for _, s := range steps {
			total++
			if total > maxWalk {
				return 0, fmt.Errorf("ledger: chain has more than %d entries — it outgrew safe deduplication; this is a hard stop, not a partial scan", maxWalk)
			}
			if err := visit(s); err != nil {
				return 0, err
			}
		}
		if next == nil || len(steps) == 0 {
			return total, nil
		}
		cur = *next
	}
}
