// The CLI's logs API — the read side of `carlos logs` (spec
// 2026-08-10-carlos-logs-design.md §6): one owner-gated GET that merges the
// app's shipped chunks across boxes, filters, and pages. It shares the
// instance family's gate (instanceGate) deliberately: same principal proof,
// same byte-identical 404, same rate limiter — and an APP token may read
// its own app's logs, which is the same trust the instance verbs already
// extend it.
package console

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/applog"
)

const (
	// logsDefaultLimit / logsMaxLimit bound one answer (spec §6). The
	// response's `truncated` says when the window held more.
	logsDefaultLimit = 1000
	logsMaxLimit     = 5000
	// logsCollectCap bounds what one read will hold in memory while
	// assembling the window — the tail survives, and `truncated` reports it.
	logsCollectCap = 50000
	// logsDefaultWindow applies when the caller sends no `since`: an
	// unbounded read would walk every hour of retention for no stated
	// reason; a caller that wants more says so.
	logsDefaultWindow = time.Hour
)

// logsResponse is the wire shape both the CLI and the console tab read.
type logsResponse struct {
	Records   []applog.Record `json:"records"`
	Truncated bool            `json:"truncated"`
	Cursor    string          `json:"cursor,omitempty"`
	// Gap is a follow that skipped lines: its cursor was more than
	// followMaxBehind old, the window held more than one read keeps, or a
	// record too large for max_bytes was skipped.
	Gap bool `json:"gap,omitempty"`
}

