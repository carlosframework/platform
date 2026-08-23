// The timers table: scheduled work materialized per (host, name) — spec
// docs/superpowers/specs/2026-08-23-scheduled-work-design.md §5. Rows come
// from two writers with disjoint columns: converge (schedule.Converge) and
// the control socket own spec/path/kind; the runner owns next_at after the
// first fire, last_*, attempts. UpsertTimer encodes that split so neither
// writer can clobber the other. Deliberately NOT in Fingerprint(): a timer
// changes nothing about routing.
package registry

import (
	"database/sql"
	"errors"
	"os"
	"strings"
)

type Timer struct {
	Host, Name, Kind, Spec, Path string
	NextAt, LastAt               int64
	LastStatus                   string
	LastMs                       int64
	Attempts                     int
	CreatedAt                    int64
}

var ErrTimerKind = errors.New("registry: timer exists with a different kind")

const timerCols = `host, name, kind, spec, path, next_at, last_at, last_status, last_ms, attempts, created_at`

func scanTimer(row interface{ Scan(...any) error }) (Timer, error) {
	var t Timer
	err := row.Scan(&t.Host, &t.Name, &t.Kind, &t.Spec, &t.Path, &t.NextAt, &t.LastAt, &t.LastStatus, &t.LastMs, &t.Attempts, &t.CreatedAt)
	return t, err
}

// UpsertTimer inserts t, or updates an existing row's spec/path — moving
// next_at only when spec or path changed or t.NextAt is non-zero — and
// never touches the runner's columns on update.
func (r *Registry) UpsertTimer(t Timer) error {
	existing, err := r.GetTimer(t.Host, t.Name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		_, err := r.sql.Exec(`INSERT INTO timers (`+timerCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			t.Host, t.Name, t.Kind, t.Spec, t.Path, t.NextAt, t.LastAt, t.LastStatus, t.LastMs, t.Attempts, t.CreatedAt)
		return err
	case err != nil:
		return err
	}
	if existing.Kind != t.Kind {
		return ErrTimerKind
	}
	next := existing.NextAt
	if existing.Spec != t.Spec || existing.Path != t.Path || t.NextAt != 0 {
		next = t.NextAt
	}
	_, err = r.sql.Exec(`UPDATE timers SET spec=?, path=?, next_at=? WHERE host=? AND name=?`, t.Spec, t.Path, next, t.Host, t.Name)
	return err
}

func (r *Registry) GetTimer(host, name string) (*Timer, error) {
	t, err := scanTimer(r.sql.QueryRow(`SELECT `+timerCols+` FROM timers WHERE host=? AND name=?`, host, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (r *Registry) DeleteTimer(host, name string) error {
	_, err := r.sql.Exec(`DELETE FROM timers WHERE host=? AND name=?`, host, name)
	return err
}

func (r *Registry) queryTimers(q string, args ...any) ([]Timer, error) {
	rows, err := r.sql.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Timer
	for rows.Next() {
		t, err := scanTimer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *Registry) TimersFor(host string) ([]Timer, error) {
	return r.queryTimers(`SELECT `+timerCols+` FROM timers WHERE host=? ORDER BY name`, host)
}

func (r *Registry) DueTimers(now int64, limit int) ([]Timer, error) {
	return r.queryTimers(`SELECT `+timerCols+` FROM timers WHERE next_at > 0 AND next_at <= ? ORDER BY next_at, host, name LIMIT ?`, now, limit)
}

func (r *Registry) FireTimerNow(host, name string, now int64) error {
	_, err := r.sql.Exec(`UPDATE timers SET next_at=? WHERE host=? AND name=?`, now, host, name)
	return err
}

func (r *Registry) MarkTimerFired(host, name string, at int64, status string, ms int64, attempts int, next int64) error {
	_, err := r.sql.Exec(`UPDATE timers SET last_at=?, last_status=?, last_ms=?, attempts=?, next_at=? WHERE host=? AND name=?`,
		at, status, ms, attempts, next, host, name)
	return err
}

func (r *Registry) CountTimers(host, kind string) (int, error) {
	var n int
	err := r.sql.QueryRow(`SELECT COUNT(*) FROM timers WHERE host=? AND kind=?`, host, kind).Scan(&n)
	return n, err
}

// PruneTimers: rows for hosts no longer routed here, and finished once-rows
// older than doneBefore. An empty alive set deletes every row — callers pass
// the registry's own host list, so that only happens on an empty registry.
func (r *Registry) PruneTimers(alive map[string]bool, doneBefore int64) (int, error) {
	hosts := make([]any, 0, len(alive))
	for h := range alive {
		hosts = append(hosts, h)
	}
	q := `DELETE FROM timers WHERE (kind='once' AND next_at=0 AND last_at < ?)`
	args := []any{doneBefore}
	if len(hosts) == 0 {
		q += ` OR 1=1`
	} else {
		q += ` OR host NOT IN (?` + strings.Repeat(",?", len(hosts)-1) + `)`
		args = append(args, hosts...)
	}
	res, err := r.sql.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (r *Registry) DeleteTimersExcept(host, kind string, keep map[string]bool) (int, error) {
	names := make([]any, 0, len(keep))
	for n := range keep {
		names = append(names, n)
	}
	q := `DELETE FROM timers WHERE host=? AND kind=?`
	args := []any{host, kind}
	if len(names) > 0 {
		q += ` AND name NOT IN (?` + strings.Repeat(",?", len(names)-1) + `)`
		args = append(args, names...)
	}
	res, err := r.sql.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
