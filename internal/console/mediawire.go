package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediajobs"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/storecfg"
)

// MediaConfig is the part of Config media conversion and browser uploads
// read, embedded in Config so its fields are Config's own
// (cfg.MediaEngine, cfg.StoreBuckets).
type MediaConfig struct {
	// MediaEngine runs media conversion executions (CARLOS_MEDIA_ENGINE,
	// plan 3's ECS adapter). nil is a console with no engine: the
	// conversion door answers not_configured and the pass dispatches
	// nothing. Never called inside a SQLite transaction.
	MediaEngine media.Engine
	// MediaGrants is the conversion role's object access: the door's HEAD
	// of a source, and the pass's grants, result reads and deletes.
	MediaGrants media.Grants
	// MediaLimits are CARLOS_MEDIA_LIMITS; the zero value is
	// media.DefaultLimits().
	MediaLimits media.Limits
	// MediaRegion is the engine's region. The door converts only from
	// stores in it (no_engine_in_region).
	MediaRegion string
	// MediaImage describes the engine image, for system media status.
	MediaImage media.ImageInfo
	// StoreConversion is CARLOS_STORE_CONVERSION=1: this deployment can read
	// and set its stores' bucket settings, which media conversion and
	// browser uploads need (media conversion spec §5.2, §5.6). Off, the
	// uploads verbs refuse.
	StoreConversion bool
	// StoreBuckets reads a store's bucket settings for the provenance check
	// (mediaStoreEligible) and writes the uploads rules. nil when
	// StoreConversion is off. Never called inside a SQLite transaction.
	StoreBuckets storecfg.Buckets
	// StoreAccountID is the deployment's cloud account id, the owner every
	// store bucket must have to pass verification. "" fails that check.
	StoreAccountID string
	// MediaRetry wires media again: set, with everything above unset, when
	// the cloud did not answer at boot (cmd/console's media.go), so rows
	// already running are not left untracked until the next start (branch
	// review round 1, P2-2). StartMediaPass calls it with capped backoff
	// until it answers a configuration, installs that as a successful boot
	// would, and runs the pass. again is true when the cloud still did not
	// answer; an error with again false is a setting that is wrong, and
	// media stays off.
	MediaRetry func(ctx context.Context) (cfg MediaConfig, again bool, err error)
}

// settle is NewServer's check of the media configuration: zero limits
// become media.DefaultLimits(), and limits it cannot run with are refused
// (validMediaLimits).
func (c *MediaConfig) settle() error {
	if c.MediaLimits == (media.Limits{}) {
		c.MediaLimits = media.DefaultLimits()
	}
	return validMediaLimits(c.MediaLimits)
}

// mediaRuntime is the Server's media state, embedded in Server.
type mediaRuntime struct {
	// media is the media conversion job table (internal/mediajobs), built
	// in NewServer over the gated database handle whether or not an engine
	// is configured; mediaLimiter is the door's submission rate.
	media        *mediajobs.Jobs
	mediaLimiter *mediaLimiter
	// mediaBeforeSubmit, when set, runs after the door's checks and before
	// Submit: a test seam for two submissions racing for the last place.
	mediaBeforeSubmit func()
	// mediaPassTicks drives StartMediaPass in place of its ticker
	// (mediapass.go): nil is a tick every media.PassEvery. Tests set it;
	// nothing in production does.
	mediaPassTicks <-chan time.Time
	// mediaPassDone, when set, receives once each StartMediaPass pass has
	// finished, so a test waits on the pass rather than polling. Tests set
	// it; nothing in production does.
	mediaPassDone chan<- struct{}
	// mediaCallTimeout, when positive, replaces the mediajobs bound on each
	// engine, grants and store call (newMediaJobs). Tests set it; nothing
	// in production does.
	mediaCallTimeout time.Duration
	// mediaLate is media's wiring once installed after boot (installMedia);
	// nil until then, and on a console whose boot wired media itself. Read
	// through mediaCfg, mediaJobs and mediaRate.
	mediaLate atomic.Pointer[mediaWiring]
	// mediaRetryWait waits before each MediaRetry attempt; nil is a timer
	// that honours ctx. Tests set it; nothing in production does.
	mediaRetryWait func(ctx context.Context, d time.Duration) error
	// mediaPassRunning is true while a StartMediaPass loop runs.
	mediaPassRunning atomic.Bool
}

// mediaWiring is media's configuration and what is built from it,
// installed whole when MediaRetry answers after boot.
type mediaWiring struct {
	cfg     MediaConfig
	jobs    *mediajobs.Jobs
	limiter *mediaLimiter
}

// mediaCfg is the media configuration in force: the one installed after
// boot, else Config's. Install happens once, from nothing configured to a
// whole configuration, so reads within one request never go backwards.
func (s *Server) mediaCfg() MediaConfig {
	if w := s.mediaLate.Load(); w != nil {
		return w.cfg
	}
	return s.cfg.MediaConfig
}

// mediaJobs is the media job table in force (see mediaCfg).
func (s *Server) mediaJobs() *mediajobs.Jobs {
	if w := s.mediaLate.Load(); w != nil {
		return w.jobs
	}
	return s.media
}

// mediaRate is the door's submission limiter in force (see mediaCfg).
func (s *Server) mediaRate() *mediaLimiter {
	if w := s.mediaLate.Load(); w != nil {
		return w.limiter
	}
	return s.mediaLimiter
}

