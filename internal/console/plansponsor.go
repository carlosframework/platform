package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
)

// Accounts that already exist when plans go on are sponsored with no
// limits (Paul, 2026-10-31), so no existing user meets a cap or has to
// pay. A catalog opts in with sponsor_accounts_before.
//
// THE INVARIANT: while plans are on with a cutoff, no account created
// before the cutoff is ever visible without a plan row, and the row the
// rule gives it is the sponsored one. (An account that already had a row
// of its own when the rule reached it, an operator's or billing's, keeps
// it.) It is held by one rule, in the store, enforced where accounts are
// inserted (Paul's ruling after Astra R2, stopping rule 2):
//
//   - At start, before the console has a Server (cmd/console serve:
//     before NewServer, any door, worker, pass or listener),
//     SettleLaunchSponsorship records the rule in plan_launch_sponsorship
//     and, in the same transaction, applies it to every account already in
//     the database. It refuses a cutoff after the start.
//   - Every account insert reads the recorded rule inside its own
//     transaction and applies it there (Store.sponsorOnInsertTx): a
//     console mint (CreateAccount), materialization from a bucket manifest
//     (EnsureAccount: NewServer's, `console member`'s, a manifest a CLI
//     mint published late), and the ops backfill. An account and its
//     sponsored row commit together, so no reader sees one without the
//     other.
//   - The rule lives in the database, not in the process, so `console
//     member`, an offline verb that loads no catalog and takes no lock,
//     applies it too.
//   - A start with plans off (no catalog, no cutoff, or a sponsorship that
//     did not settle) clears the rule. Accounts inserted then get no row,
//     and the next start with the cutoff sponsors them, before it serves.
//
// The ops account (planExempt) is never sponsored: it has no plan.

// planSponsorReason is the reason a launch sponsorship's row carries. Its
// writer is planDefaultActor, the system actor default rows name.
const planSponsorReason = "existing account at plan launch"

// sponsorMost is sponsorUnlimited's figure for every count and size.
const sponsorMost = math.MaxInt64 / 4

// sponsorUnlimitedIdle is sponsorUnlimited's idle_seconds.
const sponsorUnlimitedIdle = int(math.MaxInt64 / int64(time.Second))

// sponsorUnlimited is the sponsored limits of an existing account: the
// most generous value each field can take without overflowing anywhere it
// is used.
//
//   - Counts and sizes are math.MaxInt64/4. The grace levels compute
//     limit*4 and 2*limit (levelOf), and the mail pause 2*limit
//     (planMailPauseAt); int is 64-bit on every platform this builds for.
//     Packs and team scaling never touch a sponsored figure (Effective
//     merges it last).
//   - idle_seconds is the most a time.Duration holds in seconds: boxes
//     turn it into one (internal/host planIdleFor), and the idle hook can
//     only shorten a window, so it never does.
//   - history_days is the most a time.Duration holds in days. Nothing reads
//     it yet; that is the bound any reader would meet.
//   - min_schedule_seconds is 1, the smallest set value (0 is unset), and
//     the merge keeps the shorter interval.
//   - The rate ceilings are ratelimit.MaxValue, the most an instance owner
//     may set any rate field to, so the ceiling never clamps a setting. A
//     plan with no rate ceiling keeps none (generousRate).
//   - memory_tier is "default" and every switch is on.
//
// The mail pause still never goes above the catalog's email ceiling
// (Paul, 2026-10-31). The daemon and always-on refusals on shared boxes do
// not apply to a sponsored account (planSponsored).
func sponsorUnlimited() plans.Limits {
	return plans.Limits{
		RunningThings:       sponsorMost,
		SidecarsPerApp:      sponsorMost,
		IdleSeconds:         sponsorUnlimitedIdle,
		MemoryTier:          plans.MemoryDefault,
		AwakeHoursMonth:     sponsorMost,
		DiskBytes:           sponsorMost,
		StorageBytes:        sponsorMost,
		StorageSelfServe:    true,
		EmailPerDay:         sponsorMost,
		BandwidthBytesMonth: sponsorMost,
		PDFRendersMonth:     sponsorMost,
		MediaMinutesMonth:   sponsorMost,
		CustomDomains:       true,
		Fleets:              true,
		MinScheduleSeconds:  1,
		HistoryDays:         int(math.MaxInt64 / int64(24*time.Hour)),
		RateClientShare:     ratelimit.MaxValue,
		RatePerSecond:       ratelimit.MaxValue,
		RateBurst:           ratelimit.MaxValue,
	}
}

