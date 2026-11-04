package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hostops"
)

// Regional eligibility comes from the shared observation, independent of claims,
// pool membership and inbound acceptance. Only complete regions emit a datum.
const capacityInterval = time.Minute

type regionCapacity struct {
	Placement, AWSRegion string
	Eligible             int
}

type capacityPublisher interface {
	PublishCapacity(ctx context.Context, counts []regionCapacity) error
}

// regionCapacities projects one generation over its configured universe. Both
// the canonical code and the destination AWS region come from console config.
func regionCapacities(obs *HACapacityObservation, now time.Time) ([]regionCapacity, error) {
	if !obs.available(now) {
		return nil, hostops.ErrEvidenceIncomplete
	}
	var counts []regionCapacity
	var errs []error
	for _, region := range obs.config.universe {
		verdict := obs.Regional(region, now)
		if !verdict.Complete {
			errs = append(errs, fmt.Errorf("count %s: %w", region, hostops.ErrEvidenceIncomplete))
			continue
		}
		counts = append(counts, regionCapacity{region, obs.config.Regions[region].AWSRegion, verdict.Count})
	}
	return counts, errors.Join(errs...)
}

func (s *Server) publishCapacity(ctx context.Context, pub capacityPublisher) error {
	obs, available := s.HACapacity()
	if !available {
		return hostops.ErrEvidenceIncomplete
	}
	counts, countErr := regionCapacities(obs, s.haCapacity.Load().clock.Now())
	if len(counts) == 0 {
		return countErr
	}
	return errors.Join(pub.PublishCapacity(ctx, counts), countErr)
}

// StartHACapacity starts the serve-owned observation and optional metric loop
// once. Its completion channel joins both workers on console shutdown.
func (s *Server) StartHACapacity(ctx context.Context) <-chan struct{} {
	s.capacityStart.Do(func() {
		s.capacityDone = make(chan struct{})
		metrics := strings.TrimSpace(os.Getenv("CARLOS_REGION_METRICS")) == "cloudwatch"
		if len(s.cfg.HARegions) == 0 && !metrics {
			close(s.capacityDone)
			return
		}
		observed := s.StartHACapacityObservation(ctx)
		var pub capacityPublisher
		if metrics {
			pub = capacityPublisherFromEnv(ctx, os.Getenv)
		}
		go func() {
			defer close(s.capacityDone)
			if pub != nil {
				// The first metric uses the initial generation, not a startup race with
				// the observer. Subsequent metric ticks never wait for a refresh.
				select {
				case <-s.haCapacity.Load().ready:
				case <-ctx.Done():
				}
				s.runCapacityPass(ctx, pub, haWallClock{})
			}
			<-observed
		}()
	})
	return s.capacityDone
}

// runCapacityPass publishes every capacityInterval until ctx ends. A
// failed pass is logged on its first failure and every tenth; the alarm
// treats missing data as breaching, so a console that stops publishing is
// itself an alert.
func (s *Server) runCapacityPass(ctx context.Context, pub capacityPublisher, clock haClock) {
	log.Printf("console: eligible-capacity metric armed (every %s)", capacityInterval)
	ticks, stop := clock.Ticker(capacityInterval)
	defer stop()
	fails := 0
	for {
		if ctx.Err() != nil {
			return
		}
		pass, cancel := context.WithTimeout(ctx, capacityInterval)
		err := s.publishCapacity(pass, pub)
		cancel()
		switch {
		case err != nil:
			fails++
			if fails == 1 || fails%10 == 0 {
				log.Printf("console: eligible-capacity metric (failure #%d): %v", fails, err)
			}
		case fails > 0:
			log.Printf("console: eligible-capacity metric recovered after %d failure(s)", fails)
			fails = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}