// installMedia puts cfg in force after boot, exactly as NewServer would
// have: its limits settled and checked, a job table and a limiter built
// from it.
func (s *Server) installMedia(cfg MediaConfig) error {
	cfg.MediaRetry = nil
	if err := cfg.settle(); err != nil {
		return err
	}
	s.mediaLate.Store(&mediaWiring{cfg: cfg, jobs: s.newMediaJobsFor(cfg), limiter: newMediaLimiter(cfg.MediaLimits)})
	return nil
}

// initMedia builds the door's limiter and the job table from s.cfg, once
// NewServer has settled it (MediaConfig.settle).
func (s *Server) initMedia() {
	s.mediaLimiter = newMediaLimiter(s.cfg.MediaLimits)
	s.media = s.newMediaJobs()
}

// consoleStoreGuard is the console's mediajobs.StoreGuard: an app's own
// store walk lock, and its store facts as mediaStoreFacts answers them, so
// dispatch re-reads the bucket's incarnation tag exactly as the door does
// (spec §11 A3).
type consoleStoreGuard struct{ s *Server }

var _ mediajobs.StoreGuard = consoleStoreGuard{}

// Lock takes the app's own store walk lock (env "").
func (g consoleStoreGuard) Lock(account, app string) func() {
	return g.s.storeWalks.lock(account, app, "")
}

// Current is mediaStoreFacts. Dispatch calls it under Lock and outside any
// transaction.
func (g consoleStoreGuard) Current(ctx context.Context, account, app string) (mediajobs.StoreFacts, error) {
	return g.s.mediaStoreFacts(ctx, account, app)
}

// newMediaJobs is the media job table over the console's gated database
// handle (pre-flight F1) with the server's current configuration. A nil
// MediaEngine is a console with no engine: the pass dispatches nothing and
// the door answers not_configured. NewServer calls it; a test that changes
// the media configuration after construction calls it again.
func (s *Server) newMediaJobs() *mediajobs.Jobs { return s.newMediaJobsFor(s.cfg.MediaConfig) }

// newMediaJobsFor is newMediaJobs with cfg's engine, grants and limits.
func (s *Server) newMediaJobsFor(cfg MediaConfig) *mediajobs.Jobs {
	return mediajobs.New(s.store.db, mediajobs.Deps{
		Engine:    cfg.MediaEngine,
		Grants:    cfg.MediaGrants,
		Stores:    consoleStoreGuard{s},
		Allowance: s.mediaAllowance,
		Limits:    cfg.MediaLimits,
		Logf:      log.Printf,
		// A deleted or reaped account's remaining rows are retired by the
		// pass once its tasks are confirmed stopped (Task 7 fix round 2).
		AccountGone: s.mediaAccountGone,
		// 0 in production: the mediajobs bounds (bounds.go).
		CallTimeout: s.mediaCallTimeout,
	})
}

// mediaAccountGone answers whether account is no longer a live account
// here: no row, or a row marked deleted (DeleteAccount, ReapAccount).
func (s *Server) mediaAccountGone(ctx context.Context, account string) (bool, error) {
	acct, err := s.store.AccountBySqid(account)
	if err != nil {
		return false, err
	}
	return acct == nil, nil
}

// validMediaLimits refuses media limits NewServer cannot run with, as the
// PDF limits are refused: every figure positive (a zero PerMinute would
// divide by zero in the limiter), account_minutes at least 0 (0 is no
// limit). media.ParseLimits gives only such limits; this holds for a
// Config built any other way.
func validMediaLimits(l media.Limits) error {
	ok := l.VideoMax > 0 && l.VideoMaxHDR > 0 && l.VideoMaxHi > 0 && l.AudioMax > 0 && l.VideoBytes > 0 && l.AudioBytes > 0 &&
		l.AccountMinutes >= 0 && l.Short > 0 && l.Long > 0 && l.AccountShort > 0 && l.AccountLong > 0 &&
		l.AccountActive > 0 && l.PerMinute > 0 && l.Burst > 0 && l.Queue > 0
	if !ok {
		return errors.New("CARLOS_MEDIA_LIMITS: every limit must be positive (account_minutes may be 0)")
	}
	return nil
}

// mediaAllowance is the account's media_minutes_month, 0 meaning no limit
// (spec §7.3): 0 for the plan-exempt ops account; with no plan catalog the
// deployment's one per-account figure (CARLOS_MEDIA_LIMITS
// account_minutes); else the plan's limit, 0 when it is at least
// sponsorMost (a sponsored account).
func (s *Server) mediaAllowance(ctx context.Context, account string) (int64, error) {
	acct, err := s.store.AccountBySqid(account)
	if err != nil {
		return 0, err
	}
	if acct == nil {
		return 0, fmt.Errorf("console: media allowance: no account %s", account)
	}
	if s.store.planExempt(acct.ID) {
		return 0, nil
	}
	if s.cfg.PlanCatalog == nil {
		return s.mediaCfg().MediaLimits.AccountMinutes, nil
	}
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return 0, err
	}
	minutes := planMediaMinutes(l)
	if minutes >= sponsorMost {
		return 0, nil
	}
	return minutes, nil
}

// planMediaMinutes is the account's effective media_minutes_month.
func planMediaMinutes(l *plans.Limits) int64 { return int64(l.MediaMinutesMonth) }
