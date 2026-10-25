package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// The console's doors for an instance's rate limit (spec
// 2026-10-24-edge-rate-limit-design.md §5.2-§5.4, §6). The write rides the
// instance PATCH; this file holds its check and the read.

// rateLimitRefusal is a rate-limit setting the console will not store: a
// shape Validate refuses, or a value above the plan's ceiling. Its text is
// the whole 400 body. Any other error from checkRateLimit is the console
// failing to read the account's plan, which is not the caller's to fix.
type rateLimitRefusal struct{ msg string }

func (e *rateLimitRefusal) Error() string { return e.msg }

func isRateLimitRefusal(err error) bool {
	var r *rateLimitRefusal
	return errors.As(err, &r)
}

// checkRateLimit decides whether acct may store set. Clearing to the
// defaults is always allowed and reads nothing; with no plan catalog there
// is no ceiling and no store read either (spec §5.3). Only the values the
// owner names are compared: a field left unset takes the platform default,
// which the edge clamps to the plan like anything else, so refusing it would
// refuse something the owner never asked for.
func (s *Server) checkRateLimit(acct *Account, set ratelimit.Settings) error {
	if err := set.Validate(); err != nil {
		return &rateLimitRefusal{err.Error()}
	}
	if set.Canonical() == "" {
		return nil
	}
	l, err := s.EffectiveLimits(acct)
	if err != nil {
		return fmt.Errorf("plan limits for %s: %w", acct.Sqid, err)
	}
	if l == nil {
		return nil
	}
	if msg := overCeiling(set, l.RateCeiling()); msg != "" {
		return &rateLimitRefusal{msg}
	}
	return nil
}

// overCeiling is the refusal for the first value in set above c, or "". The
// base rule comes first, then the path rules in prefix order, and within a
// rule rate, burst, then the share: one fixed order, so the same settings
// always draw the same sentence whatever order their paths were sent in.
func overCeiling(set ratelimit.Settings, c ratelimit.Ceiling) string {
	paths := append([]ratelimit.PathRule(nil), set.Paths...)
	sort.Slice(paths, func(i, j int) bool { return paths[i].Prefix < paths[j].Prefix })
	rules := []ratelimit.Rule{set.Rule}
	for _, p := range paths {
		rules = append(rules, p.Rule)
	}
	for _, r := range rules {
		for _, f := range []struct {
			id       string
			v, limit int
		}{
			{"rate", r.Rate, c.Rate},
			{"burst", r.Burst, c.Burst},
			{"client_share", r.ClientShare, c.ClientShare},
		} {
			if f.limit != 0 && f.v > f.limit {
				return strings.NewReplacer("{field}", rateLimitCopy[f.id], "{max}", strconv.Itoa(f.limit)).
					Replace(rateLimitCopy["over_ceiling"])
			}
		}
	}
	return ""
}

// rateLimitView is the GET's answer. Settings is what the owner set ({}
// for the defaults), Effective what the edge applies after the defaults and
// the plan. Ceiling is null with no plan catalog; under one, a field it
// leaves out has no ceiling. It is a Rule, not a ratelimit.Ceiling, for the
// settings' own field names on the wire.
type rateLimitView struct {
	Host      string              `json:"host"`
	Settings  ratelimit.Settings  `json:"settings"`
	Defaults  ratelimit.Settings  `json:"defaults"`
	Ceiling   *ratelimit.Rule     `json:"ceiling"`
	Effective ratelimit.Effective `json:"effective"`
	Counts    rateLimitCountsView `json:"counts"`
}

// rateLimitCountsView is the last day's refusals for one host, summed over
// every box: Shed by fair share while busy, Ceiling by the backstop (spec
// §6). In observe mode they count what would have been refused.
type rateLimitCountsView struct {
	Shed    int64  `json:"shed"`
	Ceiling int64  `json:"ceiling"`
	Since   string `json:"since"` // RFC3339, UTC
}

