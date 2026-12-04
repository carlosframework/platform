package edge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// claimOwner is the account one claim body names, read as a generic JSON
// object the way serveClaim reads it, not through domains.Claim: a claim of
// a schema newer than this edge still has an account, and refusing to judge
// it would drop the account's own claim from its own listing during a roll.
// A body that does not decode has no account: it is nobody's own.
func claimOwner(body []byte) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return ""
	}
	var account string
	_ = json.Unmarshal(obj["account"], &account)
	return account
}

// cachedClaim is one claim key as the last fold left it.
//
//   - known: account is what the body said at stamp mod.
//   - unread: the latest fold had to read the body (its stamp moved, or it
//     was never read or not yet settled) and could not (a store error, not
//     a not-found). Its ownership is unknown, whatever an older revision
//     said: the claim may have changed hands. An unread entry is never
//     known.
//   - settled: the stamp is old enough to trust as unchanged
//     (claimOwnerSettle). An entry is reused without a GET only when it is
//     known, not unread, settled, and its stamp is the listing's.
type cachedClaim struct {
	mod     time.Time
	settled bool
	known   bool
	unread  bool
	account string
}

// claimOwnerSettle is domains.ClaimCache's modSettle: S3 stamps have
// one-second granularity, so a claim rewritten within the second it was read
// is not trusted as unchanged.
const claimOwnerSettle = 2 * time.Second

// claimFoldTimeout bounds one refresh. The refresh is detached from every
// request, so this is the only thing that stops one stuck on a slow store.
const claimFoldTimeout = 5 * time.Minute

// claimListingsMax and claimListingsPerAccount bound the claim listings an
// edge serves at once, in all and for one account. Vars only so a test can
// lower them.
var (
	claimListingsMax        = 64
	claimListingsPerAccount = 4
)

// claimListingRetryAfter is the Retry-After a refused listing carries, in
// seconds: about one alias pass.
const claimListingRetryAfter = 2

// claimOwnerCache folds the deployment's claim bodies down to their owning
// account, so serveClaimListing can name a fleet's own claims and no others
// (H5-M8). It holds one invariant against request amplification:
//
//   - Admission first (admit): a listing is admitted, globally and for its
//     account, before the edge does any work for it, and holds its slot
//     until its response is written. Past either bound it is refused (503,
//     Retry-After), so one account cannot crowd out another, and the edge's
//     work is bounded by claimListingsMax listings at a time.
//   - One refresh at a time (snapshot): a listing that finds a refresh
//     running waits for it and shares its result; otherwise it starts one.
//     The refresh runs detached, under claimFoldTimeout, so a caller that
//     goes away neither stops it nor throws its reads away.
//   - Publication cannot lose newer progress: the refresh is the only
//     writer, one runs at a time, and each starts from what the last one
//     published, so no older fold can publish over a newer one. A refresh
//     cut off by its deadline publishes what it read (foldClaims), and the
//     next one reads only the rest.
//
// The steady state is one listing and no GETs: a body is read again only
// when its stamp moves (domains.ClaimCache's rules: reuse only on an equal,
// settled stamp; the map is replaced whole each refresh, which evicts a
// detached claim). A store that cannot answer ListMod (test fakes) is folded
// uncached. The map is never mutated once published, so callers read it
// without the lock.
type claimOwnerCache struct {
	mu         sync.Mutex
	entries    map[string]cachedClaim
	inflight   *claimRefresh
	admitted   int
	perAccount map[string]int
}

type claimRefresh struct {
	done    chan struct{}
	waiters int // under claimOwnerCache.mu
	entries map[string]cachedClaim
	err     error
}

// admit takes a listing slot for sqid, or reports that the edge or the
// account is at its bound. release gives the slot back; call it once.
func (c *claimOwnerCache) admit(sqid string) (release func(), ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.admitted >= claimListingsMax || c.perAccount[sqid] >= claimListingsPerAccount {
		return nil, false
	}
	if c.perAccount == nil {
		c.perAccount = map[string]int{}
	}
	c.admitted++
	c.perAccount[sqid]++
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.admitted--
			if c.perAccount[sqid]--; c.perAccount[sqid] <= 0 {
				delete(c.perAccount, sqid)
			}
		})
	}, true
}

