package console

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/startwords"
	"github.com/carlosframework/platform/internal/status"
)

// startRefusals is the starts customer-fleet boxes refuse for want of a
// database (status.BoxMetrics.StartRefusals, #1969), by the box that
// refuses (cappedKey), and the boxes that refuse more than they list.
type startRefusals struct {
	byBox  map[string][]status.StartRefusal
	capped map[string]bool
}

// fold adds box b of customer fleet fleet. A report from the future says
// nothing about now. The caller has dropped a stale one.
func (j *startRefusals) fold(b status.Box, fleet string, now time.Time) {
	if fleet == "" || b.GeneratedAt.After(now.Add(status.SnapshotPeriod)) {
		return
	}
	key := cappedKey(fleet, b.Label)
	if len(b.Metrics.StartRefusals) > 0 {
		if j.byBox == nil {
			j.byBox = map[string][]status.StartRefusal{}
		}
		j.byBox[key] = b.Metrics.StartRefusals
	}
	if b.Metrics.StartRefusalsTotal > len(b.Metrics.StartRefusals) {
		if j.capped == nil {
			j.capped = map[string]bool{}
		}
		j.capped[key] = true
	}
}

// of is the refusal of rec by the box it is tied to, matched on everything
// that makes it this instance under this tie: host, account, app, created_at
// and the assignment. An instance the box does not list reads NotListed
// while the box refuses more than it lists, unless the box has it awake.
func (j startRefusals) of(rec provision.Record, ro *rolloutView) (reason string, since time.Time) {
	fleet, onFleet := registry.FleetPlacement(rec.Region)
	if !onFleet || rec.FleetBox == "" || rec.ReplicaAssignment != nil {
		return "", time.Time{}
	}
	key := cappedKey(fleet, rec.FleetBox)
	for _, r := range j.byBox[key] {
		if r.Host == rec.Host && r.Account == rec.Account && r.App == rec.App && r.CreatedAt.Equal(rec.CreatedAt) && r.Assignment == rec.FleetBoxAt {
			return r.Reason, r.Since
		}
	}
	if j.capped[key] && (ro == nil || !ro.Awake) {
		return startwords.NotListed, time.Time{}
	}
	return "", time.Time{}
}

// startRefusalView is one instance's refused start as a member sees it. The
// facts are what startwords makes the advice of.
type startRefusalView struct {
	Reason string           `json:"reason"`
	Since  time.Time        `json:"since,omitzero"`
	Facts  startwords.Facts `json:"facts"`
}

// startRefusalFor is rec's refused start, nil when there is none. recs is
// the app's records and policy its update policy.
func (s *Server) startRefusalFor(ctx context.Context, j startRefusals, rec provision.Record, ro *rolloutView, policy *provision.UpdatePolicy, recs []provision.Record) *startRefusalView {
	reason, since := j.of(rec, ro)
	if reason == "" {
		return nil
	}
	return &startRefusalView{Reason: reason, Since: since, Facts: s.startFacts(ctx, rec, policy, recs)}
}

// startFacts is what the owner's message is made of. What cannot be read is
// left out, and the message then gives no command that needs it.
func (s *Server) startFacts(ctx context.Context, rec provision.Record, policy *provision.UpdatePolicy, recs []provision.Record) startwords.Facts {
	eff := provision.EffectiveUpdates(rec, policy)
	f := startwords.Facts{App: rec.App, Host: rec.Host, Channel: rec.Channel, Pin: rec.Pin,
		Held: eff.Updates == release.UpdatesManual || eff.Major != nil}
	// The channel's build, whatever the instance is pinned to.
	m, err := s.channelManifest(ctx, rec.Account, rec.App, rec.Channel)
	if err != nil || m == nil {
		log.Printf("console: start refusal %s: channel %s: %v", rec.Host, rec.Channel, err)
		return f
	}
	path, err := s.promotionPath(ctx, rec.Account, rec.App, rec.Channel)
	if err != nil {
		log.Printf("console: start refusal %s: channels: %v", rec.Host, err)
		return f
	}
	untied, err := s.untiedOnSharedFleets(recs)
	if err != nil {
		log.Printf("console: start refusal %s: fleets: %v", rec.Host, err)
		return f
	}
	f.Version, f.Stateless, f.Path, f.Untied = m.Version, m.Stateless, path, untied
	return f
}

// promotionPath is the channels a fresh build is promoted through to reach
// channel, channel last: the app's own pipeline, or the platform's ladder.
func (s *Server) promotionPath(ctx context.Context, sqid, app, channel string) ([]string, error) {
	order, err := memoize(ctx, "promotion-order:"+sqid+"/"+app, func() ([]string, error) {
		p, err := release.GetPipeline(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return []string{release.RungEdge, release.RungBeta, release.RungStable}, nil
		}
		var names []string
		for _, c := range p.Channels {
			names = append(names, c.Name)
		}
		return names, nil
	})
	if err != nil {
		return nil, err
	}
	for i, c := range order {
		if c == channel {
			return order[:i+1], nil
		}
	}
	return []string{channel}, nil
}

// untiedOnSharedFleets is the hosts of recs that no box is named for on a
// fleet with two or more active boxes, which unlabelledFleetRefusal would
// refuse a stateless release for.
func (s *Server) untiedOnSharedFleets(recs []provision.Record) ([]string, error) {
	if !anyUnlabelledFleetRecord(recs) {
		return nil, nil
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, rec := range recs {
		if ref := unlabelledFleetRecordRefusal(reg, []provision.Record{rec}); ref != nil {
			out = append(out, rec.Host)
		}
	}
	return out, nil
}

// startAdvice is the instance page's section on a refused start, nil when
// the instance's box refuses none for it or its record cannot be read.
func (s *Server) startAdvice(ctx context.Context, acct *Account, app, host, shown string) *startwords.Advice {
	if s.cfg.Releases == nil {
		return nil
	}
	rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
	if err != nil || rec.Retired || rec.FleetBox == "" {
		return nil
	}
	join, _ := s.loadRolloutJoin(ctx, acct.Sqid, time.Now(), nil)
	ro := join.rollout(host, acct.Sqid, app)
	if reason, _ := join.starts.of(*rec, ro); reason == "" {
		return nil
	}
	var policy *provision.UpdatePolicy
	if m, err := provision.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app); err == nil {
		policy = m.Updates
	}
	recs, _, _, err := s.listRecordsComplete(ctx, acct.Sqid, app, instanceListMax)
	if err != nil {
		log.Printf("console: start refusal %s: records: %v", host, err)
	}
	v := s.startRefusalFor(ctx, join.starts, *rec, ro, policy, recs)
	v.Facts.Shown = shown
	if a, ok := startwords.For(v.Reason, v.Facts); ok {
		return &a
	}
	return nil
}