// handleAPILogs answers `carlos logs`: GET with since/until/stream/host/
// level/grep/field/limit/cursor/max_bytes query params. Without a cursor
// the answer is the TAIL of the window (the last `limit` records — what a
// log reader came for); with one it is the records strictly after that
// position, which is what makes `-f` a plain 2s poll of this same
// endpoint.
func (s *Server) handleAPILogs(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	now := logsNow()
	f, limit, badParam := logsFilterFromQuery(r, now)
	if badParam != "" {
		jsonError(w, http.StatusBadRequest, badParam)
		return
	}
	q := r.URL.Query()
	maxBytes := logsMaxBytesFromQuery(q.Get("max_bytes"))
	cur, follow := applog.DecodeCursor(q.Get("cursor"))
	gap := false
	if follow {
		f.Since, gap = followWindow(f.Since, cur, now)
	} else if f.Since.IsZero() {
		// A cursor this build cannot read re-tails the default window
		// rather than reading every retained hour.
		f.Since = now.Add(-logsDefaultWindow)
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	recs, trimmed, err := applog.ReadWindow(ctx, s.cfg.Releases, acct.Sqid, app, f, logsCollectCap)
	if err == nil && follow {
		var spill []applog.Record
		var spillTrimmed bool
		if spill, spillTrimmed, err = s.readFollowSpill(ctx, acct.Sqid, app, f); err == nil {
			trimmed = trimmed || spillTrimmed
			if len(spill) > 0 {
				recs = applog.MergeRecords(recs, spill)
				// The spill is held to the same collect cap as the window:
				// past it the oldest go and the answer says so.
				if over := len(recs) - logsCollectCap; over > 0 {
					recs, trimmed = recs[over:], true
				}
			}
		}
	}
	if err != nil {
		log.Printf("console: api logs %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the logs")
		return
	}

	// A follow that lost its oldest lines to the collect cap has skipped
	// some, as one further behind than followMaxBehind has (the browser's
	// data endpoint says gap for the same case).
	resp := logsResponse{Truncated: trimmed, Gap: gap || (follow && trimmed)}
	if follow {
		// Follow: everything strictly after the cursor, oldest first.
		var after []applog.Record
		for _, rec := range recs {
			if cur.Before(rec) {
				after = append(after, rec)
			}
		}
		if len(after) > limit {
			after = after[:limit]
			resp.Truncated = true
		}
		resp.Records = after
	} else {
		// Tail: the last `limit` records of the window.
		if len(recs) > limit {
			recs = recs[len(recs)-limit:]
			resp.Truncated = true
		}
		resp.Records = recs
	}
	kept, past := trimLogsToBytes(resp.Records, maxBytes, follow)
	if len(kept) < len(resp.Records) {
		resp.Truncated = true
	}
	resp.Records = kept
	switch n := len(resp.Records); {
	case n > 0:
		resp.Cursor = applog.EncodeCursor(resp.Records[n-1])
	case past != nil:
		// Not even one record fit: the cursor moves past it so a follow
		// still advances, and gap says a line was skipped. A stated limit
		// (#1830): a box's lines are capped at about 8 KiB at the tee
		// (execLogLineMax) and max_bytes has a 64 KiB floor, so only a
		// forged chunk gets here.
		resp.Cursor = applog.EncodeCursor(*past)
		resp.Gap = true
	case follow:
		resp.Cursor = idleFollowCursor(cur, now, f.Until)
	}
	if resp.Records == nil {
		resp.Records = []applog.Record{} // "no logs" is [], not null
	}
	writeJSON(w, http.StatusOK, resp)
}

// logsNow is the logs API's clock: time.Now, and a test's fixed time.
var logsNow = time.Now

const (
	// followMaxBehind is the furthest back a follow reads. A follow sends
	// no since, and before #1830 it read every retained hour on every 2 s
	// poll (57,000 chunks for a busy app, a 502 every time). A follower
	// further behind than this, a laptop that slept, carries on from an
	// hour ago and the answer says gap.
	followMaxBehind = time.Hour
	// followIdleAdvance is how close to now a follow that found nothing
	// moves its cursor. Without it a filter that matches nothing kept its
	// first cursor, and every poll read further back. What it can miss: a
	// matching line shipped more than this late, or stamped by a box whose
	// clock runs this far behind the console's.
	followIdleAdvance = 15 * time.Minute
)

// followWindow is the since a follow reads from: a second before its
// cursor (records stamped in the same instant), or exactly an hour ago if
// the cursor is older than that, in which case gap is set; never before a
// since the caller sent.
func followWindow(since time.Time, cur applog.Cursor, now time.Time) (time.Time, bool) {
	from, gap := cur.TS.Add(-time.Second), false
	if floor := now.Add(-followMaxBehind); cur.TS.Before(floor) {
		// Exactly the floor: records at it are kept (Filter.Match is
		// inclusive), and nothing older than an hour is read.
		from, gap = floor, true
	}
	if since.After(from) {
		from = since
	}
	return from, gap
}

// readFollowSpill reads, for each box, the last chunk of the hour before
// the one f.Since falls in, and keeps what f matches. A chunk is filed
// under its first record's hour, and a batch held across failed flushes
// can carry lines minutes past the turn, so a follow whose since is just
// after the turn would never list the chunk holding them. Only a box's
// last chunk of an hour can carry lines past it: its chunks are keyed by
// sequence, which only grows, so a later chunk starts later. A chunk
// spanning more than one hour turn is not read: a stated limit (#1830),
// a follow can miss lines from a batch a box held across more than one
// hour turn (it could not ship for over an hour). Boxes from the release
// that cuts chunks at every hour turn write no such chunks. A spill chunk
// that decodes past its bound is left out and reported as trimmed; one
// that does not decode fails the read, as ReadWindow does.
func (s *Server) readFollowSpill(ctx context.Context, sqid, app string, f applog.Filter) ([]applog.Record, bool, error) {
	prefix, err := applog.Prefix(sqid, app)
	if err != nil {
		return nil, false, err
	}
	boxes, err := s.cfg.Releases.ListDirs(ctx, prefix)
	if err != nil {
		return nil, false, err
	}
	trimmed := false
	hour := applog.HourOf(f.Since.Add(-time.Hour))
	var out []applog.Record
	for _, box := range boxes {
		keys, err := s.cfg.Releases.List(ctx, box+hour+"/")
		if err != nil {
			return nil, false, err
		}
		if len(keys) == 0 {
			continue
		}
		sort.Strings(keys)
		body, _, err := s.cfg.Releases.Get(ctx, keys[len(keys)-1])
		if err != nil {
			return nil, false, err
		}
		recs, err := applog.DecodeChunk(body)
		if errors.Is(err, applog.ErrChunkTooLarge) {
			trimmed = true
			continue
		}
		if err != nil {
			return nil, false, err
		}
		for _, r := range recs {
			if f.Match(r) {
				out = append(out, r)
				if len(out) > logsCollectCap {
					out, trimmed = out[1:], true
				}
			}
		}
	}
	return out, trimmed, nil
}

// idleFollowCursor is the cursor a follow answers when it found nothing
// new: the caller's own, or a position followIdleAdvance before now if
// that is later, but never past the until it read to. It names no record
// (box "" and seq 0 sort before every record at its instant), so the next
// poll takes everything after it.
func idleFollowCursor(cur applog.Cursor, now, until time.Time) string {
	at := now.Add(-followIdleAdvance)
	if !until.IsZero() && until.Before(at) {
		at = until
	}
	if at.After(cur.TS) {
		return applog.EncodeCursor(applog.Record{TS: at})
	}
	return applog.EncodeCursor(applog.Record{TS: cur.TS, Box: cur.Box, Seq: cur.Seq})
}

const (
	// logsDefaultMaxBytes bounds the records in an answer when the caller
	// names no max_bytes. Every CLI so far reads at most 1 MiB of an
	// answer (getJSONDefaultLimit) and fails past it, while 5,000 busy-app
	// lines are about 2 MB (#1830); under 1 MiB, a CLI gets fewer lines and
	// "truncated" instead of an error.
	logsDefaultMaxBytes = 900 << 10
	// logsMaxMaxBytes is the most a caller may ask for.
	logsMaxMaxBytes = 16 << 20
	// logsMinMaxBytes is the least: every line a box ships fits in it
	// (execLogLineMax is about 8 KiB), so only a forged record is ever
	// skipped for size.
	logsMinMaxBytes = 64 << 10
)

// logsMaxBytesFromQuery reads max_bytes: a positive integer, clamped to
// [logsMinMaxBytes, logsMaxMaxBytes]. Empty or unreadable is the default, which every client
// can read.
func logsMaxBytesFromQuery(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return logsDefaultMaxBytes
	}
	return max(min(n, logsMaxMaxBytes), logsMinMaxBytes)
}

