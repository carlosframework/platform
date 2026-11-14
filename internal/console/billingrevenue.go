package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

// billingFact is what the billing figures know of one live account: the
// account, its plan row, its house mark, its billing row and whether its
// subscription has been paid for.
type billingFact struct {
	AccountID         int64
	Sqid, Name        string
	Created           time.Time
	Apps              int
	Plan              string
	PlanName          string // what people see Plan called (Catalog.DisplayName); set by billingRevenueNow
	Packs             map[string]int
	PlanSource        string
	Sponsored         bool // the plan row's source is sponsored, or it carries sponsored limits
	House             bool // a billing_house row
	Subscription      string
	ProviderStatus    string // for display only; the figures read Billable and RenewalFailing
	Billable          bool   // billing.Subscription.Billable, as last read
	RenewalFailing    bool   // billing.Subscription.RenewalFailing, as last read
	Currency          string // lower case
	CancelAtPeriodEnd bool
	PeriodEnd         time.Time
	Annual            int64 // -1 unknown
	FactsReadAt       time.Time
	// Subscribed is a subscription the provider may still charge or
	// collect on (billing_accounts live, billing.Subscription.Live), whatever
	// its entitlement: the daily account rows are kept for these.
	Subscribed bool
	// Paid and FirstPaid: a subscription payment for Subscription is
	// recorded, and the earliest one's time.
	Paid      bool
	FirstPaid time.Time
}

