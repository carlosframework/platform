package console

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// StartMediaPass runs the media job table's pass (internal/mediajobs Pass)
// once at start and then every media.PassEvery: recover rows with no task
// ARN, track running tasks, dispatch and launch, retire gone accounts,
// clean up and prune (spec §5.3). It holds no state of its own: every pass
// reads its work from media_jobs, so a restart loses nothing.
//
// A console with no media engine returns at once: no row is ever
// admitted there, and none is tracked or launched. A host-claim console
// returns at once too, and says so: both media doors refuse claims mode
// (spec §11 A1), so it has no rows of its own to run.
//
// A console whose boot could not reach the cloud has MediaRetry: this
// worker retries the wiring first (awaitMedia), and once it is installed
// runs the pass in this same goroutine, so there is never a second pass.
func (s *Server) StartMediaPass(ctx context.Context) {
	if s.mediaCfg().MediaEngine == nil {
		// Nothing to run, unless boot could not reach the cloud: then the
		// wiring is retried here first. Not on a host-claim console,
		// which refuses media; and a retry that wires browser uploads
		// alone leaves no pass to run.
		if s.cfg.HostClaim || !s.awaitMedia(ctx) || s.mediaCfg().MediaEngine == nil {
			return
		}
	}
	if s.cfg.HostClaim {
		log.Print("console: media pass: off on a host-claim console, where media conversion is refused")
		return
	}
	// One pass loop per console, however the worker came to start: a
	// second returns at once, so two passes never run side by side (the
	// wiring installed late included).
	if !s.mediaPassRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.mediaPassRunning.Store(false)
	ticks, stop := s.mediaPassTicks, func() {}
	if ticks == nil {
		t := time.NewTicker(media.PassEvery)
		ticks, stop = t.C, t.Stop
	}
	defer stop()
	for {
		if err := s.jobs.Run(ctx, "StartMediaPass", s.mediaPass); err != nil {
			log.Printf("console: media pass: %v", err)
		}
		if s.mediaPassDone != nil {
			select {
			case s.mediaPassDone <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// The wait before each MediaRetry attempt: mediaRetryFirst, doubling to
// mediaRetryMost. The first is short enough that a brief outage at boot
// costs seconds, and the cap keeps a long one to a few cheap calls an
// hour.
const (
	mediaRetryFirst = 10 * time.Second
	mediaRetryMost  = 10 * time.Minute
)

// The deck's console.media.on_after_retry and console.media.retry_refused
// (approved, Luna pass 5), each logged at most once.
const (
	mediaOnAfterRetry = "console: media conversion is on: the cloud answered"
	mediaRetryRefused = "console: media conversion stays off: %v"
)

// mediaRetryDelay is the wait before attempt n (0 for the first).
func mediaRetryDelay(n int) time.Duration {
	d := mediaRetryFirst
	for range n {
		if d *= 2; d >= mediaRetryMost {
			return mediaRetryMost
		}
	}
	return d
}

// awaitMedia retries MediaRetry until it answers, ctx ends, or it names a
// wrong setting, and reports whether media was installed. The cloud's
// first failure was logged at boot, so a further one is not; the outcome
// is logged once.
func (s *Server) awaitMedia(ctx context.Context) bool {
	retry := s.cfg.MediaRetry
	if retry == nil {
		return false
	}
	wait := s.mediaRetryWait
	if wait == nil {
		wait = waitMediaRetry
	}
	for n := 0; ; n++ {
		if wait(ctx, mediaRetryDelay(n)) != nil {
			return false
		}
		cfg, again, err := retry(ctx)
		switch {
		case err == nil:
			if err := s.installMedia(cfg); err != nil {
				log.Printf(mediaRetryRefused, err)
				return false
			}
			log.Print(mediaOnAfterRetry)
			return true
		case ctx.Err() != nil:
			return false
		case !again:
			log.Printf(mediaRetryRefused, err)
			return false
		}
	}
}

// waitMediaRetry waits d, or until ctx ends.
func waitMediaRetry(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// mediaPass is one pass on the console's clock, the one the door stamps
// submissions with.
func (s *Server) mediaPass(ctx context.Context) error {
	return s.mediaJobs().Pass(ctx, s.now())
}

// mediaCheckTimeout bounds each class's CheckRevision in system media
// status.
const mediaCheckTimeout = 5 * time.Second

// mediaStatusClasses are the class rows system media status checks, in the
// order the deck prints them.
var mediaStatusClasses = []media.ClassKey{
	{Preset: media.PresetVideo720p, Class: media.ClassShort},
	{Preset: media.PresetVideo720p, Class: media.ClassLong},
	{Preset: media.PresetAudioAAC, Class: media.ClassShort},
	{Preset: media.PresetAudioAAC, Class: media.ClassLong},
}

// mediaChecks asks the engine's refusal gate about each class's current
// task definition revision, all at once, each bounded by
// mediaCheckTimeout. A class answers "ok"; "refused: <check>" when the
// gate refuses it (*media.Misconfigured), the jobs that dispatch skips;
// or "error: <reason>" when the revision could not be read at all (a
// transport error or the timeout, pre-flight F13), the jobs that wait. A
// console with no engine answers no classes.
func (s *Server) mediaChecks(ctx context.Context) map[string]string {
	out := map[string]string{}
	eng := s.mediaCfg().MediaEngine
	if eng == nil {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, k := range mediaStatusClasses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, mediaCheckTimeout)
			defer cancel()
			v := "ok"
			if err := eng.CheckRevision(cctx, k); err != nil {
				var mis *media.Misconfigured
				if errors.As(err, &mis) {
					v = "refused: " + mis.Check
				} else {
					log.Printf("console: system media status: revision check %s: %v", k, err)
					v = "error: " + err.Error()
				}
			}
			mu.Lock()
			out[k.String()] = v
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// mediaImageAgeDays is how many whole days ago the engine image was built
// (ImageInfo.BuiltAt, RFC 3339), 0 for a build date in the future. ok is
// false when the date is missing or unreadable: the age is unknown, never
// 0 (Task 8 fix round 1, P2).
func mediaImageAgeDays(builtAt string, now time.Time) (days int, ok bool) {
	t, err := time.Parse(time.RFC3339, builtAt)
	if err != nil {
		return 0, false
	}
	if !now.After(t) {
		return 0, true
	}
	return int(now.Sub(t) / (24 * time.Hour)), true
}

// mediaImageCheck is the "image" check of system media status, made when
// an engine is configured: a missing or unreadable build date fails it as
// a check that could not be read, "error: no build date" (the deck's
// cli.system_media.check_error line), since its staleness cannot be told.
const (
	mediaImageCheck  = "image"
	mediaNoBuildDate = "error: no build date"
)
