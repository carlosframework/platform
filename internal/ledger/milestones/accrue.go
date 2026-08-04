package milestones

import (
	"encoding/json"
	"fmt"

	"github.com/carlosframework/platform/internal/ledger"
)

// EntriesFunc reads one page of a chain, oldest-agnostic and newest-first —
// exactly the shape apiSession.ledgerEntries returns on the console side.
// It exists so CollectID's walk is testable against a fixture without this
// package needing to import apiSession, which lives in package main. next
// is nil once the walk has reached genesis, matching ledger.Walk's own
// zero-cursor convention; a caller with no HEAD yet (first accrual) returns
// (nil, nil, nil) — an empty first page with no more pages, not an error.
//
// It is an ALIAS of ledger.PageFunc, not a distinct type: carbon and
// contributors read the same door through the same shape, and the walk that
// reads it is now ledger.ScanAll. An alias keeps every existing caller and
// fixture compiling while there is exactly one page-reading contract in the
// deployment.
type EntriesFunc = ledger.PageFunc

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
