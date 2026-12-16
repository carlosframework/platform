package console

import (
	"context"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The console's instance-record readers (self-serve moves plan 1, Task 6).
// Every instance-record read in the console goes through one of these, and
// each takes its judge from the context: recordCtx installs s.judge on a unit
// admitted on, and nothing on a unit admitted before or on a host-claim
// console. So the cutover gate is the one place that decides judging. Under a
// judge a record its slot no longer vouches for reads as absent; with no
// judge each wrapper is today's unjudged reader exactly.
//
// TestNoUnjudgedRecordReads (lifetimes_audit_test.go) holds the console, host
// and provision packages to this.

// readRecord is GetRecordETag under the context's judge: a stale record, a
// tombstone or an absent one is os.ErrNotExist, a corrupt body
// provision.ErrRecordCorrupt, and a read that could not be judged its error.
func (s *Server) readRecord(ctx context.Context, acct, app, host string) (*provision.Record, string, error) {
	return readRecordIn(ctx, s.cfg.Releases, acct, app, host)
}

// readRecordIn is readRecord from st.
func readRecordIn(ctx context.Context, st release.Store, acct, app, host string) (*provision.Record, string, error) {
	return provision.ReadRecordJudged(ctx, st, provision.JudgeFrom(ctx), acct, app, host)
}

// observeRecord is one observation of acct/app/host's record under the
// context's judge, for a caller that acts on the exact bytes it read.
func (s *Server) observeRecord(ctx context.Context, acct, app, host string) provision.Observation {
	return observeRecordIn(ctx, s.cfg.Releases, acct, app, host)
}

// observeRecordIn is observeRecord from st.
func observeRecordIn(ctx context.Context, st release.Store, acct, app, host string) provision.Observation {
	return provision.JudgeFrom(ctx).Observe(ctx, st, acct, app, host)
}

// listRecords is ListRecords under the context's judge, read as
// listRecordsComplete reads.
func (s *Server) listRecords(ctx context.Context, acct, app string, max int) ([]provision.Record, bool, error) {
	recs, truncated, _, err := s.listRecordsComplete(ctx, acct, app, max)
	return recs, truncated, err
}

// listRecordsStrict is ListRecordsStrict under the context's judge.
func (s *Server) listRecordsStrict(ctx context.Context, acct, app string, max int) ([]provision.Record, map[string]bool, error) {
	return provision.ListRecordsStrictJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct, app, max)
}

// listRecordsComplete is provision.ListRecordsCompleteJudged under the
// context's judge, with each host read on its own, readConcurrency hosts at
// a time: the same listing, the same reads (a host's record, then under a
// judge its slot, in that order, as Observe makes them), and the same
// records, truncation and skipped hosts in the same order.
// TestListRecordsCompleteMatchesProvision holds the two together.
func (s *Server) listRecordsComplete(ctx context.Context, acct, app string, max int) ([]provision.Record, bool, []string, error) {
	return listRecordsCompleteIn(ctx, s.cfg.Releases, acct, app, max)
}

// listRecordsCompleteIn is listRecordsComplete from st.
func listRecordsCompleteIn(ctx context.Context, st release.Store, acct, app string, max int) ([]provision.Record, bool, []string, error) {
	j := provision.JudgeFrom(ctx)
	if max < 0 {
		max = 0
	}
	hosts, err := provision.ListRecordHosts(ctx, st, acct, app)
	if err != nil {
		return nil, false, nil, err
	}
	truncated := len(hosts) > max
	if truncated {
		hosts = hosts[:max]
	}
	type read struct {
		rec  *provision.Record
		drop bool // a stale body: left out without a word
	}
	reads := make([]read, len(hosts))
	forEachLimit(len(hosts), readConcurrency, func(i int) {
		host := hosts[i]
		if j == nil {
			// ListRecordsComplete's read: any error skips the host.
			if rec, _, err := provision.ReadRecordJudged(ctx, st, nil, acct, app, host); err == nil {
				reads[i].rec = rec
			}
			return
		}
		obs := j.Observe(ctx, st, acct, app, host)
		switch {
		case obs.Present && obs.Verdict == provision.LifetimeStale:
			reads[i].drop = true
		case obs.Verdict == provision.LifetimeUnreadable || obs.Verdict == provision.LifetimeCorrupt:
		case !obs.Present || obs.Rec == nil || obs.Rec.Retired:
		default:
			reads[i].rec = obs.Rec
		}
	})
	var recs []provision.Record
	var skipped []string
	for i, r := range reads {
		switch {
		case r.drop:
		case r.rec == nil:
			skipped = append(skipped, hosts[i])
		default:
			recs = append(recs, *r.rec)
		}
	}
	return recs, truncated, skipped, nil
}

// listAllRecordsStrict is ListAllRecordsStrict under the context's judge.
func (s *Server) listAllRecordsStrict(ctx context.Context) ([]provision.Record, map[string]bool, error) {
	return provision.ListAllRecordsStrictJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx))
}

// listAllRecordsTolerant is ListAllRecordsTolerant under the context's judge.
func (s *Server) listAllRecordsTolerant(ctx context.Context) ([]provision.Record, bool, error) {
	return provision.ListAllRecordsTolerantJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx))
}