// SettleLaunchSponsorship records cat's launch sponsorship rule on st and
// applies it to every account already there, in one transaction
// (Store.StartLaunchSponsorship). It must finish before the console
// serves. It reports how many accounts it sponsored. With no catalog, or a
// catalog without sponsor_accounts_before, it clears the rule and
// sponsors nothing. A cutoff after now is refused. On any error the rule
// is cleared and the caller must run with no catalog: plans off, and the
// next start retries.
//
// An error that wraps ErrLaunchRuleNotCleared means the clearing itself
// failed, so an old rule may still be recorded and would go on sponsoring
// every account inserted. The console must not start then (Astra R3).
//
// THE CARRY INVARIANT (Task 6 fix round 2, enforced here and only here):
// before plans serve, every launch-sponsored account has the current
// unlimited figures. With a catalog, launch sponsorships written before
// the PDF service or media conversion are carried forward
// (carryLaunchFiguresTx) in the same transaction that records or clears
// the rule (Store.StartLaunchSponsorship, Store.clearLaunchRuleCarrying),
// and that transaction's first statement is the rule write, so it holds
// SQLite's write lock throughout. An account insert (CreateAccount,
// EnsureAccount: NewServer's or `console member`'s MaterializeAccounts)
// reads the rule inside its own transaction, so it either commits before
// this one, and its row is carried here, or after, and it reads the new
// rule or none. No insert can see the old rule once any row is carried,
// and no row is left uncarried once the new rule is visible.
//
// It is SettleLaunchSponsorshipContext for a caller with no context to
// follow: the console's start, which runs it before it serves.
func SettleLaunchSponsorship(st *Store, cat *plans.Catalog, now time.Time) (int, error) {
	return SettleLaunchSponsorshipContext(context.Background(), st, cat, now)
}

// SettleLaunchSponsorshipContext is SettleLaunchSponsorship whose carry
// transaction runs under ctx.
func SettleLaunchSponsorshipContext(ctx context.Context, st *Store, cat *plans.Catalog, now time.Time) (int, error) {
	if cat == nil {
		return 0, clearLaunchRule(st)
	}
	n, carried, err := settleLaunchRule(ctx, st, cat, now)
	if err != nil {
		return 0, err
	}
	if carried > 0 {
		log.Printf("console: plans: %d launch sponsorships now include PDFs and media minutes", carried)
	}
	if launchSettledHook != nil {
		launchSettledHook()
	}
	return n, nil
}

// launchSettledHook, when set (tests only), runs once the carried rows
// are committed: the point where, were the carry and the rule write ever
// two transactions, an account insert could read the old rule.
var launchSettledHook func()

// settleLaunchRule is SettleLaunchSponsorship with a catalog: the rule
// recorded or cleared, and the launch rows carried, in one transaction.
func settleLaunchRule(ctx context.Context, st *Store, cat *plans.Catalog, now time.Time) (int, int, error) {
	launch := sponsorUnlimited()
	if cat.SponsorCutoff().IsZero() {
		carried, err := st.clearLaunchRuleCarrying(ctx, launch, planSponsorReason, planDefaultActor, now)
		if err != nil {
			return 0, 0, errors.Join(fmt.Errorf("carrying the launch sponsorships forward: %w", err), clearLaunchRule(st))
		}
		return 0, carried, nil
	}
	cutoff := cat.SponsorCutoff()
	if cutoff.After(now) {
		return 0, 0, errors.Join(fmt.Errorf("sponsor_accounts_before %s is after the console's start (%s): set it to when plans go on, not later",
			cutoff.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339)), clearLaunchRule(st))
	}
	n, carried, err := st.StartLaunchSponsorship(ctx, cat, cutoff, launch, planSponsorReason, planDefaultActor, now)
	if err != nil {
		return 0, 0, errors.Join(fmt.Errorf("writing the sponsored plans: %w", err), clearLaunchRule(st))
	}
	return n, carried, nil
}

