package registry

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hadeparture"
)

var ErrHAJournal = errors.New("ha_journal_invalid")

type HATerminationInbox struct {
	Key, MessageID          string
	Body                    []byte
	ReceivedAt, NextAttempt time.Time
	LastError               string
}
type HAPendingTermination struct {
	Account, Region, IID              string
	ReceivedAt, NextAttempt, LastPage time.Time
	LastError                         string
}
type HADeparture struct {
	EnrolledAt time.Time `json:",omitempty"`
	RetryCount int
	hadeparture.Departure
	ProofKey, ProofDigest, Phase, InventoryGeneration, LastError string
	NextAttempt, LastPage                                        time.Time
}
type HABoxIdentity struct {
	Ref, IID, Account, Region, Digest string
	Raw                               []byte
	Observation                       hadeparture.BoxObservation
}
type HAIdentityWalk struct {
	Cursor               string
	Keys                 []string
	Offset               int
	Failed               bool
	StartedAt            time.Time
	Blocked, LastBlocked []string
}

type haJournalRequest struct {
	Op, Key, ID, Code string
	Body              []byte
	At, Next          time.Time
	Limit             int
	Page              bool
	Departure         HADeparture
	Identity          HABoxIdentity
	Walk              HAIdentityWalk
	Hint              HAPendingTermination
	Scan              HADepartureScan
}
type haJournalResponse struct {
	Summary    HADepartureSummary
	Count      int
	Scan       HADepartureScan
	Inbox      []HATerminationInbox
	Hints      []HAPendingTermination
	Departures []HADeparture
	Identity   HABoxIdentity
	Walk       HAIdentityWalk
	Found      bool
}

func (r *Registry) migrateHAJournal() error {
	_, err := r.sql.Exec(`
 CREATE TABLE IF NOT EXISTS ha_termination_inbox(key TEXT PRIMARY KEY,message_id TEXT NOT NULL,body BLOB NOT NULL CHECK(length(body)<=65536),received INTEGER NOT NULL,next_attempt INTEGER NOT NULL,last_error TEXT NOT NULL DEFAULT '');
 CREATE TABLE IF NOT EXISTS ha_pending_terminations(account TEXT NOT NULL,region TEXT NOT NULL,iid TEXT NOT NULL,received INTEGER NOT NULL,next_attempt INTEGER NOT NULL,last_page INTEGER NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',PRIMARY KEY(account,region,iid));
 CREATE TABLE IF NOT EXISTS ha_departures(id TEXT PRIMARY KEY,body BLOB NOT NULL,phase TEXT NOT NULL DEFAULT 'pending',next_attempt INTEGER NOT NULL,last_page INTEGER NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '');
 CREATE TABLE IF NOT EXISTS ha_box_identities(ref TEXT PRIMARY KEY,iid TEXT NOT NULL UNIQUE,body BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS ha_confirmation_retries(ref TEXT PRIMARY KEY,next_attempt INTEGER NOT NULL,attempts INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS ha_departure_scans(id TEXT PRIMARY KEY,body BLOB NOT NULL,version INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS ha_identity_pages(id INTEGER PRIMARY KEY CHECK(id=1),last_page INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS ha_identity_walk(id INTEGER PRIMARY KEY CHECK(id=1),body BLOB NOT NULL);
 `)
	if err != nil {
		return err
	}
	return r.migrateHAIdentityHistory()
}
func journalTime(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}
func journalDate(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}
func (r *Registry) ParkTermination(ctx context.Context, hint HAPendingTermination, inbox string) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "park", Hint: hint, Key: inbox})
	return err
}
func (r *Registry) PendingTerminations(ctx context.Context, at time.Time, limit int) ([]HAPendingTermination, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "hints", At: at, Limit: limit})
	return out.Hints, err
}
func (r *Registry) RemovePendingTermination(ctx context.Context, h HAPendingTermination) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "remove_hint", Hint: h})
	return err
}
func (r *Registry) RetryPendingTermination(ctx context.Context, h HAPendingTermination, at time.Time, code string) (bool, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "retry_hint", Hint: h, At: at, Code: code})
	return out.Found, err
}

