package ledger

// The chain walk, in one place. Verify, the console's read door, and every
// accrual tool that dedups against what it already appended all read a chain
// the same way — so they read it through the same function, and the three
// checks that make a read trustworthy (prefix pin, re-hash, ledger name) are
// written once rather than re-derived by each caller.
//
// Spec: docs/superpowers/specs/2026-08-03-open-ledgers-design.md §2.5.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// MaxWalk bounds one Walk call — and therefore one read-door response. A
// chain is unbounded; a request answering from one is not. Callers that want
// more than a page get it the way the chain is shaped: by asking again from
// the cursor they were handed.
const MaxWalk = 200

// MaxWalkBytes bounds one Walk call by SIZE as well as by count. MaxWalk
// entries of MaxPayload each is ~12.8 MiB, which is a response body no
// reader asked for and no client should have to buffer. The budget is
// checked AFTER each entry is appended, so a single oversized entry still
// comes back alone: a page that could return nothing would be a walk that
// cannot make progress.
const MaxWalkBytes = 2 << 20

// ErrChain marks a failure of the chain's own integrity — a key outside this
// ledger, bytes that don't hash to what the chain claims, an entry naming
// another ledger, an unparseable entry or HEAD. It is deliberately NOT a
// store error: "the bucket is unreachable" invites a retry and "these bytes
// are not what the chain says they are" never should. The get failure path
// carries no ErrChain for exactly that reason — a missing HEAD stays
// os.ErrNotExist all the way out to the read door's 404.
var ErrChain = errors.New("ledger: chain integrity failure")

// Cursor names a position in a chain: a key plus the sha the CHAIN claims
// for it. Both halves are required together; a key without its expected sha
// cannot be integrity-checked, and this package never returns unchecked
// bytes. The zero Cursor means "start at HEAD" on the way in and "genesis,
// there is no more" on the way out.
type Cursor struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
}

func (c Cursor) zero() bool { return c.Key == "" && c.SHA256 == "" }

// Step is one verified entry: the key it was read from, the sha its stored
// bytes actually hash to (which is also what the chain claimed, or the walk
// would have failed), and the decoded entry.
type Step struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
	Entry  Entry  `json:"entry"`
}

// Walk returns up to limit entries walking BACK from `from` (or from HEAD
// when from is the zero Cursor), newest first, plus the cursor to continue
// from — zero once the walk has reached genesis.
//
// Every key is pinned to Prefix(sqid,app,name)+"entries/", every entry's
// bytes are re-hashed against the sha the chain claims for them, and every
// entry must name this ledger. Those are the same three checks Verify made,
// because they now ARE Verify's checks: the walk follows keys the CHAIN
// supplies (HEAD.json's head_key, then each entry's prev_key), so those keys
// are exactly as trustworthy as the bytes under verification. Pinning them
// to this ledger's own entries/ prefix is what stops a chain from grafting
// another ledger's history — or any other object in the bucket — onto its
// own and still reading clean: every hash would agree, because the hashes
// are only ever checked against what the chain itself claims.
//
// The page is bounded twice: by limit, and by MaxWalkBytes over the entry
// bytes actually read. Hitting either is an ordinary short page — the
// returned cursor says where to resume, and a caller that pages until the
// cursor comes back zero (Verify, ScanAll) sees no difference at all.
//
// An error returns NO steps. A caller must never have to decide whether a
// partial page from a failed walk is safe to use. Every integrity failure
// wraps ErrChain; a store failure never does.
func Walk(ctx context.Context, get Getter, sqid, app, name string, from Cursor, limit int) ([]Step, Cursor, error) {
	if limit < 1 || limit > MaxWalk {
		return nil, Cursor{}, fmt.Errorf("ledger: walk limit %d out of range 1..%d", limit, MaxWalk)
	}

	cur := from
	switch {
	case cur.zero():
		hb, err := get(ctx, HeadKey(sqid, app, name))
		if err != nil {
			// Returned unwrapped: a missing HEAD is os.ErrNotExist and the
			// read door answers it 404, which only works if errors.Is still
			// sees it.
			return nil, Cursor{}, err
		}
		var head Head
		if err := json.Unmarshal(hb, &head); err != nil {
			return nil, Cursor{}, fmt.Errorf("ledger: HEAD corrupt: %w: %w", err, ErrChain)
		}
		cur = Cursor{Key: head.HeadKey, SHA256: head.HeadSHA256}
	case cur.Key == "" || cur.SHA256 == "":
		return nil, Cursor{}, fmt.Errorf("ledger: cursor needs both a key and the sha the chain claims for it")
	}

	want := Prefix(sqid, app, name) + "entries/"
	steps := make([]Step, 0, limit)
	pageBytes := 0
	for cur.Key != "" && len(steps) < limit {
		if !strings.HasPrefix(cur.Key, want) {
			return nil, Cursor{}, fmt.Errorf("ledger: %s: chain leaves ledger %q — key is outside %s: %w", cur.Key, name, want, ErrChain)
		}
		eb, err := get(ctx, cur.Key)
		if err != nil {
			// Deliberately NOT ErrChain: a store that cannot answer has said
			// nothing about the chain's integrity, and the read door's 404
			// needs errors.Is(err, os.ErrNotExist) to keep reaching it.
			return nil, Cursor{}, fmt.Errorf("ledger: %s: %w", cur.Key, err)
		}
		if got := SHA256Hex(eb); got != cur.SHA256 {
			return nil, Cursor{}, fmt.Errorf("ledger: %s: sha %s, chain says %s — bytes were altered: %w", cur.Key, got, cur.SHA256, ErrChain)
		}
		var e Entry
		if err := json.Unmarshal(eb, &e); err != nil {
			return nil, Cursor{}, fmt.Errorf("ledger: %s corrupt: %w: %w", cur.Key, err, ErrChain)
		}
		if e.Ledger != name {
			return nil, Cursor{}, fmt.Errorf("ledger: %s: entry names ledger %q, walking %q: %w", cur.Key, e.Ledger, name, ErrChain)
		}
		steps = append(steps, Step{Key: cur.Key, SHA256: cur.SHA256, Entry: e})
		cur = Cursor{Key: e.PrevKey, SHA256: e.PrevSHA256}
		// The size bound, counted on the bytes actually read and checked AFTER
		// the append — an entry bigger than the whole budget still comes back
		// alone rather than making the walk unable to move. Stopping here is
		// an ordinary short page: cur already names where to resume, and the
		// resume contract has covered short pages since limit existed.
		pageBytes += len(eb)
		if pageBytes >= MaxWalkBytes {
			break
		}
	}
	// Genesis is prev_key "". Normalised to the ZERO cursor here so "there is
	// no more" is one value a caller can compare against, even when a genesis
	// entry carries a stray prev_sha256 with no key to go with it.
	if cur.Key == "" {
		return steps, Cursor{}, nil
	}
	return steps, cur, nil
}
