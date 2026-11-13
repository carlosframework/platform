// Package dbverify is the fleet's restore-drill record: which databases have
// been PROVEN restorable, when, and which could not be decided. Each box
// keeps its own record, control/verify/<ref>.json, written only by that box.
//
// It exists as its own package for the reason internal/usage does: the
// writer (the box-side `carlos ops hibernate-verify` pass) and any future
// reader (the console) must agree on one shape and one key without either
// importing the other's machinery.
//
// The vocabulary is deliberately three-valued, following
// usage.AppStorage.StoreUnswept: a replica is `passed`, `failed`, or
// `unverified`, never a silent absence and never a 0/false that reads as
// "fine". A pass that could not reach S3 has learned NOTHING about the
// replica, and saying so is the whole point of keeping this record.
package dbverify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/release"
)

// keyPrefix is where every box's record lives in the deployment bucket,
// beside control/serial and control/registry-snapshot.json.
const keyPrefix = "control/verify/"

// ErrInvalidRef refuses a box reference that cannot be one segment of a
// bucket key.
var ErrInvalidRef = errors.New("dbverify: not a valid box reference")

// KeyFor is the key of ref's record, control/verify/<ref>.json. Each box
// writes only its own, so two boxes publishing at once never erase each
// other's verdicts. A ref boxself.ValidRef refuses gets "", which Load,
// Publish and RemoveHost refuse with ErrInvalidRef.
func KeyFor(ref string) string {
	if !boxself.ValidRef(ref) {
		return ""
	}
	return keyPrefix + ref + ".json"
}

// LocalPath is the box's local copy of its own record,
// <data>/monitor/verify.json, beside the agent's self record. The drill
// writes it whole after each publish; the agent's alert rules read it
// (metrics.ReadVerify).
func LocalPath(dataDir string) string {
	return filepath.Join(filepath.Dir(boxself.SelfPath(dataDir)), "verify.json")
}

// LocalMax caps the local copy: the drill refuses to write one over it and
// the agent refuses to read one (both through boxself's no-follow I/O). A
// verdict is a few hundred bytes, so it holds a few thousand hosts.
const LocalMax = 1 << 20

// The three results.
const (
	ResultPassed     = "passed"
	ResultFailed     = "failed"
	ResultUnverified = "unverified"
)

// The freshness a restore found. Never "current": stale only when proved,
// not_stale only when the comparison ran and found the copy keeping up,
// unknown otherwise.
const (
	FreshnessStale    = "stale"
	FreshnessUnknown  = "unknown"
	FreshnessNotStale = "not_stale"
)

// ReasonNotReached is an unverified verdict for a host the run did not
// get to, or abandoned when it ran out of time; ReasonNoRecord is one for a
// host with no record of any family when the test began, so there was no
// instance to bind a test to. Neither learned anything about the replica,
// so neither moves UnverifiedRuns.
//
// ReasonNoAssignment is one for a group box's host that no usable
// assignment gave this box. It is an operational fault (a stopped agent or
// a broken serving view), not budget exhaustion, so it counts toward
// UnverifiedRuns like the drill's own reasons.
const (
	ReasonNotReached   = "not_reached"
	ReasonNoAssignment = "no_assignment"
	ReasonNoRecord     = "no_record"
)

// Identity is the instance a verdict is about. It mirrors dbreads.Identity
// field for field (the drill converts one to the other), so a host deleted and
// recreated under the same name is a different instance: its incarnation
// differs.
type Identity struct {
	Account     string `json:"account,omitempty"`
	App         string `json:"app,omitempty"`
	Host        string `json:"host,omitempty"`
	Region      string `json:"region,omitempty"`
	Incarnation string `json:"incarnation,omitempty"`
}