// handleAPIInstanceRateLimitGet answers one instance's rate limit: its
// settings, the defaults and the plan ceiling they resolve against, the
// result, and the last day's counts. A host with no record is the instance
// GET's own byte-identical 404.
func (s *Server) handleAPIInstanceRateLimitGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	host := r.PathValue("host")
	// Shape-checked before the key builder, for the instance GET's reason.
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	rec, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("console: api instances rate-limit read %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return
	}
	view := rateLimitView{Host: host, Defaults: ratelimit.Defaults}
	if rec.RateLimit != nil {
		view.Settings = *rec.RateLimit
	}
	l, err := s.EffectiveLimits(acct)
	if err != nil {
		log.Printf("console: api instances rate-limit plan %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the account's plan")
		return
	}
	var ceiling ratelimit.Ceiling
	if l != nil {
		ceiling = l.RateCeiling()
		view.Ceiling = &ratelimit.Rule{ClientShare: ceiling.ClientShare, Rate: ceiling.Rate, Burst: ceiling.Burst}
	}
	view.Effective = ratelimit.Resolve(view.Settings, ceiling)
	view.Counts, err = s.rateLimitCounts(ctx, acct, app, host, time.Now())
	if err != nil {
		log.Printf("console: api instances rate-limit counts %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance's usage")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// rateLimitCounts sums host's refusal counters over every box's edge day
// objects for the 24 hours before now. The boxes are found the way the
// usage sweep finds them (sweepUsage). Edge rows are hour buckets, so an
// hour counts whole when any of it falls in the window: the counts can
// reach up to an hour further back than Since, never less far.
//
// A row counts only under this instance's own account and app. A host can
// change hands, and the last owner's traffic is not the new owner's to see.
// A row is labelled with its latest owner, and both accumulation stages (the
// edge's UsageMeter and usage.EdgeDay.AddDeltas) reset its two refusal
// counters when that label changes (usage.EdgeRow.SetOwner), so a host
// re-owned inside one hour shows the new owner only its own refusals.
//
// A missing day object is a box that served nothing that day. One that
// does not decode is an error, never a zero.
func (s *Server) rateLimitCounts(ctx context.Context, acct *Account, app, host string, now time.Time) (rateLimitCountsView, error) {
	now = now.UTC()
	since := now.Add(-24 * time.Hour)
	out := rateLimitCountsView{Since: since.Format(time.RFC3339)}
	boxes, err := s.cfg.Releases.ListDirs(ctx, usage.EdgeBoxesPrefix)
	if err != nil {
		return out, err
	}
	days := []string{usage.DayOf(since)}
	if d := usage.DayOf(now); d != days[0] {
		days = append(days, d)
	}
	for _, boxPrefix := range boxes {
		box := strings.TrimSuffix(strings.TrimPrefix(boxPrefix, usage.EdgeBoxesPrefix), "/")
		for _, date := range days {
			key := usage.EdgeDayKey(box, date)
			raw, _, err := s.cfg.Releases.Get(ctx, key)
			if errors.Is(err, os.ErrNotExist) {
				continue // the box served nothing that day
			}
			if err != nil {
				return out, err
			}
			var ed usage.EdgeDay
			// A day that cannot be read fails the whole answer: skipping it
			// would report a short total, which reads as fewer refusals.
			if err := json.Unmarshal(raw, &ed); err != nil {
				return out, fmt.Errorf("parse %s: %w", key, err)
			}
			for hour, rows := range ed.Hours {
				row, ok := rows[host]
				if !ok {
					continue
				}
				rowAcct := row.Account
				if rowAcct == "" {
					rowAcct = release.OpsAccount
				}
				if rowAcct != acct.Sqid || row.App != app {
					continue
				}
				start, err := time.Parse("2006-01-02 15", date+" "+hour)
				if err != nil || !start.Add(time.Hour).After(since) || start.After(now) {
					continue
				}
				out.Shed += row.RateShed
				out.Ceiling += row.RateCeiling
			}
		}
	}
	return out, nil
}
