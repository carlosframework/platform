package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

// The sources an account's plan row can have. "default" rows are the ones
// EnsureDefaultPlans inserts for accounts nobody has assigned.
const (
	PlanSourceDefault   = "default"
	PlanSourceOperator  = "operator"
	PlanSourceSponsored = "sponsored"
	PlanSourceBilling   = "billing"
	// PlanSourcePlatform is a customer account's plan, set by its platform
	// account (platform_store.go) from the plans the platform was granted.
	PlanSourcePlatform = "platform"
)

// ErrAccountGone refuses a plan write for an account that does not exist or
// has been deleted.
var ErrAccountGone = errors.New("account deleted")

// planDefaultActor is who a default row names as its writer.
const planDefaultActor = "plans"

// AccountPlanRow is one account's plan assignment.
type AccountPlanRow struct {
	AccountID         int64
	Sqid              string
	Plan              string
	Packs             map[string]int
	Source            string
	Sponsored         *plans.Limits
	Reason            string
	Revision          int64
	PublishedRevision int64
	PublishedCatalog  string
	UpdatedBy         string
	UpdatedAt         time.Time
	// Throttle is the account's plan throttle (plans 4c); nil for none.
	Throttle *plans.Throttle
	// LapseSince is when the account's limits last fell from a paid
	// assignment (plans 4d); zero for no lapse.
	LapseSince time.Time
	// Disabled lists the hosts a lapse turned off, sorted; nil for none.
	Disabled []string
	// OperatorDisabled lists the hosts an operator turned off
	// (opactions_hosts.go), sorted; nil for none. Kept apart from Disabled
	// so nothing that ends a lapse can end a suspension; boxes get both.
	OperatorDisabled []string
	// Kept is what the account keeps from its plan's earlier offer
	// (#1076, plankept.go), merged into its limits by Limits.WithKept;
	// nil for none. Not a sponsorship: it exempts the account from
	// nothing.
	Kept *plans.Limits
}

const accountPlanColumns = `p.account_id, a.sqid, p.plan, p.packs, p.source, p.sponsored, p.reason,
 p.revision, p.published_revision, p.published_catalog, p.updated_by, p.updated_at, p.throttle,
 p.lapse_since, p.disabled, p.kept, p.operator_disabled`

