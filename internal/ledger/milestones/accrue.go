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
//
// It is an ALIAS of ledger.PageFunc, not a distinct type: carbon and
// contributors read the same door through the same shape, and the walk that
// reads it is now ledger.ScanAll. An alias keeps every existing caller and
// fixture compiling while there is exactly one page-reading contract in the
// deployment.
type EntriesFunc = ledger.PageFunc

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
//
// The walk itself — paging, the maxWalk bound, and the rule that a failure
// yields no partial state — is ledger.ScanAll's; what stays here is the one
// thing that is about MILESTONES: an entry's id is the dedup key, and an
// entry without one cannot be deduped at all. Carbon dedups on intervals and
// contributors on snapshot equality through the same walk.
func SeenIDs(ctx context.Context, entries EntriesFunc, maxWalk int) (map[string]bool, int, error) {
	seen := make(map[string]bool)
	total, err := ledger.ScanAll(ctx, entries, ledger.Cursor{}, maxWalk, CollectID(seen))
	if err != nil {
		// No partial set, ever: ScanAll's own contract, restated at the
		// boundary because `seen` is a map the visit above has been filling.
		return nil, 0, err
	}
	return seen, total, nil
}

// CollectID is that visit on its own, so a caller doing the HEAD
// cross-check itself (apimode.go's ledgerScan, which seeds the walk from
// HEAD's own cursor) collects the same ids under the same two refusals
// rather than keeping a second copy of them. The map is filled as the walk
// proceeds and is only meaningful if the scan returns nil — the
// all-or-nothing guarantee is the scanner's, and it is the reason nothing
// here tries to undo a partial fill.
func CollectID(seen map[string]bool) func(ledger.Step) error {
	return func(s ledger.Step) error {
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(s.Entry.Payload, &p); err != nil {
			return fmt.Errorf("milestones: entry %s: unreadable payload: %w", s.Key, err)
		}
		if p.ID == "" {
			return fmt.Errorf("milestones: entry %s has an empty id — cannot safely dedup this chain", s.Key)
		}
		seen[p.ID] = true
		return nil
	}
}
