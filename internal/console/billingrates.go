package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/carlosframework/platform/internal/fxrate"
	"github.com/carlosframework/platform/internal/minorunits"
)

// billingRatesEvery is how old the newest stored euro rates must be before
// billingRatesPass fetches again. The ECB publishes once a working day.
const billingRatesEvery = 20 * time.Hour

// eurRates is one stored day's euro reference rates: Day is the
// publisher's date, FetchedAt the newest time that day's set was fetched,
// and PerEUR maps a lower-case currency to its units per euro.
type eurRates struct {
	Day       string
	FetchedAt time.Time
	PerEUR    map[string]float64
}

// eurCents converts minor units of currency to euro cents: euros are
// themselves, another currency is divided by its rate, rounded. A
// two-decimal currency's minor units convert to cents directly; a
// zero-decimal one's (minorunits.ZeroDecimal: 1200 jpy is ¥1,200) are whole
// units, a hundred cents each. False when the currency has no rate, or the
// result is not a finite number within int64.
func (r eurRates) eurCents(minor int64, currency string) (int64, bool) {
	if currency == "eur" {
		return minor, true
	}
	rate, ok := r.PerEUR[currency]
	if !ok || !(rate > 0) || math.IsInf(rate, 0) {
		return 0, false
	}
	// float64(math.MaxInt64) is 2^63, itself out of range; -2^63 is in.
	units := float64(minor)
	if minorunits.ZeroDecimal(currency) {
		units *= 100
	}
	q := math.Round(units / rate)
	if math.IsNaN(q) || q >= float64(math.MaxInt64) || q < float64(math.MinInt64) {
		return 0, false
	}
	return int64(q), true
}

// PutEURRates stores a day's rates, one row per currency; a refetch of the
// same day overwrites its rates and fetched_at. All rows or none.
func (s *Store) PutEURRates(r fxrate.Rates, now time.Time) error {
	if r.Day == "" || len(r.PerEUR) == 0 {
		return errors.New("euro rates: empty set")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for c, v := range r.PerEUR {
		if _, err := tx.Exec(`INSERT INTO billing_eur_rates (day, currency, per_eur, fetched_at) VALUES (?, ?, ?, ?)
 ON CONFLICT(day, currency) DO UPDATE SET per_eur = excluded.per_eur, fetched_at = excluded.fetched_at`,
			r.Day, c, v, now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LatestEURRates is the newest stored day's rates, FetchedAt that day's
// newest fetched_at. A zero Day means no rates were ever stored.
func (s *Store) LatestEURRates() (eurRates, error) {
	var day string
	err := s.db.QueryRow(`SELECT day FROM billing_eur_rates ORDER BY day DESC LIMIT 1`).Scan(&day)
	if errors.Is(err, sql.ErrNoRows) {
		return eurRates{}, nil
	}
	if err != nil {
		return eurRates{}, err
	}
	rows, err := s.db.Query(`SELECT currency, per_eur, fetched_at FROM billing_eur_rates WHERE day = ?`, day)
	if err != nil {
		return eurRates{}, err
	}
	defer rows.Close()
	out := eurRates{Day: day, PerEUR: map[string]float64{}}
	var newest int64
	for rows.Next() {
		var c string
		var v float64
		var at int64
		if err := rows.Scan(&c, &v, &at); err != nil {
			return eurRates{}, err
		}
		out.PerEUR[c] = v
		newest = max(newest, at)
	}
	if err := rows.Err(); err != nil {
		return eurRates{}, err
	}
	out.FetchedAt = time.Unix(newest, 0).UTC()
	return out, nil
}

// eurRatesFetchedAt is the newest fetched_at of any stored row, so a
// source answering with an older day than the newest stored still waits
// out billingRatesEvery; false when no rates were ever stored.
func (s *Store) eurRatesFetchedAt() (time.Time, bool, error) {
	var last sql.NullInt64
	if err := s.db.QueryRow(`SELECT MAX(fetched_at) FROM billing_eur_rates`).Scan(&last); err != nil {
		return time.Time{}, false, err
	}
	if !last.Valid {
		return time.Time{}, false, nil
	}
	return time.Unix(last.Int64, 0).UTC(), true, nil
}

// billingRatesPass fetches the daily euro reference rates when none were
// fetched within billingRatesEvery. Without a Source it does nothing. A
// failed fetch stores nothing and returns the error; the last good rates
// stay in use.
func (s *Server) billingRatesPass(ctx context.Context, now time.Time) error {
	src := s.billing.cfg.Rates
	if src == nil {
		return nil
	}
	last, ok, err := s.store.eurRatesFetchedAt()
	if err != nil {
		return err
	}
	if ok && now.Sub(last) < billingRatesEvery {
		return nil
	}
	r, err := src.Latest(ctx)
	if err != nil {
		return fmt.Errorf("fetching: %w", err)
	}
	return s.store.PutEURRates(r, now)
}