// Verdict is one database's standing.
type Verdict struct {
	// Result is passed, failed or unverified. Passed only when the replica
	// was actually restored and passed its integrity check on this box.
	// Unverified is "we could not tell" and is never a failure and never
	// a pass.
	Result string `json:"result"`
	// Reason says why a verdict is failed or unverified, as a code
	// (ReasonNotReached and the drill's own).
	Reason string `json:"reason,omitempty"`
	// Identity is the instance the bracket captured. When the capture
	// could not decide one, Merge keeps the last known identity.
	Identity Identity `json:"identity"`
	// Prefix is the replica prefix restored from.
	Prefix string `json:"prefix,omitempty"`
	// BracketOpenedAt is when the identity was captured, before planning.
	BracketOpenedAt time.Time `json:"bracket_opened_at,omitzero"`
	// VerifiedAt is when this verdict was reached, NOT when the replica
	// was written. An old timestamp on a pass is itself a finding.
	VerifiedAt time.Time `json:"verified_at,omitzero"`
	// AttemptedAt is when a run last started this host and abandoned it
	// (cut by the deadline or stopped) without a verdict. Merge keeps the
	// verdict the host had and stamps the attempt on it; the next decided
	// verdict clears it. The drill orders by the later of the two times,
	// so a host that cannot finish goes to the back of the next run rather
	// than taking every run's whole budget.
	AttemptedAt time.Time `json:"attempted_at,omitzero"`
	// TXID and WrittenAt are the restored transaction and its header
	// time; RestoredBytes is the restored database's size.
	TXID          uint64    `json:"txid,omitempty"`
	WrittenAt     time.Time `json:"written_at,omitzero"`
	RestoredBytes int64     `json:"restored_bytes,omitempty"`
	// Freshness is stale, unknown or not_stale.
	Freshness string `json:"freshness,omitempty"`
	// Detail is free text for an operator reading the record: the error a
	// failure or an unverified verdict came from. Not copy; Reason is
	// what readers key on.
	Detail string `json:"detail,omitempty"`

	// The bookkeeping Merge keeps, whatever the caller set.
	//
	// UnverifiedRuns is how many runs in a row ended unverified, not
	// counting not_reached or no_record runs, which leave it as it was;
	// passed or failed sets it to 0.
	UnverifiedRuns int `json:"unverified_runs"`
	// FirstSeen is the first run that counted this host, for this
	// identity.
	FirstSeen time.Time `json:"first_seen"`
	// LastDecidedAt is the VerifiedAt of the last passed or failed
	// verdict for this identity; unverified runs leave it where it was.
	LastDecidedAt time.Time `json:"last_decided_at,omitzero"`
}

// OK reports a pass.
func (v Verdict) OK() bool { return v.Result == ResultPassed }

// Unverified reports a verdict the run could not decide.
func (v Verdict) Unverified() bool { return v.Result == ResultUnverified }

// Record is one box's standing at CheckedAt, at KeyFor(Box).
//
// LeftOut is the hosts the drill left out for having no database to back
// up (nothing replicated, and no database where the drill can prove its
// absence). It is scheduling history, not a verdict: no alert rule reads
// it, and a host is in Hosts or in LeftOut, never both. It is additive:
// the record stays v 2, every reader decodes it leniently, and a record
// with none omits it.
type Record struct {
	V         int                `json:"v"` // 2
	Box       string             `json:"box"`
	CheckedAt time.Time          `json:"checked_at"`
	Hosts     map[string]Verdict `json:"hosts"`
	LeftOut   map[string]LeftOut `json:"left_out,omitempty"`
}

// LeftOut is when a run last left a host out, and the incarnation it found.
// The drill orders the host by At, as if it had been decided then, so it
// rotates behind hosts never seen or decided longer ago.
type LeftOut struct {
	At          time.Time `json:"at"`
	Incarnation string    `json:"incarnation,omitempty"`
}

// Merge folds a run's verdicts into the prior record of box ref. prior may
// be nil. Every publish within one run passes the record loaded at the run's
// start as prior, never the run's own last publish, so a host's streak moves
// at most once per run.
//
// Coverage is never overstated:
//
//   - A run visits only some hosts, so untouched hosts KEEP their previous
//     verdict, with its old timestamp, which is what makes staleness
//     visible rather than hidden behind a fresh CheckedAt.
//   - A host no longer in fleet is DROPPED. A retired instance's last pass
//     would otherwise sit in the record forever.
//   - A fleet host with no verdict at all is added unverified, not_reached,
//     first seen now, so it is counted rather than absent.
//
// For each result, Merge keeps the host's bookkeeping: FirstSeen carries
// over, LastDecidedAt advances only on passed or failed, and
// UnverifiedRuns counts unverified runs in a row: passed or failed resets
// it, not_reached and no_record hold it, any other reason (no_assignment
// included) adds one.
//
// A not_reached result is an attempt, not a verdict: the run started the
// host and abandoned it. The host keeps the verdict it had (or is added
// not_reached, first seen now) with the result's AttemptedAt stamped on
// it, now when the result has none.
// A result about a different identity than the prior verdict starts all
// three over. A result with no identity (zero) keeps the prior verdict's
// last known one; a prior with none is never "different".
func Merge(prior *Record, ref string, now time.Time, fleet []string, results map[string]Verdict) *Record {
	return MergeLeftOut(prior, ref, now, fleet, results, nil)
}