// clearLaunchRuleCarrying removes the recorded rule (plans on without a
// cutoff) and carries the launch rows that still sponsor their accounts,
// in one transaction (the carry invariant, SettleLaunchSponsorship).
func (s *Store) clearLaunchRuleCarrying(ctx context.Context, launch plans.Limits, reason, by string, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM plan_launch_sponsorship`); err != nil {
		return 0, err
	}
	n, err := carryLaunchFiguresTx(ctx, tx, launch, reason, by, now)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// launchCarried are the launch figures added after launch sponsorships
// were first written (2026-11-02): pdf_renders_month (the PDF service,
// 2026-11-03) and media_minutes_month (media conversion). A launch row
// lacking one gets its plan's figure (Free's 100 PDFs, 30 media minutes)
// while every other figure is unlimited.
var launchCarried = []struct {
	key string                                     // the field's JSON name
	set func(l *plans.Limits, launch plans.Limits) // copies launch's figure into l
}{
	{"pdf_renders_month", func(l *plans.Limits, launch plans.Limits) { l.PDFRendersMonth = launch.PDFRendersMonth }},
	{"media_minutes_month", func(l *plans.Limits, launch plans.Limits) { l.MediaMinutesMonth = launch.MediaMinutesMonth }},
}

// carryLaunchFiguresTx gives every launch sponsorship that lacks one of
// launchCarried the figure launch now carries (Task 6 fix rounds 1 and 2),
// inside tx, which also writes the rule (the carry invariant,
// SettleLaunchSponsorship). Idempotent, so every start runs it.
//
// A launch row is what launchRule.apply writes and nothing else does:
// source sponsored, the rule's reason and writer (planSponsorReason,
// planDefaultActor; the plan door records the operator's address, billing
// its own source).
// It is carried only when its sponsored limits lack a launchCarried field
// and every field they do have holds launch's value: a row written by an
// earlier launch figure set may lack later fields, but a field that
// differs is a deliberate change, and that row is left alone. Only the
// missing launchCarried fields are added; a carried row's revision is
// bumped so the publish pass sends its limits record again; nothing else
// in it changes.
func carryLaunchFiguresTx(ctx context.Context, tx *sql.Tx, launch plans.Limits, reason, by string, now time.Time) (int, error) {
	lj, err := json.Marshal(launch)
	if err != nil {
		return 0, err
	}
	want, err := jsonFields(string(lj))
	if err != nil {
		return 0, err
	}
	for _, c := range launchCarried {
		if _, ok := want[c.key]; !ok {
			return 0, fmt.Errorf("console: the launch figures have no %s to carry", c.key)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT account_id, sponsored FROM account_plans
 WHERE source = ? AND reason = ? AND updated_by = ? ORDER BY account_id`, PlanSourceSponsored, reason, by)
	if err != nil {
		return 0, err
	}
	type launchRow struct {
		id        int64
		sponsored string
	}
	var found []launchRow
	for rows.Next() {
		var r launchRow
		if err := rows.Scan(&r.id, &r.sponsored); err != nil {
			rows.Close()
			return 0, err
		}
		found = append(found, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, r := range found {
		have, err := jsonFields(r.sponsored)
		if err != nil || len(have) == 0 {
			continue // not launch's shape: leave it
		}
		missing := false
		for _, c := range launchCarried {
			_, ok := have[c.key]
			missing = missing || !ok
		}
		if !missing {
			continue // carried already, or set on purpose
		}
		same := true
		for k, v := range have {
			if w, ok := want[k]; !ok || !reflect.DeepEqual(v, w) {
				same = false
				break
			}
		}
		if !same {
			continue
		}
		// The row's own figures as plans.Limits, the missing ones set
		// from launch, so the stored form is the one accountPlanUpsertArgs
		// writes. (have only compares: marshalling it would hand the JSON
		// guard a decoded map it cannot follow, gate_shadow_guard_test.go.)
		var l plans.Limits
		if err := json.Unmarshal([]byte(r.sponsored), &l); err != nil {
			continue
		}
		for _, c := range launchCarried {
			if _, ok := have[c.key]; !ok {
				c.set(&l, launch)
			}
		}
		nj, err := json.Marshal(l)
		if err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `UPDATE account_plans SET sponsored = ?, revision = revision + 1, updated_at = ?
 WHERE account_id = ? AND sponsored = ?`, string(nj), now.Unix(), r.id, r.sponsored)
		if err != nil {
			return 0, err
		}
		if k, err := res.RowsAffected(); err != nil {
			return 0, err
		} else if k > 0 {
			n++
		}
	}
	return n, nil
}

