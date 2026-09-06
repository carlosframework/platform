package host

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/version"
)

// systemLeg is the sandboxed half of the platform self-update (spec §4):
// notice the channel pointer, fetch and verify the artifact into /data, ask
// root. Two entry points so the spread has something to run it: observe on
// a serial move (and hourly), tick every 2 s with no store read.
type systemLeg struct {
	store    release.Store
	pub      ed25519.PublicKey
	channel  string
	platform string
	build    string
	dataDir  string
	optDir   string

	now    func() time.Time
	jitter func(time.Duration) time.Duration

	pending      *systemPending
	lastTouch    time.Time
	lastObserve  time.Time
	backoffUntil time.Time
	backoff      time.Duration

	observeHook func() // test seam
}

// systemPending is the one promote this box is working on: what observe
// decided, and when tick may act on it.
type systemPending struct {
	version    string
	promotedAt time.Time
	noop       bool
	artifact   release.SystemArtifact
	deadline   time.Time
	requested  bool
}

const systemObserveEvery = time.Hour

func newSystemLeg(store release.Store, pub ed25519.PublicKey, getenv func(string) string, dataDir, optDir string) *systemLeg {
	return &systemLeg{
		store: store, pub: pub, channel: systemChannel(getenv),
		platform: runtime.GOOS + "-" + runtime.GOARCH, build: version.Build,
		dataDir: dataDir, optDir: optDir,
		now:    time.Now,
		jitter: func(spread time.Duration) time.Duration { return rand.N(spread + 1) },
	}
}

// observe reads the pointer and decides. It never blocks on a download:
// that happens in tick, after the spread.
func (l *systemLeg) observe(ctx context.Context) {
	if l.observeHook != nil {
		l.observeHook()
		return
	}
	now := l.now()
	l.lastObserve = now
	p, _, err := release.GetSystemPointer(ctx, l.store, l.pub, release.SystemComponentRouter, l.channel)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("agent: system pointer %s: %v", l.channel, err)
		}
		return
	}
	seen, _ := readSystemSeen(l.optDir)
	if wm, ok := seen[l.channel]; ok && p.PromotedAt.Before(wm) {
		return // root would refuse it as a replay
	}
	if res, _ := readSystemResult(l.optDir); res.matches(l.channel, p.Current.Version, p.PromotedAt) && res.terminal() {
		l.forget(p.Current.Version)
		return // refuse to repeat a failure
	}
	noop := p.Current.Version == l.build
	if noop {
		if wm, ok := seen[l.channel]; ok && !p.PromotedAt.After(wm) {
			return // nothing to do, and root has seen this promote
		}
	}
	art, ok := p.Current.Artifacts[l.platform]
	if !ok && !noop {
		if l.pending == nil || l.pending.version != p.Current.Version {
			log.Printf("agent: system pointer %s names %s with no artifact for %s — not for this box", l.channel, p.Current.Version, l.platform)
		}
		return
	}
	if l.pending != nil && l.pending.version == p.Current.Version && l.pending.promotedAt.Equal(p.PromotedAt) {
		return // already pending; keep its deadline
	}
	l.pending = &systemPending{version: p.Current.Version, promotedAt: p.PromotedAt, noop: noop, artifact: art,
		deadline: now.Add(l.jitter(p.SpreadDuration()))}
	if noop {
		// Nothing to install and nothing to spread: root only needs to
		// record the watermark, so it may as well hear about it now.
		l.pending.deadline = now
	}
}

// tick fires a pending request whose deadline has passed and re-touches an
// unanswered one every minute. It reads no store except for the one fetch.
func (l *systemLeg) tick(ctx context.Context, now time.Time) {
	switch {
	case l.lastObserve.IsZero():
		// First tick after arming: start the hourly clock rather than
		// observe. The serial poll above is what makes a fresh promote
		// early; this floor is only the backstop for a promote that
		// landed while nobody bumped the serial.
		l.lastObserve = now
	case now.Sub(l.lastObserve) >= systemObserveEvery:
		l.observe(ctx)
	}
	p := l.pending
	if p == nil {
		return
	}
	if res, _ := readSystemResult(l.optDir); res.matches(l.channel, p.version, p.promotedAt) {
		switch {
		case res.terminal():
			l.forget(p.version)
			return
		case res.Outcome == systemOutcomeNoted:
			l.pending = nil
			return
		case res.Outcome == systemOutcomeDeferred && res.At.After(p.deadline):
			// root could not reach the store; try again with backoff
			if l.backoff == 0 {
				l.backoff = fastBackoffBase
			} else if l.backoff < fastBackoffCap {
				l.backoff *= 2
			}
			p.deadline = now.Add(l.backoff)
			p.requested = false
		}
	}
	if now.Before(p.deadline) || now.Before(l.backoffUntil) {
		return
	}
	if !p.requested {
		if !p.noop {
			if err := l.fetch(ctx, p); err != nil {
				log.Printf("agent: system update %s: %v", p.version, err)
				os.Remove(systemCachePath(l.dataDir, p.version))
				l.backoffUntil = now.Add(fastBackoffBase)
				return
			}
		}
		if err := l.writeRequest(p, now); err != nil {
			log.Printf("agent: system update %s: request: %v", p.version, err)
			return
		}
		p.requested = true
	}
	if now.Sub(l.lastTouch) >= systemRequestEvery {
		if err := os.WriteFile(filepath.Join(l.dataDir, systemRequestMarker), []byte(now.UTC().Format(time.RFC3339Nano)+"\n"), 0o644); err != nil {
			log.Printf("agent: system update %s: cannot ask for a root apply: %v", p.version, err)
			return
		}
		l.lastTouch = now
	}
}

func (l *systemLeg) fetch(ctx context.Context, p *systemPending) error {
	dst := systemCachePath(l.dataDir, p.version)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return release.FetchToFile(ctx, l.store, p.artifact.Key, dst, systemArtifactLimit, p.artifact.SHA256)
}

func (l *systemLeg) writeRequest(p *systemPending, now time.Time) error {
	if err := os.MkdirAll(systemDataDir(l.dataDir), 0o755); err != nil {
		return err
	}
	return writeJSONDurable(systemRequestPath(l.dataDir), systemRequest{Version: p.version, PromotedAt: p.promotedAt, NoOp: p.noop, SeenAt: now.UTC()}, 0o644)
}

// forget: root has answered with a terminal outcome. Drop the pending item
// and the cache — root never deletes under /data, the agent does.
func (l *systemLeg) forget(version string) {
	l.pending = nil
	l.backoff = 0
	if validSystemVersion(version) {
		os.RemoveAll(filepath.Dir(systemCachePath(l.dataDir, version)))
	}
}