// logsEnvelope is the room an answer's JSON needs around its records: the
// field names, the cursor, the flags.
const logsEnvelope = 2 << 10

// trimLogsToBytes keeps the records whose JSON, with logsEnvelope, fits
// maxBytes: the newest for a tail, the oldest for a follow (the next poll
// takes the rest). When not even one fits, it keeps none and returns that
// one as past, so the caller can move the cursor beyond it.
func trimLogsToBytes(rs []applog.Record, maxBytes int, follow bool) (kept []applog.Record, past *applog.Record) {
	if len(rs) == 0 {
		return rs, nil
	}
	budget := maxBytes - logsEnvelope
	size := func(r applog.Record) int {
		b, err := json.Marshal(r)
		if err != nil {
			return budget + 1 // unencodable: never fits
		}
		return len(b) + 1
	}
	sum := 0
	if follow {
		n := 0
		for ; n < len(rs); n++ {
			if sum += size(rs[n]); sum > budget {
				break
			}
		}
		if n == 0 {
			return nil, &rs[0]
		}
		return rs[:n], nil
	}
	from := len(rs)
	for ; from > 0; from-- {
		if sum += size(rs[from-1]); sum > budget {
			break
		}
	}
	if from == len(rs) {
		return nil, &rs[len(rs)-1]
	}
	return rs[from:], nil
}

// logsFilterFromQuery builds the applog.Filter (plus record limit) from the
// request. The empty badParam means the params parsed; anything else is the
// 400 text, naming the parameter in the member's own terms.
func logsFilterFromQuery(r *http.Request, now time.Time) (f applog.Filter, limit int, badParam string) {
	q := r.URL.Query()
	var err error
	if f.Since, err = applog.ParseTimeArg(q.Get("since"), now); err != nil {
		return f, 0, "since: " + err.Error()
	}
	if f.Until, err = applog.ParseTimeArg(q.Get("until"), now); err != nil {
		return f, 0, "until: " + err.Error()
	}
	if f.Since.IsZero() && q.Get("cursor") == "" {
		f.Since = now.Add(-logsDefaultWindow)
	}
	if v := q.Get("stream"); v != "" {
		if !applog.ValidStream(v) {
			return f, 0, "stream: want app, platform, edge or release"
		}
		f.Stream = v
	}
	f.Host = q.Get("host")
	if v := q.Get("level"); v != "" {
		if !applog.ValidLevel(v) {
			return f, 0, "level: want debug, info, warn or error"
		}
		f.Level = v
	}
	if v := q.Get("grep"); v != "" {
		re, err := regexp.Compile(v)
		if err != nil {
			return f, 0, "grep: " + err.Error()
		}
		f.Grep = re
	}
	for _, kv := range q["field"] {
		k, v, err := applog.ParseFieldArg(kv)
		if err != nil {
			return f, 0, err.Error()
		}
		if f.Fields == nil {
			f.Fields = map[string]string{}
		}
		f.Fields[k] = v
	}
	// protection=1 keeps the edge's protection matches only: the requests
	// the Protection tab counts as caught (protectionLogRecord). It runs
	// inside the read, so the collect cap and the limit apply to matches,
	// never to the traffic around them.
	if q.Get("protection") == "1" {
		f.Keep = protectionLogRecord
	}
	limit = logsDefaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return f, 0, "limit: want a positive integer"
		}
		limit = min(n, logsMaxLimit)
	}
	return f, limit, ""
}