// BillingFacts reads every live account, in id order, in one query.
func (s *Store) BillingFacts() ([]billingFact, error) {
	rows, err := s.db.Query(`SELECT a.id, a.sqid, a.name, a.created_at,
 (SELECT COUNT(*) FROM apps WHERE apps.account_id = a.id AND apps.deleted_at = 0),
 COALESCE(p.plan, ''), COALESCE(p.packs, '{}'), COALESCE(p.source, ''), COALESCE(p.sponsored, ''),
 EXISTS(SELECT 1 FROM billing_house h WHERE h.account_id = a.id),
 COALESCE(b.subscription, ''), COALESCE(b.provider_status, ''), COALESCE(b.currency, ''),
 COALESCE(b.cancel_at_period_end, 0), COALESCE(b.period_end, 0), COALESCE(b.annual_amount, -1),
 COALESCE(b.facts_read_at, 0), COALESCE(b.live, 0), COALESCE(b.billable, 0), COALESCE(b.renewal_failing, 0),
 (SELECT MIN(bp.at) FROM billing_payments bp WHERE bp.kind = ? AND b.subscription != '' AND bp.subscription = b.subscription)
 FROM accounts a
 LEFT JOIN account_plans p ON p.account_id = a.id
 LEFT JOIN billing_accounts b ON b.account_id = a.id
 WHERE a.deleted_at = 0 ORDER BY a.id`, string(billing.PaymentSubscription))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []billingFact
	for rows.Next() {
		var f billingFact
		var created, periodEnd, factsRead int64
		var packs, sponsored string
		var live bool
		var firstPaid sql.NullInt64
		if err := rows.Scan(&f.AccountID, &f.Sqid, &f.Name, &created, &f.Apps,
			&f.Plan, &packs, &f.PlanSource, &sponsored, &f.House,
			&f.Subscription, &f.ProviderStatus, &f.Currency,
			&f.CancelAtPeriodEnd, &periodEnd, &f.Annual, &factsRead, &live, &f.Billable, &f.RenewalFailing, &firstPaid); err != nil {
			return nil, err
		}
		if packs != "" && packs != "{}" {
			if err := json.Unmarshal([]byte(packs), &f.Packs); err != nil {
				return nil, fmt.Errorf("account %d packs: %w", f.AccountID, err)
			}
		}
		f.Created = time.Unix(created, 0).UTC()
		f.PeriodEnd, f.FactsReadAt = timeOrZero(periodEnd), timeOrZero(factsRead)
		f.Currency = strings.ToLower(f.Currency)
		f.Sponsored = f.PlanSource == PlanSourceSponsored || sponsored != ""
		f.Subscribed = f.Subscription != "" && live
		if firstPaid.Valid {
			f.Paid, f.FirstPaid = true, time.Unix(firstPaid.Int64, 0).UTC()
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// billingGroup is the one group an account falls in (spec §4.7).
type billingGroup string

const (
	groupOurs      billingGroup = "ours"
	groupPaying    billingGroup = "paying"
	groupHouse     billingGroup = "house"
	groupSponsored billingGroup = "sponsored"
	groupFree      billingGroup = "free"
)

// billingGroupOrder is the page's tab order.
var billingGroupOrder = []billingGroup{groupPaying, groupFree, groupSponsored, groupHouse, groupOurs}

// payingNow is §4.2's paying: the provider counts the subscription as
// running and charging (Billable, a failing renewal included), and a
// payment for it has been received. Trials and subscriptions never paid
// are not paying.
func payingNow(f billingFact) bool {
	return f.Paid && f.Subscription != "" && f.Billable
}

// billingGroupOf decides an account's group, in §4.7's order: the exempt
// account is ours; paying with a non-zero (or unknown) yearly amount is
// paying; then a house mark, then a sponsorship; free otherwise.
func billingGroupOf(f billingFact, exemptID int64) billingGroup {
	switch {
	case f.AccountID == exemptID:
		return groupOurs
	case payingNow(f) && f.Annual != 0:
		return groupPaying
	case f.House:
		return groupHouse
	case f.Sponsored:
		return groupSponsored
	}
	return groupFree
}

// factsRequired is the one set of accounts whose billing facts must be
// current for any figure built from them: not exempt, with a subscription
// that is live (billing_accounts live). It is exactly the set that gets a
// daily account row (Ruling 18), and it holds every account ARR counts as
// paying (a subscription read sets Billable only with Live).
//
// The invariant: a figure built from billing facts is complete only if
// every account in factsRequired has fresh facts (read less than
// billingFactsMaxAge ago; never read is stale) and a known yearly amount.
// StaleFacts (moneyInputsFor) and Unknown (arrOf) both count over this set
// and nothing else; no other code decides which accounts must be current.
// An account the migration left at its defaults (not billable, amount -1,
// never read) is in it as soon as its subscription is live, so it refuses
// the figure until it is read rather than dropping out of it.
func factsRequired(f billingFact, exemptID int64) bool {
	return f.AccountID != exemptID && f.Subscribed
}

// inARR is an account ARR counts: paying, not cancelling, a known
// non-zero yearly amount, not exempt.
func inARR(f billingFact, exemptID int64) bool {
	return f.AccountID != exemptID && payingNow(f) && !f.CancelAtPeriodEnd && f.Annual > 0
}

// arrTotals is ARR by currency and in euros at RateDay's rates. Paying
// counts the paying group; Attention its accounts whose renewal is failing
// or cancelling; Unknown the factsRequired accounts whose yearly amount is
// unknown, paying or not, cancelling ones included (left out of ByCurrency;
// their daily rows would store the unknown amount, so the gate refuses
// either way). EUR is 0 when a currency has no rate.
type arrTotals struct {
	ByCurrency                 map[string]int64
	EUR                        int64
	RateDay                    string
	Paying, Attention, Unknown int
}

// arrOf totals ARR over facts. Each currency's total converts once.
func arrOf(facts []billingFact, exemptID int64, r eurRates) arrTotals {
	t := arrTotals{ByCurrency: map[string]int64{}, RateDay: r.Day}
	for _, f := range facts {
		if factsRequired(f, exemptID) && f.Annual == -1 {
			t.Unknown++
		}
		if billingGroupOf(f, exemptID) != groupPaying {
			continue
		}
		t.Paying++
		if f.RenewalFailing || f.CancelAtPeriodEnd {
			t.Attention++
		}
		if inARR(f, exemptID) {
			t.ByCurrency[f.Currency] += f.Annual
		}
	}
	for _, c := range slices.Sorted(maps.Keys(t.ByCurrency)) {
		cents, ok := r.eurCents(t.ByCurrency[c], c)
		if !ok {
			t.EUR = 0
			break
		}
		t.EUR += cents
	}
	return t
}

// migrateBillingSnapshots adds the daily ARR snapshot: one row per day
// with the totals and whether its inputs were complete, and one row per
// factsRequired account per day. Called from migrateBillingMoney.
func (s *Store) migrateBillingSnapshots() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS billing_arr_daily (
  day        TEXT PRIMARY KEY,
  arr        TEXT NOT NULL,
  arr_eur    INTEGER NOT NULL,
  rate_day   TEXT NOT NULL,
  paying     INTEGER NOT NULL,
  complete   INTEGER NOT NULL,
  why        TEXT NOT NULL,
  written_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS billing_account_daily (
  day        TEXT NOT NULL,
  account_id INTEGER NOT NULL,
  annual     INTEGER NOT NULL,
  currency   TEXT NOT NULL,
  annual_eur INTEGER NOT NULL,
  paying     INTEGER NOT NULL,
  in_arr     INTEGER NOT NULL,
  PRIMARY KEY (day, account_id)
);`)
	return err
}

// arrSnapshot is one day's ARR row. ARR is in minor units by currency.
type arrSnapshot struct {
	Day      string
	ARR      map[string]int64
	EUR      int64
	RateDay  string
	Paying   int
	Complete bool
	Why      string
}

// accountDay is one account's row of a day. Annual is -1 when unknown;
// AnnualEUR is 0 when Annual is not positive or has no rate.
type accountDay struct {
	Day           string
	AccountID     int64
	Annual        int64
	Currency      string
	AnnualEUR     int64
	Paying, InARR bool
}

// snapshotDayFormat is a snapshot's day, in UTC.
const snapshotDayFormat = "2006-01-02"

// PutDailySnapshot writes today's snapshot in one transaction: the ARR row
// is upserted and every account row of the day replaced. Any other day is
// refused: earlier days are frozen, later ones not yet begun.
func (s *Store) PutDailySnapshot(a arrSnapshot, accounts []accountDay, today string, now time.Time) error {
	if a.Day != today {
		return fmt.Errorf("billing snapshot: %s is not today (%s)", a.Day, today)
	}
	for _, r := range accounts {
		if r.Day != a.Day {
			return fmt.Errorf("billing snapshot: account %d row for %s in %s's snapshot", r.AccountID, r.Day, a.Day)
		}
	}
	arr := a.ARR
	if arr == nil {
		arr = map[string]int64{}
	}
	raw, err := json.Marshal(arr)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO billing_arr_daily (day, arr, arr_eur, rate_day, paying, complete, why, written_at)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(day) DO UPDATE SET arr = excluded.arr, arr_eur = excluded.arr_eur, rate_day = excluded.rate_day,
  paying = excluded.paying, complete = excluded.complete, why = excluded.why, written_at = excluded.written_at`,
		a.Day, string(raw), a.EUR, a.RateDay, a.Paying, a.Complete, a.Why, now.Unix()); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM billing_account_daily WHERE day = ?`, a.Day); err != nil {
		return err
	}
	for _, r := range accounts {
		if _, err := tx.Exec(`INSERT INTO billing_account_daily (day, account_id, annual, currency, annual_eur, paying, in_arr)
 VALUES (?, ?, ?, ?, ?, ?, ?)`, r.Day, r.AccountID, r.Annual, r.Currency, r.AnnualEUR, r.Paying, r.InARR); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ARRSnapshots lists the ARR rows from fromDay to toDay inclusive, oldest
// first.
func (s *Store) ARRSnapshots(fromDay, toDay string) ([]arrSnapshot, error) {
	rows, err := s.db.Query(`SELECT day, arr, arr_eur, rate_day, paying, complete, why FROM billing_arr_daily
 WHERE day >= ? AND day <= ? ORDER BY day`, fromDay, toDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []arrSnapshot
	for rows.Next() {
		var a arrSnapshot
		var raw string
		if err := rows.Scan(&a.Day, &raw, &a.EUR, &a.RateDay, &a.Paying, &a.Complete, &a.Why); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &a.ARR); err != nil {
			return nil, fmt.Errorf("billing snapshot %s: %w", a.Day, err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AccountDays lists the account rows from fromDay to toDay inclusive, by
// day then account.
func (s *Store) AccountDays(fromDay, toDay string) ([]accountDay, error) {
	rows, err := s.db.Query(`SELECT day, account_id, annual, currency, annual_eur, paying, in_arr FROM billing_account_daily
 WHERE day >= ? AND day <= ? ORDER BY day, account_id`, fromDay, toDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []accountDay
	for rows.Next() {
		var r accountDay
		if err := rows.Scan(&r.Day, &r.AccountID, &r.Annual, &r.Currency, &r.AnnualEUR, &r.Paying, &r.InARR); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FirstSnapshotDay is the oldest snapshot's day; "" when none.
func (s *Store) FirstSnapshotDay() (string, error) {
	var day sql.NullString
	if err := s.db.QueryRow(`SELECT MIN(day) FROM billing_arr_daily`).Scan(&day); err != nil {
		return "", err
	}
	return day.String, nil
}

// billingRevenue is the revenue as of now: ARR, the group counts, the
// first snapshot this month and the gate's inputs. Plan 2's pages and the
// billing revenue door read through it.
type billingRevenue struct {
	arrTotals
	Groups   map[billingGroup]int
	Accounts int
	// MonthStart is the first snapshot on or after the 1st of this month
	// (UTC); nil when none.
	MonthStart *arrSnapshot
	TestMode   bool
	Inputs     moneyInputs
}

var errBillingOff = errors.New("billing is off")

// billingRevenueNow reads the facts, the rates and the reconcile once and
// totals them. ARR converts at the same rates the gate's inputs hold.
func (s *Server) billingRevenueNow(now time.Time) (billingRevenue, []billingFact, error) {
	if s.billing == nil {
		return billingRevenue{}, nil, errBillingOff
	}
	exempt := s.store.planExemptID
	facts, err := s.store.BillingFacts()
	if err != nil {
		return billingRevenue{}, nil, err
	}
	for i := range facts {
		facts[i].PlanName = s.cfg.PlanCatalog.DisplayName(facts[i].Plan)
	}
	// Unknown does not depend on the rates: the inputs read the rates once,
	// and ARR converts at those.
	in, err := s.moneyInputsFor(now, facts, arrOf(facts, exempt, eurRates{}))
	if err != nil {
		return billingRevenue{}, nil, err
	}
	rev := billingRevenue{
		arrTotals: arrOf(facts, exempt, in.Rates),
		Groups:    map[billingGroup]int{},
		Accounts:  len(facts),
		TestMode:  !s.billing.cfg.LiveMode,
		Inputs:    in,
	}
	for _, f := range facts {
		rev.Groups[billingGroupOf(f, exempt)]++
	}
	utc := now.UTC()
	first := time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC)
	snaps, err := s.store.ARRSnapshots(first.Format(snapshotDayFormat), utc.Format(snapshotDayFormat))
	if err != nil {
		return billingRevenue{}, nil, err
	}
	if len(snaps) > 0 {
		rev.MonthStart = &snaps[0]
	}
	return rev, facts, nil
}

// billingSnapshotPass writes today's (UTC) snapshot: ARR and one row per
// factsRequired account, complete only when every input they use is
// (moneyReady; the facts and amounts inputs count over the same set). Every pass rewrites today; the day's last pass is what
// stays. No earlier day is ever written, so history starts at the first
// pass.
func (s *Server) billingSnapshotPass(ctx context.Context, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rev, facts, err := s.billingRevenueNow(now)
	if err != nil {
		return err
	}
	exempt := s.store.planExemptID
	today := now.UTC().Format(snapshotDayFormat)
	var rows []accountDay
	seen := map[string]bool{}
	for c := range rev.ByCurrency {
		seen[c] = true
	}
	for _, f := range facts {
		if !factsRequired(f, exempt) {
			continue
		}
		r := accountDay{Day: today, AccountID: f.AccountID, Annual: f.Annual, Currency: f.Currency,
			Paying: payingNow(f), InARR: inARR(f, exempt)}
		if f.Annual > 0 {
			// The account rows convert their own currencies too, so the
			// gate covers them.
			seen[f.Currency] = true
			if eur, ok := rev.Inputs.Rates.eurCents(f.Annual, f.Currency); ok {
				r.AnnualEUR = eur
			}
		}
		rows = append(rows, r)
	}
	currencies := slices.Sorted(maps.Keys(seen))
	ok, why := moneyReady(rev.Inputs, moneyUse{
		Inputs:     inFacts | inPayments | inAmounts | ratesUse(currencies...),
		Currencies: currencies,
	})
	snap := arrSnapshot{Day: today, ARR: rev.ByCurrency, EUR: rev.EUR, RateDay: rev.RateDay,
		Paying: rev.Paying, Complete: ok, Why: why}
	return s.store.PutDailySnapshot(snap, rows, today, now)
}
