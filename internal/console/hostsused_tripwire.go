package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The start-up check (nearest-region never-reuse spec §4, plan Task 8). At
// a start with the history active, every record that may hold data must be
// covered by a mark; one that is not (a restore that dropped marks, a
// console below the floor) invalidates the history before the console
// serves a data-kind create. Until the check has passed, data-kind creates
// are refused (S5) and the region switch stays off; a store error is not a
// breach, and the check runs again until it finishes.
//
// While it has not passed, the console deletes no record before the same
// rule has been applied to it (checkBeforeDeletion), and starts no move that
// rests on the history (dataTransferVerdict).
//
// Requests per attempt: a GET of the mode (only until it has been read
// once), a listing of control/hosts-used/ and one of apps/ (a page per
// 1,000 keys), and a GET per record key with no mark, which is every
// static, service and sidecar record. apps/ is every key under every app,
// logs included, so it is the big one: tens to hundreds of pages on a real
// bucket. Once an attempt finishes nothing more is requested. Nothing per
// request.
//
// Timing (#1789). Each listing is one whole-prefix List (the S3 store
// follows S3's continuation tokens to the end) with its own deadline,
// hostsCheckListing; the mode's GET and each record GET have
// hostsCheckRequest. The attempt as a whole has none: a big bucket costs
// the time its pages take, never a failure. The first attempt starts with
// the console; StartHostsCheck waits for it only as long as the start
// allows and leaves it running past that, so creates are admitted the
// moment it finishes. An attempt that fails is tried again after 1 s, then
// 2 s, 4 s and so on, up to hostsTripwireRetry between attempts, until one
// finishes or the console stops.

// hostsCheckRequest bounds each single-object request the check makes: the
// mode's GET, each record GET, and the invalidation's read and write of
// the mode. A small GET or PUT answers in well under a second, so only a
// request that has stopped answering reaches 30 s.
const hostsCheckRequest = 30 * time.Second

// hostsCheckListing bounds each whole-prefix listing. The largest listing
// measured, Tito's fleet's apps/, took about 25 s for about 316 pages
// (#1682); 90 s is more than three times that, and keeps what one hung
// page costs before the immediate retry close to the 1-minute wait before
// #1789. Before #1789 the whole check had main's 20 s.
const hostsCheckListing = 90 * time.Second

// hostsCheckFirstRetry is the wait after the first failed attempt; it
// doubles after each failure, up to hostsTripwireRetry.
const hostsCheckFirstRetry = time.Second

// hostsTripwireRetry is the longest wait between attempts.
const hostsTripwireRetry = time.Minute

// hostsCheckTimeout is the deadline of one single-object request.
func (s *Server) hostsCheckTimeout() time.Duration {
	if s.hosts.request > 0 {
		return s.hosts.request
	}
	return hostsCheckRequest
}

// hostsCheckSleep waits d, or reports false once ctx is done. Tests replace
// it through s.hosts.wait (a fake clock).
func (s *Server) hostsCheckSleep(ctx context.Context, d time.Duration) bool {
	if s.hosts.wait != nil {
		return s.hosts.wait(ctx, d)
	}
	return sleepCtx(ctx, d)
}

// sleepCtx waits d, or reports false once ctx is done.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// hostsCheckList is one whole-prefix listing under hostsCheckListing. A
// listing that fails is the attempt's failure, whatever keys came with the
// error.
func (s *Server) hostsCheckList(ctx context.Context, st release.Store, prefix string) ([]string, error) {
	d := hostsCheckListing
	if s.hosts.listing > 0 {
		d = s.hosts.listing
	}
	rctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	keys, err := st.List(rctx, prefix)
	if err != nil {
		return nil, err
	}
	return keys, nil
}

// hostsCheckCounts is what a passing attempt looked at, for its log line.
type hostsCheckCounts struct {
	marks, keys, records, reads int
}