// RetryPendingTerminationOnce is RetryPendingTermination for a state that
// paging again cannot change (a bound identity this box never observed). It
// claims a page under the global hourly bound unless MarkPendingTerminationPaged
// already recorded a delivered page for this hint and code. A claimed page
// that fails or is interrupted before the mark is claimed again later.
// It is its own op: an older registry server refuses it rather than running
// the ordinary retry, and the caller falls back to that retry.
func (r *Registry) RetryPendingTerminationOnce(ctx context.Context, h HAPendingTermination, at time.Time, code string) (bool, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "retry_hint_once", Hint: h, At: at, Code: code})
	return out.Found, err
}

// MarkPendingTerminationPaged records that the page RetryPendingTerminationOnce
// claimed for code was delivered.
func (r *Registry) MarkPendingTerminationPaged(ctx context.Context, h HAPendingTermination, code string) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "hint_paged", Hint: h, Code: code})
	return err
}

// pagedHintCode is the last_error of a hint whose page-once code was
// delivered. Ordinary codes never contain a space.
//
// Invariant: once a hint's last_error carries the " paged" suffix, no write
// replaces it; only removing the hint clears it. hintLastError is the one
// expression every last_error write goes through.
func pagedHintCode(code string) string { return code + " paged" }

const hintLastError = `last_error=CASE WHEN last_error LIKE '% paged' THEN last_error ELSE ? END`

func hintPaged(lastError string) bool { return strings.HasSuffix(lastError, " paged") }

func (r *Registry) ClaimHAIdentityPage(ctx context.Context, at time.Time) (bool, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "identity_page", At: at})
	return out.Found, err
}

func (r *Registry) RecordTermination(ctx context.Context, id string, body []byte, at time.Time) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "record", ID: id, Body: body, At: at})
	return err
}
func (r *Registry) TerminationInbox(ctx context.Context, at time.Time, limit int) ([]HATerminationInbox, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "inbox", At: at, Limit: limit})
	return out.Inbox, err
}
func (r *Registry) RetryTermination(ctx context.Context, key string, next time.Time, code string) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "retry_inbox", Key: key, Next: next, Code: code})
	return err
}
func (r *Registry) RejectTermination(ctx context.Context, key string) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "reject", Key: key})
	return err
}
func (r *Registry) EnrollDeparture(ctx context.Context, d HADeparture, inbox string) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "enroll", Departure: d, Key: inbox})
	return err
}

type HADepartureSummary struct {
	Count  int
	Oldest time.Time
}

func (r *Registry) DepartureSummary(ctx context.Context) (HADepartureSummary, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "summary"})
	return out.Summary, err
}
func (r *Registry) PendingDepartures(ctx context.Context, at time.Time, limit int) ([]HADeparture, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "pending", At: at, Limit: limit})
	return out.Departures, err
}
func (r *Registry) RetryDeparture(ctx context.Context, id string, at, next time.Time, code string, page bool) (bool, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "retry_departure", ID: id, At: at, Next: next, Code: code, Page: page})
	return out.Found, err
}
func (r *Registry) SaveHAIdentity(ctx context.Context, b HABoxIdentity) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "identity_save", Identity: b})
	return err
}
func (r *Registry) HAIdentity(ctx context.Context, ref, iid string) (HABoxIdentity, bool, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "identity", ID: ref, Key: iid})
	return out.Identity, out.Found, err
}
func (r *Registry) LoadHAIdentityWalk(ctx context.Context) (HAIdentityWalk, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "walk"})
	return out.Walk, err
}
func (r *Registry) SaveHAIdentityWalk(ctx context.Context, w HAIdentityWalk) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "walk_save", Walk: w})
	return err
}
func (r *Registry) ReobserveDeparture(ctx context.Context, id string, at time.Time) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "reobserve", ID: id, At: at})
	return err
}
func (r *Registry) ClaimHAConfirmation(ctx context.Context, ref string, at time.Time) (bool, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "confirmation", ID: ref, At: at})
	return out.Found, err
}