// MergeLeftOut is Merge with the hosts this run left out (no database to
// back up). A fleet host in leftOut goes to the record's LeftOut and out
// of Hosts, whatever its prior verdict. A fleet host the run did not
// visit keeps what it had: its verdict, or else its LeftOut entry. Any
// result this run, an abandoned attempt included, puts the host in Hosts
// and takes it out of LeftOut, so a host that has a database again, or
// that no run can finish, is counted rather than hidden. Hosts no longer
// in fleet leave LeftOut as they leave Hosts.
func MergeLeftOut(prior *Record, ref string, now time.Time, fleet []string, results map[string]Verdict, leftOut map[string]LeftOut) *Record {
	now = now.UTC()
	rec := &Record{V: 2, Box: ref, CheckedAt: now, Hosts: map[string]Verdict{}}
	addLeftOut := func(host string, lo LeftOut) {
		if rec.LeftOut == nil {
			rec.LeftOut = map[string]LeftOut{}
		}
		lo.At = lo.At.UTC()
		rec.LeftOut[host] = lo
	}
	for _, host := range fleet {
		var p Verdict
		had := false
		var plo LeftOut
		wasLeftOut := false
		if prior != nil {
			p, had = prior.Hosts[host]
			plo, wasLeftOut = prior.LeftOut[host]
		}
		r, visited := results[host]
		if lo, out := leftOut[host]; out {
			addLeftOut(host, lo)
			continue
		}
		switch {
		case visited && r.Result == ResultUnverified && r.Reason == ReasonNotReached:
			v := p
			if !had {
				v = Verdict{Result: ResultUnverified, Reason: ReasonNotReached, FirstSeen: now}
			}
			v.AttemptedAt = r.AttemptedAt.UTC()
			if r.AttemptedAt.IsZero() {
				v.AttemptedAt = now
			}
			rec.Hosts[host] = v
		case visited:
			rec.Hosts[host] = mergeOne(p, had, r, now)
		case had:
			rec.Hosts[host] = p
		case wasLeftOut:
			addLeftOut(host, plo)
		default:
			rec.Hosts[host] = Verdict{Result: ResultUnverified, Reason: ReasonNotReached, FirstSeen: now}
		}
	}
	return rec
}

func mergeOne(p Verdict, had bool, r Verdict, now time.Time) Verdict {
	// An unknown identity is not evidence of another instance: it keeps
	// the last known one, so a later known identity is still compared
	// against it.
	if r.Identity == (Identity{}) && had {
		r.Identity = p.Identity
	}
	if had && p.Identity != (Identity{}) && r.Identity != p.Identity {
		had = false
	}
	if !had {
		p = Verdict{FirstSeen: now}
	}
	r.FirstSeen = p.FirstSeen
	if r.FirstSeen.IsZero() {
		r.FirstSeen = now
	}
	r.LastDecidedAt = p.LastDecidedAt
	r.UnverifiedRuns = 0
	r.AttemptedAt = time.Time{}
	switch r.Result {
	case ResultPassed, ResultFailed:
		r.LastDecidedAt = r.VerifiedAt
		if r.LastDecidedAt.IsZero() {
			r.LastDecidedAt = now
		}
	case ResultUnverified:
		if r.Reason == ReasonNotReached || r.Reason == ReasonNoRecord {
			r.UnverifiedRuns = p.UnverifiedRuns // held: nothing was tried
		} else {
			r.UnverifiedRuns = p.UnverifiedRuns + 1
		}
	}
	return r
}

// Failures counts the verdicts that are an alarm: restored and damaged, or
// a result this version does not know, which is never read as fine.
// Unverified rows are deliberately not counted here: they are a coverage
// problem, not a corruption one, and conflating them would either cry wolf or
// train operators to ignore a red run.
func (r *Record) Failures() int {
	n := 0
	for _, v := range r.Hosts {
		if !v.OK() && !v.Unverified() {
			n++
		}
	}
	return n
}

// Unverified counts the verdicts the pass could not decide.
func (r *Record) Unverified() int {
	n := 0
	for _, v := range r.Hosts {
		if v.Unverified() {
			n++
		}
	}
	return n
}