// hostsTripwire is one attempt of the start-up check, over st. It returns
// nil once the history is verified, is not active, or has been
// invalidated; an error means the attempt could not finish. checked is
// true when it verified an active history.
func (s *Server) hostsTripwire(ctx context.Context, st release.Store) (n hostsCheckCounts, checked bool, err error) {
	if st == nil {
		return n, false, nil
	}
	mode, err := s.hostsModeFrom(ctx, st)
	if err != nil {
		return n, false, err
	}
	if mode != provision.HostsModeActive {
		return n, false, nil
	}
	marked, err := s.hostsCheckMarks(ctx, st)
	if err != nil {
		return n, false, err
	}
	for k := range marked {
		if !strings.HasPrefix(strings.TrimPrefix(k, provision.HostsUsedPrefix), "@") {
			n.marks++ // a hostname's mark, not @mode or @floor
		}
	}
	// A store that does not honour its context (DirStore) can finish the
	// marks listing after a stop: the apps/ listing is not started then.
	if err := ctx.Err(); err != nil {
		return n, false, err
	}
	keys, err := s.hostsCheckList(ctx, st, "apps/")
	if err != nil {
		return n, false, err
	}
	n.keys = len(keys)
	uncovered, err := s.hostsUncovered(ctx, st, marked.has, keys, &n)
	if err != nil {
		return n, false, err
	}
	if uncovered != "" {
		return n, false, s.invalidateHostsIn(ctx, st, msgHostsPageUncovered(uncovered))
	}
	s.hosts.mu.Lock()
	s.hosts.verified = true
	s.hosts.mu.Unlock()
	return n, true, nil
}

// hostsMarks is a listing of the marks: every key under
// control/hosts-used/, @mode and @floor among them.
type hostsMarks map[string]bool

func (m hostsMarks) has(host string) (bool, error) { return m[provision.HostsUsedKey(host)], nil }

// hostsCheckMarks lists the marks st holds.
func (s *Server) hostsCheckMarks(ctx context.Context, st release.Store) (hostsMarks, error) {
	keys, err := s.hostsCheckList(ctx, st, provision.HostsUsedPrefix)
	if err != nil {
		return nil, err
	}
	marked := make(hostsMarks, len(keys))
	for _, k := range keys {
		marked[k] = true
	}
	return marked, nil
}

// hostsUncovered is the check's rule: the first of keys that is a record
// which may hold data and has no mark, or "" when every one is covered.
// Keys that are not records are passed over. It reads a record only when
// its key alone does not settle it, and counts what it saw in n.
func (s *Server) hostsUncovered(ctx context.Context, st release.Store, marked func(host string) (bool, error), keys []string, n *hostsCheckCounts) (string, error) {
	for _, k := range keys {
		if !provision.IsRecordKey(k) {
			continue
		}
		n.records++
		segs := strings.Split(k, "/")
		if segs[3] == "instances" {
			if ok, err := marked(strings.TrimSuffix(segs[4], ".json")); err != nil {
				return "", err
			} else if ok {
				continue
			}
		}
		n.reads++
		rctx, cancel := context.WithTimeout(ctx, s.hostsCheckTimeout())
		raw, _, err := st.Get(rctx, k)
		cancel()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		var body struct {
			Kind string `json:"kind"`
			Host string `json:"host"`
		}
		derr := json.Unmarshal(raw, &body)
		if segs[3] == "sidecars" {
			if derr == nil {
				if ok, err := marked(body.Host); err != nil {
					return "", err
				} else if ok {
					continue
				}
			}
		} else if derr == nil && (body.Kind == "static" || body.Kind == "service") {
			continue
		}
		return k, nil
	}
	return "", nil
}