// jsonFields is a JSON object's fields, numbers kept exact (json.Number),
// so two figures compare equal only when they are the same digits.
func jsonFields(s string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// ErrLaunchRuleNotCleared marks a SettleLaunchSponsorship error in which
// the recorded rule could not be removed.
var ErrLaunchRuleNotCleared = errors.New("the recorded launch sponsorship rule could not be removed")

// clearLaunchRule is ClearLaunchSponsorship, its failure marked
// ErrLaunchRuleNotCleared.
func clearLaunchRule(st *Store) error {
	if err := st.ClearLaunchSponsorship(); err != nil {
		return fmt.Errorf("%w: %w", ErrLaunchRuleNotCleared, err)
	}
	return nil
}

// launchRule is the recorded launch sponsorship rule.
type launchRule struct {
	cutoff    int64 // unix seconds; accounts created before it are sponsored
	plan      string
	sponsored string // the sponsored limits, JSON
	reason    string
	by        string
}

// launchRuleOn reads the recorded rule, nil when there is none.
func launchRuleOn(q sqlQueryRower) (*launchRule, error) {
	var r launchRule
	err := q.QueryRow(`SELECT cutoff, plan, sponsored, reason, updated_by FROM plan_launch_sponsorship WHERE id = 1`).
		Scan(&r.cutoff, &r.plan, &r.sponsored, &r.reason, &r.by)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// apply is the rule for one account, inside tx: an account other than
// exemptID created before the cutoff gets the sponsored row, unless it
// already has a row. It reports whether it wrote one.
func (r *launchRule) apply(tx *sql.Tx, exemptID, accountID, created int64, now time.Time) (bool, error) {
	if accountID == exemptID || created >= r.cutoff {
		return false, nil
	}
	res, err := tx.Exec(`INSERT INTO account_plans
 (account_id, plan, packs, seats, source, sponsored, reason, revision, updated_by, updated_at)
 VALUES (?, ?, '{}', 0, ?, ?, ?, 1, ?, ?) ON CONFLICT(account_id) DO NOTHING`,
		accountID, r.plan, PlanSourceSponsored, r.sponsored, r.reason, r.by, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// sponsorOnInsertTx applies the recorded rule to an account inserted in tx
// at created. Every account insert calls it before it commits. The row is
// not priced here: an account being inserted has at most its first owner,
// and only a team plan's member count can make a sponsored assignment
// unpriceable.
func (s *Store) sponsorOnInsertTx(tx *sql.Tx, accountID int64, created time.Time) error {
	r, err := launchRuleOn(tx)
	if err != nil || r == nil {
		return err
	}
	_, err = r.apply(tx, s.planExemptID, accountID, created.Unix(), time.Now())
	return err
}

// ClearLaunchSponsorship removes the recorded rule: plans are off, or run
// without a cutoff.
func (s *Store) ClearLaunchSponsorship() error {
	_, err := s.db.Exec(`DELETE FROM plan_launch_sponsorship`)
	return err
}

// planSponsored reports whether acct's plan row is sponsored (an operator's
// sponsorship or the launch's). The daemon and always-on refusals on
// shared boxes (plans 3b) do not apply to it (Paul, 2026-10-31).
func (s *Server) planSponsored(acct *Account) (bool, error) {
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil {
		return false, err
	}
	return row != nil && planRowSponsored(row), nil
}