// Load reads box ref's record. A missing key is (nil, nil): a box that has
// never published, not an error.
func Load(ctx context.Context, s release.Store, ref string) (*Record, error) {
	key := KeyFor(ref)
	if key == "" {
		return nil, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
	}
	body, _, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec Record
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, fmt.Errorf("parse %s: %w", key, err)
	}
	return &rec, nil
}

// RemoveHost drops host's verdict, or its LeftOut entry, from box ref's
// own record: a moved instance's replica is no longer this box's to
// verify (moves spec §6.3, §7.6 local). Other boxes' records are never touched; their verdicts for
// the host leave at their next run, when Merge drops hosts no longer in
// their fleet. The load, the delete and the put run inside each CAS
// attempt (moves Plan 2 ruling G31), so a record changed between the read
// and the write is re-read, never overwritten with a stale body. No
// record, or no entry for the host, is nothing to do.
func RemoveHost(ctx context.Context, s release.Store, ref, host string) error {
	key := KeyFor(ref)
	if key == "" {
		return fmt.Errorf("%w: %q", ErrInvalidRef, ref)
	}
	for attempt := 0; attempt < 3; attempt++ {
		body, etag, err := s.Get(ctx, key)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get %s: %w", key, err)
		}
		var rec Record
		if err := json.Unmarshal(body, &rec); err != nil {
			return fmt.Errorf("parse %s: %w", key, err)
		}
		_, inHosts := rec.Hosts[host]
		_, inLeftOut := rec.LeftOut[host]
		if !inHosts && !inLeftOut {
			return nil
		}
		delete(rec.Hosts, host)
		delete(rec.LeftOut, host)
		next, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if _, err := s.Put(ctx, key, next, etag); err == nil {
			return nil
		} else if !errors.Is(err, release.ErrCASConflict) {
			return fmt.Errorf("put %s: %w", key, err)
		}
	}
	return fmt.Errorf("put %s: lost three CAS races", key)
}

// Publish writes rec at KeyFor(rec.Box), replacing that box's whole
// record and nothing else. Three attempts on a lost CAS race, the recipe
// usage.UpsertEdgeDay and host.putReplacing both use.
func Publish(ctx context.Context, s release.Store, rec *Record) error {
	_, err := PublishOver(ctx, s, rec, nil)
	return err
}

// PublishOver is Publish for a writer whose rec was built from an earlier
// read of the record: known is the hosts that read held, in Hosts or
// LeftOut (a removal clears either). Inside each CAS attempt it reads the
// record now in the bucket, and every host in known that the record no
// longer has, in either, was removed by someone else since (a
// landing move's RemoveHost, the record's only other writer): it is
// deleted from rec, so the publish does not put it back, and returned in
// dropped. Hosts not in known are rec's own news and are kept. A record
// that is missing or does not parse tells nothing about removals: rec is
// published as it is, as Publish always did.
func PublishOver(ctx context.Context, s release.Store, rec *Record, known map[string]bool) (dropped []string, err error) {
	key := KeyFor(rec.Box)
	if key == "" {
		return nil, fmt.Errorf("%w: %q", ErrInvalidRef, rec.Box)
	}
	for attempt := 0; attempt < 3; attempt++ {
		cur, etag, err := s.Get(ctx, key)
		switch {
		case errors.Is(err, os.ErrNotExist):
			etag = ""
		case err != nil:
			return dropped, fmt.Errorf("get %s: %w", key, err)
		case len(known) > 0:
			var now Record
			if json.Unmarshal(cur, &now) == nil {
				for _, h := range sortedHosts(known) {
					_, still := now.Hosts[h]
					_, stillOut := now.LeftOut[h]
					if still || stillOut {
						continue
					}
					_, inHosts := rec.Hosts[h]
					_, inLeftOut := rec.LeftOut[h]
					if inHosts || inLeftOut {
						delete(rec.Hosts, h)
						delete(rec.LeftOut, h)
						dropped = append(dropped, h)
					}
				}
			}
		}
		body, err := json.Marshal(rec)
		if err != nil {
			return dropped, err
		}
		if _, err := s.Put(ctx, key, body, etag); err == nil {
			return dropped, nil
		} else if !errors.Is(err, release.ErrCASConflict) {
			return dropped, fmt.Errorf("put %s: %w", key, err)
		}
	}
	return dropped, fmt.Errorf("put %s: lost three CAS races", key)
}

func sortedHosts(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for h := range set {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}