// snapshot returns the entries of the refresh running when it is called,
// or of one it starts. ctx bounds only this caller's wait.
func (c *claimOwnerCache) snapshot(ctx context.Context, s release.Store) (map[string]cachedClaim, error) {
	c.mu.Lock()
	run := c.inflight
	if run == nil {
		run = &claimRefresh{done: make(chan struct{})}
		c.inflight = run
		prev := c.entries
		go func() {
			fctx, cancel := context.WithTimeout(context.Background(), claimFoldTimeout)
			defer cancel()
			entries, err := foldClaims(fctx, s, prev)
			c.mu.Lock()
			if entries != nil {
				c.entries = entries
			}
			c.inflight = nil
			c.mu.Unlock()
			run.entries, run.err = entries, err
			close(run.done)
		}()
	}
	run.waiters++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		run.waiters--
		c.mu.Unlock()
	}()
	select {
	case <-run.done:
		if run.err != nil {
			return nil, run.err
		}
		return run.entries, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// foldClaims lists the claims and reads every body prev cannot vouch for.
// A claim gone between the listing and its read is left out (detached); a
// body that fails to read is kept as unread, ownership unknown, and the fold
// goes on: the caller decides what that means (ownClaims). A body whose
// stamp is unchanged since a settled read is not read again, so the account
// that read found still stands; only a revision the fold had to read and
// could not is unknown.
//
// When ctx ends part way, the fold stops reading and returns ctx's error
// together with the entries it has: every body it read, and prev's entry
// for each listed key it did not reach (re-read next fold, since its stamp
// moved or it would have been reused). A failed listing returns nil entries,
// and the caller keeps prev.
func foldClaims(ctx context.Context, s release.Store, prev map[string]cachedClaim) (map[string]cachedClaim, error) {
	var listed []release.KeyMod
	lister, cacheable := s.(release.ModLister)
	if cacheable {
		got, err := lister.ListMod(ctx, domains.ClaimsPrefix)
		if err != nil {
			return nil, err
		}
		listed = got
	} else {
		keys, err := s.List(ctx, domains.ClaimsPrefix)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			listed = append(listed, release.KeyMod{Key: k})
		}
	}
	now := time.Now()
	next := make(map[string]cachedClaim, len(listed))
	var stopped error
	for _, km := range listed {
		if _, ok := canonicalKey(km.Key); !ok || !strings.HasSuffix(km.Key, ".json") {
			continue
		}
		old, had := prev[km.Key]
		if stopped == nil {
			stopped = ctx.Err()
		}
		if stopped != nil {
			if had {
				next[km.Key] = old
			}
			continue
		}
		if had && cacheable && old.known && old.settled && old.mod.Equal(km.Mod) {
			next[km.Key] = old
			continue
		}
		body, _, err := s.Get(ctx, km.Key)
		switch {
		case errors.Is(err, os.ErrNotExist):
			// detached since the listing
		case err != nil && ctx.Err() != nil:
			stopped = ctx.Err()
			if had {
				next[km.Key] = old
			}
		case err != nil:
			next[km.Key] = cachedClaim{mod: km.Mod, unread: true}
		default:
			next[km.Key] = cachedClaim{
				mod: km.Mod, settled: cacheable && now.Sub(km.Mod) >= claimOwnerSettle,
				known: true, account: claimOwner(body),
			}
		}
	}
	return next, stopped
}

// errClaimUnjudged is a claim body the door had to read and could not, so
// whose it is now is unknown. A listing without it could make the box drop
// that claim's rows (it may have passed to this account); one with it could
// name another account's claim. The box's pass fails and changes nothing
// instead.
var errClaimUnjudged = errors.New("a claim that could be this account's cannot be read")

// ownClaims is serveClaimListing's rule over a fold, sorted: every claim
// whose body names sqid, pending ones included, and nothing else. A claim
// whose ownership is unknown (unread) fails the listing (errClaimUnjudged);
// one whose stamp is unchanged since a settled read keeps that read's
// account, so another account's is left out without a GET.
func ownClaims(sqid string, entries map[string]cachedClaim) ([]string, error) {
	out := []string{}
	if sqid == "" {
		return out, nil
	}
	for key, e := range entries {
		switch {
		case e.unread:
			return nil, fmt.Errorf("%s: %w", key, errClaimUnjudged)
		case e.known && e.account == sqid:
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out, nil
}
