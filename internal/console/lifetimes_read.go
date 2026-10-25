package console

import (
	"context"

	"github.com/carlosframework/platform/internal/provision"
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
	return provision.ReadRecordJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct, app, host)
}

// observeRecord is one observation of acct/app/host's record under the
// context's judge, for a caller that acts on the exact bytes it read.
func (s *Server) observeRecord(ctx context.Context, acct, app, host string) provision.Observation {
	return provision.JudgeFrom(ctx).Observe(ctx, s.cfg.Releases, acct, app, host)
}

// listRecords is ListRecords under the context's judge.
func (s *Server) listRecords(ctx context.Context, acct, app string, max int) ([]provision.Record, bool, error) {
	return provision.ListRecordsJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct, app, max)
}

// listRecordsStrict is ListRecordsStrict under the context's judge.
func (s *Server) listRecordsStrict(ctx context.Context, acct, app string, max int) ([]provision.Record, map[string]bool, error) {
	return provision.ListRecordsStrictJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct, app, max)
}

// listRecordsComplete is ListRecordsComplete under the context's judge.
func (s *Server) listRecordsComplete(ctx context.Context, acct, app string, max int) ([]provision.Record, bool, []string, error) {
	return provision.ListRecordsCompleteJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct, app, max)
}

// listAllRecordsStrict is ListAllRecordsStrict under the context's judge.
func (s *Server) listAllRecordsStrict(ctx context.Context) ([]provision.Record, map[string]bool, error) {
	return provision.ListAllRecordsStrictJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx))
}

// listAllRecordsTolerant is ListAllRecordsTolerant under the context's judge.
func (s *Server) listAllRecordsTolerant(ctx context.Context) ([]provision.Record, bool, error) {
	return provision.ListAllRecordsTolerantJudged(ctx, s.cfg.Releases, provision.JudgeFrom(ctx))
}