// checkBeforeDeletion is the start-up check's rule for records about to be
// deleted, applied before the console deletes them while the check has not
// passed (#1952). The check judges the records it finds: a record that lost
// its mark and was deleted first would leave nothing to find, and the check
// would pass over a history that has lost marks. So the breach is found
// here instead, and invalidates the history as the check would have.
//
// keys are the records to be deleted, each a GET of its mark and, unmarked,
// one of the record; with none it is every record of the app, for a sweep
// of its prefix: the marks' listing, the app's two record listings, and a
// GET per unmarked record.
//
// nil means the deletion may go ahead: the history is not active, has
// passed its check, covers these records, or is durably invalidated. An
// error means the deletion must not happen now: something could not be
// read, or the breach is not written yet, and until it is the record is the
// only evidence of it. Once the check has passed this requests nothing.
func (s *Server) checkBeforeDeletion(ctx context.Context, acct, app string, keys ...string) error {
	_, pending, err := s.hostsStanding(ctx)
	if err != nil {
		return fmt.Errorf("console: hosts used: read the mode before deleting a record of %s/%s: %w", acct, app, err)
	}
	if pending {
		st := s.cfg.Releases
		marked := func(host string) (bool, error) {
			if provision.HostsUsedKey(host) == "" {
				return false, nil // no hostname, so no mark
			}
			rctx, cancel := context.WithTimeout(ctx, s.hostsCheckTimeout())
			defer cancel()
			return provision.HostIsUsed(rctx, st, host)
		}
		if len(keys) == 0 {
			marks, err := s.hostsCheckMarks(ctx, st)
			if err != nil {
				return fmt.Errorf("console: hosts used: list the marks before deleting the records of %s/%s: %w", acct, app, err)
			}
			marked = marks.has
			for _, prefix := range []string{provision.RecordsPrefix(acct, app), provision.SidecarsPrefix(acct, app)} {
				ks, err := s.hostsCheckList(ctx, st, prefix)
				if err != nil {
					return fmt.Errorf("console: hosts used: list %s before deleting it: %w", prefix, err)
				}
				keys = append(keys, ks...)
			}
		}
		uncovered, err := s.hostsUncovered(ctx, st, marked, keys, &hostsCheckCounts{})
		if err != nil {
			return fmt.Errorf("console: hosts used: check the records of %s/%s before deleting them: %w", acct, app, err)
		}
		if uncovered != "" {
			if err := s.invalidateHosts(ctx, msgHostsPageUncovered(uncovered)); err != nil && !errors.Is(err, errHostsNotActive) {
				return err
			}
		}
	}
	s.hosts.mu.Lock()
	defer s.hosts.mu.Unlock()
	if s.hosts.latched != "" {
		return fmt.Errorf("console: hosts used: a record of %s/%s is not deleted until the history's invalidation is written: %s", acct, app, s.hosts.latched)
	}
	return nil
}

// runHostsCheck runs the start-up check over st until an attempt finishes
// or ctx is done: at once, then again after each failure with the wait
// doubling from hostsCheckFirstRetry up to hostsTripwireRetry. first, if
// not nil, gets the first attempt's result. It returns once an attempt
// finishes, so a console whose check has passed polls nothing, and once
// ctx is done, so a stop joins it. A latched invalidation's retry
// (persistInvalidation) is detached and not part of what a stop joins.
func (s *Server) runHostsCheck(ctx context.Context, st release.Store, first chan<- error) {
	began := time.Now()
	wait := hostsCheckFirstRetry
	for attempt := 1; ; attempt++ {
		n, checked, err := s.hostsTripwire(ctx, st)
		if first != nil {
			first <- err
			first = nil
		}
		if err == nil {
			if checked {
				log.Printf("console: hosts used: the start-up check passed in %s (attempt %d): %d marks, %d keys under apps/, %d records, %d read", time.Since(began).Round(time.Millisecond), attempt, n.marks, n.keys, n.records, n.reads)
			}
			return
		}
		if ctx.Err() != nil {
			log.Printf("console: hosts used: the start-up check stopped with the console: %v", err)
			return
		}
		d := min(wait, hostsTripwireRetry)
		log.Printf("console: hosts used: the start-up check could not finish: %v (data-kind creates are refused until it does; trying again in %s)", err, d)
		if !s.hostsCheckSleep(ctx, d) {
			return
		}
		wait = min(2*wait, hostsTripwireRetry)
	}
}