func scanAccountPlan(sc interface{ Scan(...any) error }) (*AccountPlanRow, error) {
	var r AccountPlanRow
	var packs, sponsored, throttle, disabled, kept, operatorDisabled string
	var updated, lapse int64
	if err := sc.Scan(&r.AccountID, &r.Sqid, &r.Plan, &packs, &r.Source, &sponsored, &r.Reason,
		&r.Revision, &r.PublishedRevision, &r.PublishedCatalog, &r.UpdatedBy, &updated, &throttle,
		&lapse, &disabled, &kept, &operatorDisabled); err != nil {
		return nil, err
	}
	if kept != "" {
		r.Kept = &plans.Limits{}
		if err := json.Unmarshal([]byte(kept), r.Kept); err != nil {
			return nil, err
		}
	}
	if lapse != 0 {
		r.LapseSince = time.Unix(lapse, 0)
	}
	if disabled != "" {
		if err := json.Unmarshal([]byte(disabled), &r.Disabled); err != nil {
			return nil, err
		}
	}
	if operatorDisabled != "" {
		if err := json.Unmarshal([]byte(operatorDisabled), &r.OperatorDisabled); err != nil {
			return nil, err
		}
	}
	if throttle != "" {
		r.Throttle = &plans.Throttle{}
		if err := json.Unmarshal([]byte(throttle), r.Throttle); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal([]byte(packs), &r.Packs); err != nil {
		return nil, err
	}
	if sponsored != "" {
		r.Sponsored = &plans.Limits{}
		if err := json.Unmarshal([]byte(sponsored), r.Sponsored); err != nil {
			return nil, err
		}
	}
	r.UpdatedAt = time.Unix(updated, 0)
	return &r, nil
}

// AccountPlan is the account's plan row, or nil when it has none. It is
// AccountPlanContext for callers with no request to follow.
func (s *Store) AccountPlan(accountID int64) (*AccountPlanRow, error) {
	return s.AccountPlanContext(context.Background(), accountID)
}

// AccountPlanContext is AccountPlan under the caller's context: the plan
// banner on every account page reads it.
func (s *Store) AccountPlanContext(ctx context.Context, accountID int64) (*AccountPlanRow, error) {
	r, err := scanAccountPlan(s.db.QueryRowContext(ctx, `SELECT `+accountPlanColumns+`
 FROM account_plans p JOIN accounts a ON a.id = p.account_id WHERE p.account_id = ?`, accountID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// SetAccountPlan writes the account's plan and returns its new revision.
// It drops the account's throttle (plans 4c, Astra finding 3): a bigger
// plan's relief must reach the boxes with its limits, and the grace pass
// sets the throttle again within the hour if the new plan is still
// exceeded.
// It validates nothing: callers check the plan against the catalog first.
func (s *Store) SetAccountPlan(accountID int64, plan string, packs map[string]int, source string,
	sponsored *plans.Limits, reason, by string, now time.Time) (int64, error) {
	args, err := accountPlanUpsertArgs(accountID, plan, packs, source, sponsored, reason, by, now)
	if err != nil {
		return 0, err
	}
	var rev int64
	err = s.db.QueryRow(accountPlanUpsertSQL, args...).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrAccountGone
	}
	return rev, err
}

// accountPlanUpsertSQL is SetAccountPlan's write, shared with billing's
// guarded write (billingSetPlan) so both change a plan row the same way:
// a deleted account writes nothing, and every change bumps the revision
// and drops the throttle. It writes seats 0: the column held a per-member
// plan's paid seats until #1033 and is otherwise unused.
const accountPlanUpsertSQL = `INSERT INTO account_plans
 (account_id, plan, packs, seats, source, sponsored, reason, revision, updated_by, updated_at)
 SELECT ?, ?, ?, ?, ?, ?, ?, 1, ?, ? WHERE EXISTS (SELECT 1 FROM accounts WHERE id = ? AND deleted_at = 0)
 ON CONFLICT(account_id) DO UPDATE SET plan = excluded.plan, packs = excluded.packs, seats = excluded.seats,
  source = excluded.source, sponsored = excluded.sponsored, reason = excluded.reason,
  updated_by = excluded.updated_by, updated_at = excluded.updated_at, revision = revision + 1,
  throttle = ''
 RETURNING revision`

// accountPlanUpsertArgs are accountPlanUpsertSQL's arguments.
func accountPlanUpsertArgs(accountID int64, plan string, packs map[string]int, source string,
	sponsored *plans.Limits, reason, by string, now time.Time) ([]any, error) {
	pj, err := canonicalPacks(packs)
	if err != nil {
		return nil, err
	}
	sj := ""
	if sponsored != nil {
		b, err := json.Marshal(sponsored)
		if err != nil {
			return nil, err
		}
		sj = string(b)
	}
	return []any{accountID, plan, pj, 0, source, sj, reason, by, now.Unix(), accountID}, nil
}

// canonicalPacks is the stored form of a pack map: JSON with sorted keys,
// "{}" for none.
func canonicalPacks(packs map[string]int) (string, error) {
	if packs == nil {
		packs = map[string]int{}
	}
	b, err := json.Marshal(packs) // map keys marshal sorted
	return string(b), err
}

// planBilling is who billing's plan writes name as their writer.
const planBilling = "billing"

// setBillingPlanTx is billing's guarded plan write (plans 6a), inside the
// caller's transaction (Store.SaveBillingSync): it writes only a missing
// row or one whose source is default or billing, and only when the plan,
// canonical packs or source would change, so an unchanged
// subscription never bumps the revision or clears the 4c throttle. An operator or
// sponsored row is never touched (not written, not owned). A deleted
// account is ErrAccountGone. The writer named is always "billing". It
// never commits.
func setBillingPlanTx(tx *sql.Tx, accountID int64, plan string, packs map[string]int, reason string, now time.Time) (written, owned bool, err error) {
	want, err := canonicalPacks(packs)
	if err != nil {
		return false, false, err
	}
	var live int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM accounts WHERE id = ? AND deleted_at = 0`, accountID).Scan(&live); err != nil {
		return false, false, err
	}
	if live == 0 {
		return false, false, ErrAccountGone
	}
	var curPlan, curPacks, curSource string
	err = tx.QueryRow(`SELECT plan, packs, source FROM account_plans WHERE account_id = ?`, accountID).Scan(&curPlan, &curPacks, &curSource)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, false, err
	case curSource != PlanSourceDefault && curSource != PlanSourceBilling:
		return false, false, nil
	default:
		var cur map[string]int
		if err := json.Unmarshal([]byte(curPacks), &cur); err != nil {
			return false, true, err
		}
		have, err := canonicalPacks(cur)
		if err != nil {
			return false, true, err
		}
		if curPlan == plan && have == want && curSource == PlanSourceBilling {
			return false, true, nil
		}
	}
	if err := billingSetPlan(tx, accountID, plan, packs, reason, now); err != nil {
		return false, true, err
	}
	return true, true, nil
}

// billingSetPlan is the one place billing writes a plan row: the same
// statement as Store.SetAccountPlan (accountPlanUpsertSQL), run inside
// setBillingPlanTx's transaction so the ownership guard and the write
// cannot be split by another write. Billing reaches it only through
// Server.applyBillingPlan, Plan 4d's shared plan transition (lapse lock,
// lapse mark, re-converge, publish).
func billingSetPlan(tx *sql.Tx, accountID int64, plan string, packs map[string]int, reason string, now time.Time) error {
	args, err := accountPlanUpsertArgs(accountID, plan, packs, PlanSourceBilling, nil, reason, planBilling, now)
	if err != nil {
		return err
	}
	var rev int64
	err = tx.QueryRow(accountPlanUpsertSQL, args...).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAccountGone
	}
	return err
}

// EnsureDefaultPlans gives every live account without a plan row the
// default plan, and reports how many rows it inserted. The exempt account
// (planExempt) gets none.
func (s *Store) EnsureDefaultPlans(defaultPlan string, now time.Time) (int, error) {
	res, err := s.db.Exec(`INSERT INTO account_plans
 (account_id, plan, packs, source, revision, updated_by, updated_at)
 SELECT id, ?, '{}', ?, 1, ?, ? FROM accounts
 WHERE deleted_at = 0 AND id != ? AND id NOT IN (SELECT account_id FROM account_plans)`,
		defaultPlan, PlanSourceDefault, planDefaultActor, now.Unix(), s.planExemptID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// StartLaunchSponsorship records the launch sponsorship rule
// (plansponsor.go) and applies it to every account already in the
// database, in one transaction: cat's default plan, source sponsored, with
// sponsored, reason and by, for every live account created before cutoff
// with no plan row, the exempt account aside. Insert-only. Each row is
// priced first, at the account's member count, as the operator door
// prices one; an account the catalog cannot price fails the whole
// transaction, and nothing is written, the rule included. In the same
// transaction, right after the rule, it carries the launch rows written
// before the current figures (carryLaunchFiguresTx; the carry invariant,
// SettleLaunchSponsorship). It reports how many rows it wrote and how many
// it carried.
//
// It runs before the console serves, so nothing else writes plans then.
// Of the plan transition (transitionAccountPlan) nothing is owed: an
// account with no row has no lapse to start, no throttle or cap rows to
// reset, and nothing published; the first limits pass publishes the rows
// (revision 1, published 0) and the first grace pass measures them.
func (s *Store) StartLaunchSponsorship(ctx context.Context, cat *plans.Catalog, cutoff time.Time, sponsored plans.Limits, reason, by string, now time.Time) (int, int, error) {
	if cutoff.IsZero() {
		return 0, 0, errors.New("console: launch sponsorship with no cutoff")
	}
	sj, err := json.Marshal(sponsored)
	if err != nil {
		return 0, 0, err
	}
	rule := &launchRule{cutoff: cutoff.Unix(), plan: cat.DefaultPlan, sponsored: string(sj), reason: reason, by: by}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO plan_launch_sponsorship (id, cutoff, plan, sponsored, reason, updated_by, updated_at)
 VALUES (1, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET cutoff = excluded.cutoff, plan = excluded.plan,
 sponsored = excluded.sponsored, reason = excluded.reason, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		rule.cutoff, rule.plan, rule.sponsored, rule.reason, rule.by, now.Unix()); err != nil {
		return 0, 0, err
	}
	carried, err := carryLaunchFiguresTx(ctx, tx, sponsored, reason, by, now)
	if err != nil {
		return 0, 0, err
	}
	type candidate struct{ id, created int64 }
	rows, err := tx.QueryContext(ctx, `SELECT id, created_at FROM accounts
 WHERE deleted_at = 0 AND id NOT IN (SELECT account_id FROM account_plans) ORDER BY id`)
	if err != nil {
		return 0, 0, err
	}
	var all []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.created); err != nil {
			rows.Close()
			return 0, 0, err
		}
		all = append(all, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	n := 0
	for _, c := range all {
		if c.id == s.planExemptID || c.created >= rule.cutoff {
			continue
		}
		if _, err := cat.Effective(cat.DefaultPlan, nil, &sponsored); err != nil {
			return 0, 0, fmt.Errorf("account %d: %w", c.id, err)
		}
		wrote, err := rule.apply(tx, s.planExemptID, c.id, c.created, now)
		if err != nil {
			return 0, 0, fmt.Errorf("account %d: %w", c.id, err)
		}
		if wrote {
			n++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return n, carried, nil
}

// PlansToPublish lists live accounts whose bucket record is behind their
// row (an unpublished revision, or a record from another catalog), in
// account order after afterAccountID, so a caller can page past rows it
// cannot publish.
func (s *Store) PlansToPublish(catalogID string, afterAccountID int64, limit int) ([]AccountPlanRow, error) {
	rows, err := s.db.Query(`SELECT `+accountPlanColumns+`
 FROM account_plans p JOIN accounts a ON a.id = p.account_id
 WHERE a.deleted_at = 0 AND p.account_id > ? AND (p.published_revision < p.revision OR p.published_catalog != ?)
 ORDER BY p.account_id LIMIT ?`, afterAccountID, catalogID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccountPlanRow
	for rows.Next() {
		r, err := scanAccountPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// MarkPlanPublished records that the bucket carries revision under
// catalogID. A revision that is no longer current marks nothing: the newer
// one still needs publishing.
func (s *Store) MarkPlanPublished(accountID, revision int64, catalogID string) error {
	_, err := s.db.Exec(`UPDATE account_plans SET published_revision = ?, published_catalog = ?
 WHERE account_id = ? AND revision = ?`, revision, catalogID, accountID, revision)
	return err
}

// SetAccountThrottle stores the account's throttle (nil clears it) and
// bumps its revision so the publish pass carries it to the boxes. An
// unchanged throttle writes nothing. An account with no plan row yet is
// (false, nil): the default-plan pass gives it one, and the next grace
// pass sets the throttle then.
func (s *Store) SetAccountThrottle(accountID int64, t *plans.Throttle, now time.Time) (bool, error) {
	val := ""
	if t != nil {
		t.Until = t.Until.UTC()
		b, err := json.Marshal(t)
		if err != nil {
			return false, err
		}
		val = string(b)
	}
	res, err := s.db.Exec(`UPDATE account_plans SET throttle = ?, revision = revision + 1, updated_at = ?
 WHERE account_id = ? AND throttle <> ?`, val, now.Unix(), accountID, val)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetAccountKept records what the account keeps from its plan's earlier
// offer (#1076) and bumps the revision so the publish pass carries it. An
// unchanged value writes nothing. An account with no plan row is
// (false, nil).
func (s *Store) SetAccountKept(accountID int64, kept *plans.Limits, now time.Time) (bool, error) {
	val := ""
	if kept != nil {
		b, err := json.Marshal(kept)
		if err != nil {
			return false, err
		}
		val = string(b)
	}
	res, err := s.db.Exec(`UPDATE account_plans SET kept = ?, revision = revision + 1, updated_at = ?
 WHERE account_id = ? AND kept <> ?`, val, now.Unix(), accountID, val)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkLapse records that the account's limits fell from a paid assignment
// at now (plans 4d). Each fall moves it.
func (s *Store) MarkLapse(accountID int64, now time.Time) error {
	_, err := s.db.Exec(markLapseSQL, now.Unix(), accountID)
	return err
}

// markLapseSQL is MarkLapse's statement, shared with billing's
// transaction (SaveBillingSync) so a billing fall marks the lapse the same
// way, in the same commit as the plan write.
const markLapseSQL = `UPDATE account_plans SET lapse_since = ? WHERE account_id = ?`

// ClearLapse ends the account's lapse: nothing is turned off and nothing
// it runs is beyond its limits any more.
func (s *Store) ClearLapse(accountID int64) error {
	_, err := s.db.Exec(`UPDATE account_plans SET lapse_since = 0 WHERE account_id = ? AND lapse_since <> 0`, accountID)
	return err
}

// SetAccountDisabled stores the hosts a lapse turned off (lower case,
// sorted, deduped; none clears it) and bumps the revision so the publish
// pass carries them to the boxes. An unchanged list writes nothing. An
// account with no plan row is (false, nil).
func (s *Store) SetAccountDisabled(accountID int64, hosts []string, now time.Time) (bool, error) {
	val, err := disabledColumn(hosts)
	if err != nil {
		return false, err
	}
	res, err := s.db.Exec(`UPDATE account_plans SET disabled = ?, revision = revision + 1, updated_at = ?
 WHERE account_id = ? AND disabled <> ?`, val, now.Unix(), accountID, val)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetOperatorDisabled is SetAccountDisabled for the hosts an operator
// turned off.
func (s *Store) SetOperatorDisabled(ctx context.Context, accountID int64, hosts []string, now time.Time) (bool, error) {
	val, err := disabledColumn(hosts)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE account_plans SET operator_disabled = ?, revision = revision + 1, updated_at = ?
 WHERE account_id = ? AND operator_disabled <> ?`, val, now.Unix(), accountID, val)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// disabledColumn is hosts as the disabled columns store them.
func disabledColumn(hosts []string) (string, error) {
	set := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			set = append(set, h)
		}
	}
	slices.Sort(set)
	set = slices.Compact(set)
	if len(set) == 0 {
		return "", nil
	}
	b, err := json.Marshal(set)
	return string(b), err
}
