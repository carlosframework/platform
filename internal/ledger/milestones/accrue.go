package milestones

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/carlosframework/platform/internal/ledger"
)

// EntriesFunc reads one page of a chain, oldest-agnostic and newest-first —
// exactly the shape apiSession.ledgerEntries returns on the console side.
// It exists so SeenIDs is testable against a fixture and this package never
// needs to import apiSession, which lives in package main. next is nil once
// the walk has reached genesis, matching ledger.Walk's own zero-cursor
// convention; a caller with no HEAD yet (first accrual) returns (nil, nil,
// nil) — an empty first page with no more pages, not an error.
type EntriesFunc func(ctx context.Context, from ledger.Cursor, limit int) ([]ledger.Step, *ledger.Cursor, error)

// SeenIDs walks a chain's WHOLE history, newest to oldest, one
// ledger.MaxWalk page at a time, collecting every payload's "id" field into
// a set (Idempotency #1). Payloads decode non-strictly — additive fields
// this package doesn't know about are tolerated — but an entry with an
// empty id is a hard error naming the offending key: a chain this package
// cannot fully account for must never be partially deduped. More than
// maxWalk entries total is a hard error too (Idempotency #2), and in
// neither failure case does SeenIDs return a partial set — the caller must
// never be handed a seen set that only covers part of the chain.
//
// The second return is the total number of entries walked. SeenIDs itself
// has no way to know whether `entries` stopped early for a legitimate
// reason (genesis) or an illegitimate one (a broken page silently treated
// as "no more") — that requires comparing against the chain's own HEAD
// count, which is the caller's job (apimode.go's ledgerSeenIDs does exactly
// that). Returning the count is what makes that check possible.
func SeenIDs(ctx context.Context, entries EntriesFunc, maxWalk int) (map[string]bool, int, error) {
	seen := make(map[string]bool)
	var cur ledger.Cursor
	total := 0
	for {
		steps, next, err := entries(ctx, cur, ledger.MaxWalk)
		if err != nil {
			return nil, 0, err
		}
		for _, s := range steps {
			total++
			if total > maxWalk {
				return nil, 0, fmt.Errorf("milestones: chain has more than %d entries — it outgrew safe deduplication; this is a hard stop, not a partial scan", maxWalk)
			}
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(s.Entry.Payload, &p); err != nil {
				return nil, 0, fmt.Errorf("milestones: entry %s: unreadable payload: %w", s.Key, err)
			}
			if p.ID == "" {
				return nil, 0, fmt.Errorf("milestones: entry %s has an empty id — cannot safely dedup this chain", s.Key)
			}
			seen[p.ID] = true
		}
		if next == nil || len(steps) == 0 {
			return seen, total, nil
		}
		cur = *next
	}
}