func (r *Registry) haJournal(ctx context.Context, q haJournalRequest) (out haJournalResponse, err error) {
	if r.remote != nil {
		resp, e := r.remote.call(ctx, remoteRequest{Method: "HAJournal", HAJournal: q}, nil)
		return resp.HAJournal, e
	}
	switch q.Op {
	case "summary":
		rows, e := r.sql.QueryContext(ctx, `SELECT body FROM ha_departures WHERE phase<>'complete'`)
		if e != nil {
			return out, e
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if e = rows.Scan(&raw); e != nil {
				return out, e
			}
			var d HADeparture
			if e = json.Unmarshal(raw, &d); e != nil {
				return out, e
			}
			out.Summary.Count++
			at := d.EnrolledAt
			if at.IsZero() {
				at = d.ObservedAt
			}
			if out.Summary.Oldest.IsZero() || at.Before(out.Summary.Oldest) {
				out.Summary.Oldest = at
			}
		}
		err = rows.Err()

	case "identity_page":
		if q.At.IsZero() {
			return out, ErrHAJournal
		}
		res, e := r.sql.ExecContext(ctx, `INSERT INTO ha_identity_pages(id,last_page) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET last_page=excluded.last_page WHERE last_page<=?`, journalTime(q.At), journalTime(q.At.Add(-time.Hour)))
		if e != nil {
			return out, e
		}
		n, e := res.RowsAffected()
		out.Found = n == 1
		return out, e
	case "hint_count":
		err = r.sql.QueryRowContext(ctx, `SELECT count(*) FROM ha_pending_terminations`).Scan(&out.Count)
		return out, err
	case "departure", "scan", "scan_save":
		return r.departureScanJournal(ctx, q)
	case "park":
		h := q.Hint
		if len(h.Account) != 12 || len(h.Region) == 0 || len(h.Region) > 32 || len(h.IID) > 32 || len(h.IID) < 3 || h.ReceivedAt.IsZero() {
			return out, ErrHAJournal
		}
		tx, e := r.beginClaimTransaction(ctx, true)
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		if _, e = tx.ExecContext(ctx, `INSERT INTO ha_pending_terminations(account,region,iid,received,next_attempt) VALUES(?,?,?,?,?) ON CONFLICT(account,region,iid) DO UPDATE SET received=max(received,excluded.received)`, h.Account, h.Region, h.IID, journalTime(h.ReceivedAt), journalTime(h.ReceivedAt)); e != nil {
			return out, e
		}
		if q.Key != "" {
			if _, e = tx.ExecContext(ctx, `DELETE FROM ha_termination_inbox WHERE key=?`, q.Key); e != nil {
				return out, e
			}
		}
		err = tx.Commit()
	case "hints":
		if q.Limit < 1 || q.Limit > 32 {
			return out, ErrHAJournal
		}
		rows, e := r.sql.QueryContext(ctx, `SELECT account,region,iid,received,next_attempt,last_page,last_error FROM ha_pending_terminations WHERE next_attempt<=? ORDER BY next_attempt,received,account,region,iid LIMIT ?`, journalTime(q.At), q.Limit)
		if e != nil {
			return out, e
		}
		defer rows.Close()
		for rows.Next() {
			var h HAPendingTermination
			var at, next, page int64
			if e = rows.Scan(&h.Account, &h.Region, &h.IID, &at, &next, &page, &h.LastError); e != nil {
				return out, e
			}
			h.ReceivedAt = journalDate(at)
			h.NextAttempt = journalDate(next)
			h.LastPage = journalDate(page)
			out.Hints = append(out.Hints, h)
		}
		err = rows.Err()
	case "remove_hint":
		h := q.Hint
		_, err = r.sql.ExecContext(ctx, `DELETE FROM ha_pending_terminations WHERE account=? AND region=? AND iid=? AND received<=?`, h.Account, h.Region, h.IID, journalTime(h.ReceivedAt))
	case "retry_hint":
		h := q.Hint
		tx, e := r.beginClaimTransaction(ctx, true)
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		res, e := tx.ExecContext(ctx, `UPDATE ha_pending_terminations SET last_page=? WHERE account=? AND region=? AND iid=? AND (last_page=0 OR last_page<=?)`, journalTime(q.At), h.Account, h.Region, h.IID, journalTime(q.At.Add(-time.Hour)))
		if e != nil {
			return out, e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return out, e
		}
		out.Found = false
		if n == 1 {
			res, e = tx.ExecContext(ctx, `INSERT INTO ha_identity_pages(id,last_page) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET last_page=excluded.last_page WHERE last_page<=?`, journalTime(q.At), journalTime(q.At.Add(-time.Hour)))
			if e != nil {
				return out, e
			}
			n, e = res.RowsAffected()
			if e != nil {
				return out, e
			}
			out.Found = n == 1
		}
		if _, e = tx.ExecContext(ctx, `UPDATE ha_pending_terminations SET next_attempt=?,`+hintLastError+` WHERE account=? AND region=? AND iid=?`, journalTime(q.At.Add(30*time.Second)), q.Code, h.Account, h.Region, h.IID); e != nil {
			return out, e
		}
		err = tx.Commit()
	case "retry_hint_once":
		h := q.Hint
		if q.Code == "" || strings.Contains(q.Code, " ") {
			return out, ErrHAJournal
		}
		tx, e := r.beginClaimTransaction(ctx, true)
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		var last string
		if e = tx.QueryRowContext(ctx, `SELECT last_error FROM ha_pending_terminations WHERE account=? AND region=? AND iid=?`, h.Account, h.Region, h.IID).Scan(&last); e != nil {
			if errors.Is(e, sql.ErrNoRows) {
				return out, nil
			}
			return out, e
		}
		if !hintPaged(last) {
			res, e := tx.ExecContext(ctx, `INSERT INTO ha_identity_pages(id,last_page) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET last_page=excluded.last_page WHERE last_page<=?`, journalTime(q.At), journalTime(q.At.Add(-time.Hour)))
			if e != nil {
				return out, e
			}
			n, e := res.RowsAffected()
			if e != nil {
				return out, e
			}
			out.Found = n == 1
			last = q.Code
		}
		if out.Found {
			_, e = tx.ExecContext(ctx, `UPDATE ha_pending_terminations SET next_attempt=?,last_page=?,`+hintLastError+` WHERE account=? AND region=? AND iid=?`, journalTime(q.At.Add(30*time.Second)), journalTime(q.At), last, h.Account, h.Region, h.IID)
		} else {
			_, e = tx.ExecContext(ctx, `UPDATE ha_pending_terminations SET next_attempt=?,`+hintLastError+` WHERE account=? AND region=? AND iid=?`, journalTime(q.At.Add(30*time.Second)), last, h.Account, h.Region, h.IID)
		}
		if e != nil {
			return out, e
		}
		err = tx.Commit()
	case "hint_paged":
		h := q.Hint
		if q.Code == "" || strings.Contains(q.Code, " ") {
			return out, ErrHAJournal
		}
		_, err = r.sql.ExecContext(ctx, `UPDATE ha_pending_terminations SET `+hintLastError+` WHERE account=? AND region=? AND iid=? AND last_error=?`, pagedHintCode(q.Code), h.Account, h.Region, h.IID, q.Code)
	case "reobserve":
		tx, e := r.beginClaimTransaction(ctx, true)
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		var body []byte
		if e = tx.QueryRowContext(ctx, `SELECT body FROM ha_departures WHERE id=? AND phase<>'complete'`, q.ID).Scan(&body); e != nil {
			return out, e
		}
		var d HADeparture
		if e = json.Unmarshal(body, &d); e != nil {
			return out, e
		}
		if q.At.IsZero() || q.At.Before(d.ObservedAt) {
			return out, ErrHAJournal
		}
		if d.EnrolledAt.IsZero() {
			d.EnrolledAt = d.ObservedAt
		}
		d.ObservedAt = q.At
		d.InventoryGeneration = ""
		d.Phase = "pending"
		body, e = json.Marshal(d)
		if e != nil {
			return out, e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE ha_departures SET body=?,phase='pending' WHERE id=?`, body, q.ID); e != nil {
			return out, e
		}
		err = tx.Commit()

	case "confirmation":
		tx, e := r.beginClaimTransaction(ctx, true)
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		var next int64
		var attempts int
		e = tx.QueryRowContext(ctx, `SELECT next_attempt,attempts FROM ha_confirmation_retries WHERE ref=?`, q.ID).Scan(&next, &attempts)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return out, e
		}
		if journalTime(q.At) < next {
			return out, nil
		}
		waits := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}
		wait := waits[min(attempts, 3)]
		_, e = tx.ExecContext(ctx, `INSERT INTO ha_confirmation_retries(ref,next_attempt,attempts) VALUES(?,?,?) ON CONFLICT(ref) DO UPDATE SET next_attempt=excluded.next_attempt,attempts=excluded.attempts`, q.ID, journalTime(q.At.Add(wait)), min(attempts+1, 3))
		if e != nil {
			return out, e
		}
		err = tx.Commit()
		out.Found = err == nil

	case "record":
		if q.ID == "" || len(q.ID) > 1024 || len(q.Body) > hadeparture.MaxBodyBytes || q.At.IsZero() {
			return out, ErrHAJournal
		}
		key := fmt.Sprintf("%x", sha256.Sum256(append(append([]byte(q.ID), 0), q.Body...)))
		tx, e := r.beginClaimTransaction(ctx, true)
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		var exists int
		if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM ha_termination_inbox WHERE key=?`, key).Scan(&exists); e != nil {
			return out, e
		}
		if exists != 0 {
			return out, nil
		}
		var count int
		if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM ha_termination_inbox`).Scan(&count); e != nil {
			return out, e
		}
		if count >= hadeparture.MaxInboxRows {
			return out, ErrHAJournal
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO ha_termination_inbox(key,message_id,body,received,next_attempt) VALUES(?,?,?,?,?)`, key, q.ID, q.Body, journalTime(q.At), journalTime(q.At))
		if e != nil {
			return out, e
		}
		err = tx.Commit()
	case "inbox":
		if q.Limit < 1 || q.Limit > 32 {
			return out, ErrHAJournal
		}
		rows, e := r.sql.QueryContext(ctx, `SELECT key,message_id,body,received,next_attempt,last_error FROM ha_termination_inbox WHERE next_attempt<=? ORDER BY next_attempt,received,key LIMIT ?`, journalTime(q.At), q.Limit)
		if e != nil {
			return out, e
		}
		defer rows.Close()
		for rows.Next() {
			var row HATerminationInbox
			var at, next int64
			if e = rows.Scan(&row.Key, &row.MessageID, &row.Body, &at, &next, &row.LastError); e != nil {
				return out, e
			}
			row.ReceivedAt = journalDate(at)
			row.NextAttempt = journalDate(next)
			out.Inbox = append(out.Inbox, row)
		}
		err = rows.Err()
	case "reject":
		_, err = r.sql.ExecContext(ctx, `DELETE FROM ha_termination_inbox WHERE key=?`, q.Key)
	case "retry_inbox":
		_, err = r.sql.ExecContext(ctx, `UPDATE ha_termination_inbox SET next_attempt=?,last_error=? WHERE key=?`, journalTime(q.Next), q.Code, q.Key)
	case "enroll":
		d := q.Departure
		if d.ID == "" || d.ObservedAt.IsZero() || d.ProofKey == "" || d.ProofDigest == "" || d.Box.Ref == "" || d.Box.InstanceID == "" {
			return out, ErrHAJournal
		}
		d.EnrolledAt = d.ObservedAt
		d.Phase = "pending"
		d.LastPage = time.Time{}
		d.LastError = ""
		d.NextAttempt = d.ObservedAt
		body, e := json.Marshal(d)
		if e != nil {
			return out, e
		}
		tx, e := r.beginClaimTransaction(ctx, true)
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		// Replays preserve retry, phase and evidence provenance.
		if _, e = tx.ExecContext(ctx, `INSERT OR IGNORE INTO ha_departures(id,body,next_attempt) VALUES(?,?,?)`, d.ID, body, journalTime(d.NextAttempt)); e != nil {
			return out, e
		}
		if q.Key != "" {
			if _, e = tx.ExecContext(ctx, `DELETE FROM ha_termination_inbox WHERE key=?`, q.Key); e != nil {
				return out, e
			}
		}
		err = tx.Commit()
	case "pending":
		if q.Limit < 1 || q.Limit > 32 {
			return out, ErrHAJournal
		}
		rows, e := r.sql.QueryContext(ctx, `SELECT body,phase,next_attempt,last_page,last_error FROM ha_departures WHERE phase<>'complete' AND next_attempt<=? ORDER BY next_attempt,id LIMIT ?`, journalTime(q.At), q.Limit)
		if e != nil {
			return out, e
		}
		defer rows.Close()
		for rows.Next() {
			var body []byte
			var d HADeparture
			var phase, code string
			var next, page int64
			if e = rows.Scan(&body, &phase, &next, &page, &code); e != nil {
				return out, e
			}
			if e = json.Unmarshal(body, &d); e != nil {
				return out, e
			}
			d.Phase = phase
			d.LastError = code
			d.NextAttempt = journalDate(next)
			d.LastPage = journalDate(page)
			out.Departures = append(out.Departures, d)
		}
		err = rows.Err()
	case "retry_departure":
		tx, e := r.beginClaimTransaction(ctx, true)
		if e != nil {
			return out, e
		}
		defer tx.Rollback()
		var body []byte
		if e = tx.QueryRowContext(ctx, `SELECT body FROM ha_departures WHERE id=?`, q.ID).Scan(&body); e != nil {
			return out, e
		}
		var d HADeparture
		if e = json.Unmarshal(body, &d); e != nil {
			return out, e
		}
		if q.Code != "reserve" {
			if q.Code == "scan" || q.Code == "pending" || q.Code == "inventory" {
				d.RetryCount = 0
			} else {
				waits := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}
				next := q.At.Add(waits[min(d.RetryCount, 3)])
				if next.After(q.Next) {
					q.Next = next
				}
				d.RetryCount = min(d.RetryCount+1, 3)
			}
			body, e = json.Marshal(d)
			if e != nil {
				return out, e
			}
			if _, e = tx.ExecContext(ctx, `UPDATE ha_departures SET body=? WHERE id=?`, body, q.ID); e != nil {
				return out, e
			}
		}
		if q.Page {
			res, e := tx.ExecContext(ctx, `UPDATE ha_departures SET last_page=? WHERE id=? AND phase<>'complete' AND (last_page=0 OR last_page<=?)`, journalTime(q.At), q.ID, journalTime(q.At.Add(-time.Hour)))
			if e != nil {
				return out, e
			}
			n, e := res.RowsAffected()
			if e != nil {
				return out, e
			}
			out.Found = n == 1
		}
		if _, e = tx.ExecContext(ctx, `UPDATE ha_departures SET next_attempt=?,last_error=? WHERE id=? AND phase<>'complete'`, journalTime(q.Next), q.Code, q.ID); e != nil {
			return out, e
		}
		err = tx.Commit()
	case "identity_save":
		err = r.saveHAIdentity(ctx, q.Identity)
	case "identity":
		out.Identity, out.Found, err = r.loadHAIdentity(ctx, q.ID, q.Key)
	case "walk_save":
		if len(q.Walk.Keys) > 1000 || q.Walk.Offset < 0 || q.Walk.Offset > len(q.Walk.Keys) {
			return out, ErrHAJournal
		}
		body, e := json.Marshal(q.Walk)
		if e != nil {
			return out, e
		}
		_, err = r.sql.ExecContext(ctx, `INSERT INTO ha_identity_walk(id,body) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET body=excluded.body`, body)
	case "walk":
		var body []byte
		err = r.sql.QueryRowContext(ctx, `SELECT body FROM ha_identity_walk WHERE id=1`).Scan(&body)
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		if err == nil {
			err = json.Unmarshal(body, &out.Walk)
		}
	default:
		return out, ErrHAJournal
	}
	return out, err
}

func (r *Registry) PendingTerminationCount(ctx context.Context) (int, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "hint_count"})
	return out.Count, err
}
