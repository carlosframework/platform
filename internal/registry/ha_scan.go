package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
)

type HADepartureHostScan struct {
	RecordDigest, Lifetime string
	Observed               hafresh.View
	Result                 string
	NotBefore              time.Time
}
type HADepartureVisit struct {
	RecordDigest string
	Unresolved   bool
	NotBefore    time.Time
}

type HADepartureScan struct {
	Version             uint64
	Generation          string
	InventoryGeneration string
	Cursor              int
	Rescan              bool
	Unresolved          int
	Waiting             int
	NotBefore           time.Time
	Visited             map[string]HADepartureVisit
	Hosts               map[string]HADepartureHostScan
	DeleteUncertain     bool
	EdgesETag           string
	PermissionAlerted   bool
}

func (r *Registry) Departure(ctx context.Context, id string) (HADeparture, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "departure", ID: id})
	if err != nil {
		return HADeparture{}, err
	}
	if len(out.Departures) != 1 {
		return HADeparture{}, ErrHAJournal
	}
	return out.Departures[0], nil
}
func (r *Registry) DepartureScan(ctx context.Context, id string) (HADepartureScan, error) {
	out, err := r.haJournal(ctx, haJournalRequest{Op: "scan", ID: id})
	return out.Scan, err
}
func (r *Registry) SaveDepartureScan(ctx context.Context, id, phase string, s HADepartureScan) error {
	_, err := r.haJournal(ctx, haJournalRequest{Op: "scan_save", ID: id, Code: phase, Scan: s})
	return err
}
func (r *Registry) departureScanJournal(ctx context.Context, q haJournalRequest) (out haJournalResponse, err error) {
	if q.Op == "departure" {
		var body []byte
		var phase, code string
		var next, page int64
		err = r.sql.QueryRowContext(ctx, `SELECT body,phase,next_attempt,last_page,last_error FROM ha_departures WHERE id=?`, q.ID).Scan(&body, &phase, &next, &page, &code)
		if err != nil {
			return out, err
		}
		var d HADeparture
		if err = json.Unmarshal(body, &d); err != nil {
			return out, err
		}
		d.Phase = phase
		d.LastError = code
		d.NextAttempt = journalDate(next)
		d.LastPage = journalDate(page)
		out.Departures = []HADeparture{d}
		return out, nil
	}
	if q.Op == "scan" {
		var body []byte
		err = r.sql.QueryRowContext(ctx, `SELECT body FROM ha_departure_scans WHERE id=?`, q.ID).Scan(&body)
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		if err == nil {
			err = json.Unmarshal(body, &out.Scan)
		}
		return out, err
	}
	tx, err := r.beginClaimTransaction(ctx, true)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var phase string
	if err = tx.QueryRowContext(ctx, `SELECT phase FROM ha_departures WHERE id=?`, q.ID).Scan(&phase); err != nil {
		return out, err
	}
	allowed := map[string]map[string]bool{
		"pending": {"scanning": true}, "scanning": {"scanning": true, "authority_complete": true},
		"authority_complete":      {"scanning": true, "authority_complete": true, "edges_deleted_or_absent": true},
		"edges_deleted_or_absent": {"edges_deleted_or_absent": true, "indexed": true}, "indexed": {"complete": true},
	}
	if !allowed[phase][q.Code] {
		return out, ErrHAJournal
	}
	s := q.Scan
	s.Version++
	body, err := json.Marshal(s)
	if err != nil {
		return out, err
	}
	var res sql.Result
	if q.Scan.Version == 0 {
		res, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO ha_departure_scans(id,body,version) VALUES(?,?,?)`, q.ID, body, s.Version)
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE ha_departure_scans SET body=?,version=? WHERE id=? AND version=?`, body, s.Version, q.ID, q.Scan.Version)
	}
	if err != nil {
		return out, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return out, err
	}
	if n != 1 {
		return out, ErrHAChanged
	}
	if _, err = tx.ExecContext(ctx, `UPDATE ha_departures SET phase=? WHERE id=?`, q.Code, q.ID); err != nil {
		return out, err
	}
	return out, tx.Commit()
}
