package console

// Platform inference: the console's signer (plan 4 Task 4, spec §6.3, §7).
//
// The console tables are the only authority. inferenceProjectTx builds the
// signed object from them alone, inside a transaction, and nothing it can
// reach reads the bucket. publishInference signs that projection with the
// deployment's unscoped release key and writes control/inference/
// authority.json with an ETag compare-and-swap, every signing and every
// write bound to a policy writer holding (policyAttempt). The bucket's
// object is read only for its ETag and its verified revision: the CAS and
// the behind gate.
//
// The publication obligation (stopping rule 2) is one durable counter,
// inference_publish.publish_due, owed while above 0:
//
//   - raised only by inferenceOweTx, in the transaction of the fact that
//     owes: inferenceDueTx's detection (a projection hash other than
//     published_hash, or a published_at 15 minutes old), a row moved to
//     publish, recover, and force;
//   - lowered only by a fenced Put's success transaction, by the value the
//     attempt saw when it recorded, so a raise after the attempt read the
//     tables survives it (inferencePublished);
//   - read by the tick, whose decision is due > 0. A failed lease, Get, Sign
//     or Put, a lost CAS, behind and a crash all leave it standing.
//
// TestInferenceObligationWriters pins those two writers.
//
// One worker, StartInferencePublisher, ticks every minute. Each tick is one
// state machine step (inferencePublisherPass): Off, Quiet, Too large, Due,
// Refused, Held, Published, Lost, Behind or Failed, every trigger a
// database fact, so a failed step leaves it standing for the next tick.

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// inferenceResignEvery: an object unchanged this long is signed again,
	// well inside its hour (spec §7 "When it is written").
	inferenceResignEvery = 15 * time.Minute
	// inferenceLifetime is ExpiresAt - SignedAt (§16 Q9), authority.Lifetime.
	inferenceLifetime = time.Hour
	// inferencePublishAttempts bounds the CAS retries of one publication.
	inferencePublishAttempts = 3
	// inferenceTickEvery is the publisher's tick.
	inferenceTickEvery = time.Minute
	// inferenceCreditWindow is how far back the signed credits reach (§8.8).
	inferenceCreditWindow = 90 * 24 * time.Hour
	// inferenceResumeRetry is how long a row whose resume failed waits
	// before a tick selects it again (Task 5, R2 P1-2).
	inferenceResumeRetry = 5 * time.Minute
)

// The approved strings this file carries
// (docs/superpowers/notes/inference-console-copy.md), pinned by
// approved_inference_copy_test.go.
const (
	// b.no_gateway, b.no_box, b.no_signing_key, b.no_bucket:
	// inferenceConfigured's refusals.
	inferenceNoGatewayText    = "this deployment runs no inference gateway (CONSOLE_INFERENCE_URL is not set); ask the operator to set one up"
	inferenceNoBoxText        = "no gateway box is set (CONSOLE_INFERENCE_BOX), so the console publishes nothing; ask the operator to set it"
	inferenceNoSigningKeyText = "this console has no signing key (CARLOS_RELEASE_KEY), so it cannot publish inference keys; ask the operator"
	inferenceNoBucketText     = "no deployment bucket on this host; this console cannot serve inference"
	// b.unsignable: Sign refused the content; %s is unsignable_reason.
	inferenceUnsignableText = "the authority object cannot be signed: %s; the console tries again when a setting changes"
	// d.behind: the publisher's failed run while behind (spec §12).
	inferenceBehindText = "console behind the bucket: run carlos inference authority recover"
	// e.job_label: jobLabels["StartInferencePublisher"].
	inferenceJobLabel = "Inference publishing"
	// log.off_claim and log.off: the publisher's Off line at start.
	inferenceOffClaimLog = "inference publisher: off on a host-claim console"
	inferenceOffLog      = "inference publisher: off: %s"
	// log.unverifiable: the bucket's object does not verify; it counts as
	// revision 0 and is overwritten.
	inferenceUnverifiableLog = "inference publisher: the list in the bucket does not verify (%s); overwriting it at revision %d"
)

// InferenceBadURLLog and InferenceBadBoxLog are log.bad_url and
// log.bad_box: cmd/console's applyInferenceConfig logs them at start for a
// value it leaves unset.
const (
	InferenceBadURLLog = "CONSOLE_INFERENCE_URL %q is not an https origin with no path; inference stays off"
	InferenceBadBoxLog = "CONSOLE_INFERENCE_BOX %q is not a valid box label; inference stays off"
)

var (
	// inferenceConfigured's refusals. Each Error() is the approved text, so
	// a door (Task 5) answers it as it is and the Off line names it.
	errInferenceHostClaim    = errors.New("off on a host-claim console")
	errInferenceNoGateway    = errors.New(inferenceNoGatewayText)
	errInferenceNoBox        = errors.New(inferenceNoBoxText)
	errInferenceNoSigningKey = errors.New(inferenceNoSigningKeyText)
	errInferenceNoBucket     = errors.New(inferenceNoBucketText)
	// errInferenceNoLeaser: a bucket deployment with no writer leaser,
	// which policyWriter refuses with this same approved text.
	errInferenceNoLeaser = errors.New(policyLeaseMissingMsg)

	// errInferenceLeaseLost is an attempt cut off by its holding, or refused
	// by policyAttempt: never "published", whatever the store answered.
	errInferenceLeaseLost = errors.New("console: inference: the publishing holding ended during the publication")
	// errInferenceTooLarge is Sign refusing the content (authority.ErrInvalid;
	// a wire over MaxWireBytes, or a shape rule, preflight F5). The error
	// returned carries the b.unsignable text (inferenceUnsignable).
	errInferenceTooLarge = errors.New("console: inference: the authority object cannot be signed")
)

// inferenceCopyError is an error whose text is approved copy, wrapping the
// sentinels a caller tests with errors.Is.
type inferenceCopyError struct {
	text string
	errs []error
}

func (e *inferenceCopyError) Error() string   { return e.text }
func (e *inferenceCopyError) Unwrap() []error { return e.errs }

// inferenceBehindRun is the run's error while behind: d.behind, and
// errors.Is errInferenceBehind.
var inferenceBehindRun error = &inferenceCopyError{text: inferenceBehindText, errs: []error{errInferenceBehind}}

// inferenceUnsignable is the too-large error: b.unsignable naming reason,
// errors.Is errInferenceTooLarge and, when cause is set, Sign's error.
func inferenceUnsignable(reason string, cause error) error {
	errs := []error{errInferenceTooLarge}
	if cause != nil {
		errs = append(errs, cause)
	}
	return &inferenceCopyError{text: fmt.Sprintf(inferenceUnsignableText, reason), errs: errs}
}

// inferenceRuntime is the Server's publisher state, embedded so its fields
// read as the Server's own. The zero value is ready.
type inferenceRuntime struct {
	// inferencePublishMu serializes this process's publications; waiting
	// for it ends with the caller's ctx (a door's budget, Task 6 r1-1).
	inferencePublishMu ctxMutex
	// inferenceNow is the publisher's clock, a test seam (nil: time.Now).
	inferenceNow func() time.Time
	// inferenceProc is this process's name in inference_publish.holding,
	// drawn once, on first use, as relayHolder is (inferenceHolder).
	inferenceProc     string
	inferenceProcOnce sync.Once
	// inferenceTick wakes the worker for one tick (tests; nil in production).
	inferenceTick chan time.Time
	// inferenceTicker, when set, replaces the worker's one-minute ticker: its
	// channel and stop (a test seam; a nil channel never fires, so a test
	// drives every run through inferenceTick).
	inferenceTicker func() (<-chan time.Time, func())
	// inferenceAfterDetect, when set, runs after a tick's detection
	// transaction commits (the obligation simulation's seam).
	inferenceAfterDetect func()
	// inferenceAfterRecoverWrite, when set, runs right after recover's
	// write transaction commits (Task 7: the obligation simulation records
	// recover's explicit obligation there; a test cuts recover off there).
	inferenceAfterRecoverWrite func()
	// inferenceRecoverLocked, when set, runs once recover holds its locks,
	// before its write transaction (Task 7 r1: a test enables a row in an
	// account recover did not lock, there).
	inferenceRecoverLocked func()
	// inferenceLogMu guards inferenceLoggedHash: the unsignable content the
	// publisher last logged, so the Too large line is logged once per hash.
	inferenceLogMu      sync.Mutex
	inferenceLoggedHash string
	// inferenceAppLocks is inferenceAppLock's table, keyed by app lifetime.
	inferenceAppLocks sync.Map
	// inferenceDriftMu guards inferenceDriftGens: per lifetime, the change
	// generation of the app's scope the drift tick last compared at
	// (inferenceDriftTick). In memory only: a restart compares each enabled
	// app once more.
	// inferenceDriftAfter is the account and app (sqid, NUL, app) of the
	// row the last pass attempted: the next pass starts after it, so a read
	// that always outlasts the pass cannot starve the rows behind it.
	inferenceDriftMu    sync.Mutex
	inferenceDriftGens  map[string]uint64
	inferenceDriftAfter string
	// inferenceRowBudget and inferenceBundleBudget shrink a resumed row's
	// bound and a bundle operation's deadline (tests; 0 is the default:
	// inferenceResumeBudget, inferenceBundleBudget).
	inferenceRowBudget, inferenceBundleBudget time.Duration
	// inferenceDoorBudget and inferenceHeartbeatBudget shrink an operator
	// door's post-commit publication and the credit wait's heartbeat read
	// (tests; 0 is the default: doorKeyPublishBudget,
	// inferenceHeartbeatReadBudget).
	inferenceDoorBudget, inferenceHeartbeatBudget time.Duration
	// inferenceDriftReadBudget and inferenceDriftPassBudget shrink one drift
	// comparison's deadline and a quiet tick's whole drift pass (tests; 0 is
	// the default: inferenceDriftReadWait, inferenceDriftPassWait).
	inferenceDriftReadBudget, inferenceDriftPassBudget time.Duration
}

// inferencePublishResult is a publication's outcome: Wrote is a fenced Put
// that succeeded, at Revision.
type inferencePublishResult struct {
	Revision uint64
	Wrote    bool
}

// inferenceHolder is this process's name in inference_publish.holding:
// random, so two consoles on one box during a deploy overlap differ.
func (s *Server) inferenceHolder() string {
	s.inferenceProcOnce.Do(func() {
		if s.inferenceProc == "" {
			s.inferenceProc = relayHolderID()
		}
	})
	return s.inferenceProc
}

func (s *Server) inferenceTime() time.Time {
	if s.inferenceNow != nil {
		return s.inferenceNow().UTC()
	}
	return time.Now().UTC()
}

// inferenceConfigured is whether this console publishes inference at all:
// not a host-claim console (R16), a deployment bucket, the 64-byte signing
// key, CONSOLE_INFERENCE_URL, a valid CONSOLE_INFERENCE_BOX, and the writer
// leaser where the bucket is named. The first missing one is the answer.
func (s *Server) inferenceConfigured() error {
	switch {
	case s.cfg.HostClaim:
		return errInferenceHostClaim
	case s.cfg.Releases == nil:
		return errInferenceNoBucket
	case len(s.cfg.Key) != ed25519.PrivateKeySize:
		return errInferenceNoSigningKey
	case s.cfg.InferenceURL == "":
		return errInferenceNoGateway
	case !authority.ValidBoxLabel(s.cfg.InferenceBox):
		return errInferenceNoBox
	case s.cfg.Bucket != "" && s.cfg.PolicyLease == nil:
		return errInferenceNoLeaser
	}
	return nil
}

// inferencePublisherOff reports that StartInferencePublisher returned at
// start, so no tick finishes a row or retries a removal: inferenceConfigured
// refuses (no gateway, no box, no signing key). Host claims and a missing
// bucket refuse every door before this matters.
func (s *Server) inferencePublisherOff() bool {
	return s.inferenceConfigured() != nil
}

// inferenceProjectTx builds the object from tables only; no Releases call
// is reachable from it (it takes no store and is no Server method). Apps
// are the decision 12 join: an enabled row whose lifetime, account and name
// match a live apps row in a live account. Revision is the publisher's.
func inferenceProjectTx(ctx context.Context, tx *sql.Tx, now time.Time, box string) (authority.Object, error) {
	now = now.UTC()
	o := authority.Object{V: 1, SignedAt: now, ExpiresAt: now.Add(inferenceLifetime), GatewayBox: box,
		Apps: []authority.App{}, Aliases: map[string]inference.Alias{},
		Prices:   authority.Prices{ByAlias: map[string]authority.AliasPrices{}},
		Accounts: map[string]authority.AccountState{}, Credits: []authority.Credit{}}
	var err error
	if o.Apps, err = inferenceProjectApps(ctx, tx); err != nil {
		return authority.Object{}, err
	}
	if err := inferenceProjectAliases(ctx, tx, &o); err != nil {
		return authority.Object{}, err
	}
	if err := inferenceProjectMoney(ctx, tx, now, &o); err != nil {
		return authority.Object{}, err
	}
	return o, nil
}

// inferenceProjectApps is the object's apps: the live join, in (sqid, app)
// order. A trashed app, a tombstoned account, a purged or orphaned row, a
// same-name app with a new lifetime and a row that kept an old name after a
// rename are each left out by one predicate.
func inferenceProjectApps(ctx context.Context, tx *sql.Tx) ([]authority.App, error) {
	rows, err := tx.QueryContext(ctx, `SELECT acc.sqid, ia.app, ia.incarnation, ia.credentials FROM inference_apps ia
JOIN apps a ON a.lifetime = ia.lifetime AND a.account_id = ia.account_id
            AND a.app = ia.app AND a.deleted_at = 0
JOIN accounts acc ON acc.id = a.account_id AND acc.deleted_at = 0
WHERE ia.enabled = 1 ORDER BY acc.sqid, ia.app`)
	if err != nil {
		return nil, fmt.Errorf("inference projection: apps: %w", err)
	}
	defer rows.Close()
	out := []authority.App{}
	for rows.Next() {
		var a authority.App
		var raw string
		if err := rows.Scan(&a.Account, &a.App, &a.Incarnation, &raw); err != nil {
			return nil, fmt.Errorf("inference projection: apps: %w", err)
		}
		var creds []inferenceCredential
		if err := json.Unmarshal([]byte(raw), &creds); err != nil {
			return nil, fmt.Errorf("inference projection: %s/%s credentials: %w", a.Account, a.App, err)
		}
		a.Credentials = make([]authority.Credential, 0, len(creds))
		for _, c := range creds {
			a.Credentials = append(a.Credentials, authority.Credential{Generation: c.Generation, Hash: c.Hash})
		}
		a.Regions = []string{}
		out = append(out, a)
	}
	return out, rows.Err()
}

// inferenceProjectAliases fills the aliases and the price table. The price
// version is the highest row version as digits, "" with no rows, and each
// sell price carries no version of its own (preflight F4).
func inferenceProjectAliases(ctx context.Context, tx *sql.Tx, o *authority.Object) error {
	rows, err := tx.QueryContext(ctx, `SELECT name, vendor, model, input_cap, max_tokens_default, max_tokens_cap,
  reasoning, reasoning_efforts, reasoning_in_cap FROM inference_aliases ORDER BY name`)
	if err != nil {
		return fmt.Errorf("inference projection: aliases: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a inference.Alias
		var reasoning, inCap int64
		var efforts string
		if err := rows.Scan(&a.Name, &a.Vendor, &a.Model, &a.InputCap, &a.MaxTokensDefault, &a.MaxTokensCap,
			&reasoning, &efforts, &inCap); err != nil {
			return fmt.Errorf("inference projection: aliases: %w", err)
		}
		if err := json.Unmarshal([]byte(efforts), &a.ReasoningEfforts); err != nil {
			return fmt.Errorf("inference projection: alias %s efforts: %w", a.Name, err)
		}
		if len(a.ReasoningEfforts) == 0 {
			a.ReasoningEfforts = nil
		}
		a.Reasoning, a.ReasoningInCap = reasoning != 0, inCap != 0
		o.Aliases[a.Name] = a
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	prices, err := tx.QueryContext(ctx, `SELECT alias, currency, input, cached_input, output, version
FROM inference_prices ORDER BY alias, currency`)
	if err != nil {
		return fmt.Errorf("inference projection: prices: %w", err)
	}
	defer prices.Close()
	var top int64
	priced := false
	for prices.Next() {
		var alias, currency string
		var in, cached, outp, version int64
		if err := prices.Scan(&alias, &currency, &in, &cached, &outp, &version); err != nil {
			return fmt.Errorf("inference projection: prices: %w", err)
		}
		if !priced || version > top {
			top, priced = version, true
		}
		ap, ok := o.Prices.ByAlias[alias]
		if !ok {
			ap = authority.AliasPrices{Sell: map[string]inference.Price{}}
		}
		if currency == inferenceVendorCurrency {
			ap.VendorUSD = inference.VendorPrice{Input: inference.Micro(in), CachedInput: inference.Micro(cached), Output: inference.Micro(outp)}
		} else {
			ap.Sell[currency] = inference.Price{Input: inference.Micro(in), CachedInput: inference.Micro(cached), Output: inference.Micro(outp)}
		}
		o.Prices.ByAlias[alias] = ap
	}
	if err := prices.Err(); err != nil {
		return err
	}
	if priced {
		o.Prices.Version = strconv.FormatInt(top, 10)
	}
	return nil
}

// inferenceProjectMoney fills accounts (every inference_accounts row) and
// the credits created in the last 90 days, by (created_at, id).
func inferenceProjectMoney(ctx context.Context, tx *sql.Tx, now time.Time, o *authority.Object) error {
	rows, err := tx.QueryContext(ctx, `SELECT account_sqid, currency FROM inference_accounts ORDER BY account_sqid`)
	if err != nil {
		return fmt.Errorf("inference projection: accounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sqid, currency string
		if err := rows.Scan(&sqid, &currency); err != nil {
			return fmt.Errorf("inference projection: accounts: %w", err)
		}
		o.Accounts[sqid] = authority.AccountState{Currency: currency}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	credits, err := tx.QueryContext(ctx, `SELECT id, account_sqid, currency, amount, created_at FROM inference_credits
WHERE created_at >= ? ORDER BY created_at, id`, inferenceCreditStamp(now.Add(-inferenceCreditWindow)))
	if err != nil {
		return fmt.Errorf("inference projection: credits: %w", err)
	}
	defer credits.Close()
	for credits.Next() {
		var c authority.Credit
		var amount, at int64
		if err := credits.Scan(&c.ID, &c.Account, &c.Currency, &amount, &at); err != nil {
			return fmt.Errorf("inference projection: credits: %w", err)
		}
		c.Amount, c.At = inference.Micro(amount), inferenceCreditAt(at)
		o.Credits = append(o.Credits, c)
	}
	return credits.Err()
}

// inferenceContentHash is the hex sha256 of o's JSON with Revision,
// SignedAt and ExpiresAt zeroed: what the object says, not when.
func inferenceContentHash(o authority.Object) string {
	o.Revision, o.SignedAt, o.ExpiresAt = 0, time.Time{}, time.Time{}
	b, err := json.Marshal(o)
	if err != nil {
		// Unreachable for this type; never "" (an unpublished hash).
		return "unhashable: " + err.Error()
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// inferenceOweTx raises the obligation: publish_due = publish_due + 1. Its
// only raiser. reason names the fact that owes, for the error.
func inferenceOweTx(ctx context.Context, tx *sql.Tx, reason string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE inference_publish SET publish_due = publish_due + 1 WHERE id = 1`); err != nil {
		return fmt.Errorf("inference: owe a publication (%s): %w", reason, err)
	}
	return nil
}

// inferenceDetection is what a detection transaction found: the state row
// as of its end, the projection and its hash, and publish_due.
type inferenceDetection struct {
	st   inferencePublishState
	obj  authority.Object
	hash string
	due  int64
}

// inferenceDetectTx is inferenceDueTx with what it read.
func inferenceDetectTx(ctx context.Context, tx *sql.Tx, now time.Time, box string) (inferenceDetection, error) {
	st, err := inferencePublishStateTx(ctx, tx)
	if err != nil {
		return inferenceDetection{}, err
	}
	o, err := inferenceProjectTx(ctx, tx, now, box)
	if err != nil {
		return inferenceDetection{}, err
	}
	d := inferenceDetection{st: st, obj: o, hash: inferenceContentHash(o)}
	changed := d.hash != st.PublishedHash
	stale := now.Unix()-st.PublishedAt >= int64(inferenceResignEvery/time.Second)
	// Already owed is owed: a raise then changes no decision, and the
	// success that lowers it subtracts only what its attempt saw.
	if st.PublishDue <= 0 && (changed || stale) {
		reason := "content changed"
		if !changed {
			reason = "re-sign due"
		}
		if err := inferenceOweTx(ctx, tx, reason); err != nil {
			return inferenceDetection{}, err
		}
		d.st.PublishDue++
	}
	d.due = d.st.PublishDue
	return d, nil
}

// inferenceDueTx is the tick's and the record transaction's check: it
// raises the obligation when it is not already owed and the projection hash
// differs from published_hash or published_at is 15 minutes old, and
// returns publish_due. It writes only when it raises.
func inferenceDueTx(ctx context.Context, tx *sql.Tx, now time.Time, box string) (int64, error) {
	d, err := inferenceDetectTx(ctx, tx, now, box)
	return d.due, err
}

// inferencePending is a row awaiting publication, as the record
// transaction saw it (R3 P1-1): a successful Put marks it done only if it
// is still that operation in that phase.
type inferencePending struct {
	lifetime string
	op       int64
}

// inferenceRecorded is one attempt's record: what it signs, at which
// revision, the obligation it saw and the rows it completes.
type inferenceRecorded struct {
	obj     authority.Object
	hash    string
	rev     uint64
	seen    int64
	pending []inferencePending
}

// publishInference publishes what the tables owe, bound to hold (R17). It
// never calls policyWriter. force raises the obligation first (recover).
//
//  1. Under policyAttempt, Get authority.Key: absent is a create at bucket
//     revision 0; an object that does not open counts as 0 and is
//     overwritten.
//  2. One write transaction: a bucket ahead sets behind and signs nothing;
//     behind signs nothing; nothing owed returns; content Sign refused
//     before returns Too large; else the revision, content hash and holding
//     are recorded, with publish_due and the rows awaiting publication.
//  3. Under policyAttempt, Sign. ErrInvalid records the content unsignable.
//  4. Under policyAttempt, Put against the ETag. A Put that outlived its
//     holding is errInferenceLeaseLost. A lost CAS starts again at step 1,
//     rebuilt from the tables. Success lowers the obligation by what the
//     record saw and marks those rows done.
//
// Before step 1 one transaction reads what is owed (preflight F16), so a
// tick or door with nothing owed reads no bucket object.
func (s *Server) publishInference(ctx context.Context, hold policyHolding, force bool) (inferencePublishResult, error) {
	if err := s.inferenceConfigured(); err != nil {
		return inferencePublishResult{}, err
	}
	if err := s.inferencePublishMu.Lock(ctx); err != nil {
		return inferencePublishResult{}, fmt.Errorf("console: inference: waiting for the publication in progress: %w", err)
	}
	defer s.inferencePublishMu.Unlock()
	owed, err := s.inferenceOwed(ctx, force)
	if err != nil || !owed {
		return inferencePublishResult{}, err
	}
	pub, _ := s.cfg.Key.Public().(ed25519.PublicKey)
	var lost error
	for attempt := 0; attempt < inferencePublishAttempts; attempt++ {
		res, again, err := s.inferencePublishAttempt(ctx, hold, pub, attempt > 0)
		if !again {
			return res, err
		}
		lost = err
	}
	return inferencePublishResult{}, fmt.Errorf("console: inference: %d attempts lost the compare-and-swap: %w",
		inferencePublishAttempts, lost)
}

// inferenceOwed is publishInference's first transaction: behind is
// errInferenceBehind; force raises; then the detection decides. Owed
// content Sign refused before is Too large, with no bucket read.
func (s *Server) inferenceOwed(ctx context.Context, force bool) (bool, error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	st, err := inferencePublishStateTx(ctx, tx)
	if err != nil {
		return false, err
	}
	if st.BehindSince != 0 {
		return false, errInferenceBehind
	}
	if force {
		if err := inferenceOweTx(ctx, tx, "force"); err != nil {
			return false, err
		}
	}
	d, err := inferenceDetectTx(ctx, tx, s.inferenceTime(), s.cfg.InferenceBox)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if d.due <= 0 {
		return false, nil
	}
	if d.st.UnsignableHash != "" && d.hash == d.st.UnsignableHash {
		return false, inferenceUnsignable(d.st.UnsignableReason, nil)
	}
	return true, nil
}

// inferencePublishAttempt is one pass of steps 1 to 4. again reports a lost
// compare-and-swap, which publishInference retries; retry is a later
// attempt, which finishes the publication it started even if the
// obligation was met meanwhile (another console's write beat it).
func (s *Server) inferencePublishAttempt(ctx context.Context, hold policyHolding, pub ed25519.PublicKey, retry bool) (inferencePublishResult, bool, error) {
	none := inferencePublishResult{}
	actx, done, ref := s.policyAttempt(ctx, hold)
	if ref != nil {
		return none, false, errInferenceLeaseLost
	}
	wire, etag, gerr := s.cfg.Releases.Get(actx, authority.Key)
	ended := !hold.sole && actx.Err() != nil
	done()
	if ended {
		return none, false, errInferenceLeaseLost
	}
	var bucketRev uint64
	var unverifiable error
	switch {
	case errors.Is(gerr, os.ErrNotExist):
		etag = ""
	case gerr != nil:
		return none, false, fmt.Errorf("console: inference: read %s: %w", authority.Key, gerr)
	default:
		if o, why := authority.Open(pub, wire); why == nil {
			bucketRev = o.Revision
		} else {
			unverifiable = why
		}
	}

	rec, err := s.inferenceRecord(ctx, hold, bucketRev, retry)
	if err != nil || rec == nil {
		return none, false, err
	}
	if unverifiable != nil {
		log.Printf(inferenceUnverifiableLog, unverifiable, rec.rev)
	}

	_, done, ref = s.policyAttempt(ctx, hold)
	if ref != nil {
		return none, false, errInferenceLeaseLost
	}
	o := rec.obj
	o.Revision = rec.rev
	signed, serr := authority.Sign(s.cfg.Key, o)
	done()
	if errors.Is(serr, authority.ErrInvalid) {
		return none, false, s.inferenceRecordUnsignable(ctx, rec.hash, serr)
	}
	if serr != nil {
		return none, false, fmt.Errorf("console: inference: sign revision %d: %w", rec.rev, serr)
	}

	actx, done, ref = s.policyAttempt(ctx, hold)
	if ref != nil {
		return none, false, errInferenceLeaseLost
	}
	_, perr := s.cfg.Releases.Put(actx, authority.Key, signed, etag)
	ended = !hold.sole && actx.Err() != nil
	done()
	switch {
	case ended:
		// A write that outlived its holding is never reported published.
		return none, false, errInferenceLeaseLost
	case errors.Is(perr, release.ErrCASConflict) || errors.Is(perr, os.ErrNotExist):
		return none, true, perr
	case perr != nil:
		return none, false, fmt.Errorf("console: inference: write revision %d: %w", rec.rev, perr)
	}
	res := inferencePublishResult{Revision: rec.rev, Wrote: true}
	if err := s.inferencePublished(ctx, rec); err != nil {
		return res, false, err
	}
	return res, false, nil
}

// inferenceRecord is step 2, one write transaction. nil with no error is
// nothing owed (a first attempt only).
func (s *Server) inferenceRecord(ctx context.Context, hold policyHolding, bucketRev uint64, retry bool) (*inferenceRecorded, error) {
	now := s.inferenceTime()
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	st, err := inferencePublishStateTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	if bucketRev > st.Revision {
		// The bucket is ahead: a restored console.db, or a writer that
		// lost a race. Stop; only recover clears it (§6.3 step 2).
		if _, err := tx.ExecContext(ctx, `UPDATE inference_publish
SET behind_since = CASE WHEN behind_since = 0 THEN ? ELSE behind_since END, behind_seen_at = ? WHERE id = 1`,
			now.Unix(), now.Unix()); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return nil, errInferenceBehind
	}
	if st.BehindSince != 0 {
		return nil, errInferenceBehind
	}
	d, err := inferenceDetectTx(ctx, tx, now, s.cfg.InferenceBox)
	if err != nil {
		return nil, err
	}
	if d.due <= 0 && !retry {
		return nil, tx.Commit()
	}
	if d.st.UnsignableHash != "" && d.hash == d.st.UnsignableHash {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return nil, inferenceUnsignable(d.st.UnsignableReason, nil)
	}
	pending, err := inferencePendingTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	rev := st.Revision + 1
	holding := s.inferenceHolder() + "/" + strconv.FormatUint(hold.n, 10)
	if _, err := tx.ExecContext(ctx, `UPDATE inference_publish SET revision = ?, content_hash = ?, holding = ? WHERE id = 1`,
		int64(rev), d.hash, holding); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &inferenceRecorded{obj: d.obj, hash: d.hash, rev: rev, seen: max(d.due, 0), pending: pending}, nil
}

// inferencePendingTx is every row awaiting publication, disabled rows
// included (R3 P1-1).
func inferencePendingTx(ctx context.Context, tx *sql.Tx) ([]inferencePending, error) {
	rows, err := tx.QueryContext(ctx, `SELECT lifetime, op FROM inference_apps WHERE phase = ? ORDER BY lifetime`, inferencePhasePublish)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []inferencePending
	for rows.Next() {
		var p inferencePending
		if err := rows.Scan(&p.lifetime, &p.op); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// inferenceRecordUnsignable records Sign's refusal of the content hash, in
// one statement, and returns the too-large error. publish_due stays owed;
// the tick attempts nothing more until the projection's hash changes.
func (s *Server) inferenceRecordUnsignable(ctx context.Context, hash string, cause error) error {
	reason := strings.TrimPrefix(cause.Error(), "authority: ")
	if _, err := s.store.db.ExecContext(ctx, `UPDATE inference_publish
SET unsignable_hash = ?, unsignable_at = ?, unsignable_reason = ? WHERE id = 1`,
		hash, s.inferenceTime().Unix(), reason); err != nil {
		return fmt.Errorf("console: inference: record the unsignable content: %w", err)
	}
	err := inferenceUnsignable(reason, cause)
	s.inferenceLogUnsignable(hash, err)
	return err
}

// inferenceLogUnsignable logs err once per unsignable content hash.
func (s *Server) inferenceLogUnsignable(hash string, err error) {
	s.inferenceLogMu.Lock()
	logged := s.inferenceLoggedHash == hash
	s.inferenceLoggedHash = hash
	s.inferenceLogMu.Unlock()
	if !logged {
		log.Printf("inference publisher: %v", err)
	}
}

// inferencePublished is a fenced Put's success transaction, the only lower
// of the obligation: WHERE revision = the attempt's, it sets published_hash,
// published_at and published_revision, lowers publish_due by what the record saw and marks
// done each captured row still in that operation's publish phase. If a
// later attempt has recorded since, it changes nothing, and the next tick
// publishes again.
func (s *Server) inferencePublished(ctx context.Context, rec *inferenceRecorded) error {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE inference_publish
SET published_hash = ?, published_at = ?, published_revision = ?, publish_due = publish_due - ? WHERE id = 1 AND revision = ?`,
		rec.hash, s.inferenceTime().Unix(), int64(rec.rev), rec.seen, int64(rec.rev))
	if err != nil {
		return fmt.Errorf("console: inference: record revision %d published: %w", rec.rev, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	for _, p := range rec.pending {
		if _, err := tx.ExecContext(ctx, `UPDATE inference_apps SET phase = ? WHERE lifetime = ? AND op = ? AND phase = ?`,
			inferencePhaseDone, p.lifetime, p.op, inferencePhasePublish); err != nil {
			return fmt.Errorf("console: inference: mark %s done: %w", p.lifetime, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("console: inference: record revision %d published: %w", rec.rev, err)
	}
	return nil
}

// inferenceTickState is the tick's first transaction: the detection, and
// whether a row may be resumed now. Tables only, with no bucket call.
// resumable is a row in config whose last resume did not fail in the last
// 5 minutes, an enabled one only while not behind (inferenceResume skips
// those): a row in publish needs no resume, only the publication its
// obligation already owes.
type inferenceTickState struct {
	due                         int64
	resumable, behind, tooLarge bool
	hash, reason                string
}

func (s *Server) inferenceTickRead(ctx context.Context, now time.Time) (inferenceTickState, error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return inferenceTickState{}, err
	}
	defer tx.Rollback()
	d, err := inferenceDetectTx(ctx, tx, now, s.cfg.InferenceBox)
	if err != nil {
		return inferenceTickState{}, err
	}
	var resumable int
	behind := 0
	if d.st.BehindSince != 0 {
		behind = 1
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM inference_apps
WHERE phase = ? AND (resume_failed_at = 0 OR resume_failed_at <= ?) AND (enabled = 0 OR ? = 0))`,
		inferencePhaseConfig, now.Add(-inferenceResumeRetry).Unix(), behind).Scan(&resumable); err != nil {
		return inferenceTickState{}, err
	}
	if err := tx.Commit(); err != nil {
		return inferenceTickState{}, err
	}
	return inferenceTickState{due: d.due, resumable: resumable != 0, behind: d.st.BehindSince != 0,
		tooLarge: d.due > 0 && d.st.UnsignableHash != "" && d.hash == d.st.UnsignableHash,
		hash:     d.hash, reason: d.st.UnsignableReason}, nil
}

// inferencePublisherPass is one tick, inside jobs.Run: the state machine
// step. Orphans go first, so no resume ever selects one; then the tick's
// detection; the holding comes before any write, and neither the resume nor
// the publication calls policyWriter.
func (s *Server) inferencePublisherPass(ctx context.Context) error {
	if _, err := s.store.inferenceDeleteOrphansContext(ctx); err != nil {
		return fmt.Errorf("console: inference: delete orphaned rows: %w", err)
	}
	tick, err := s.inferenceTickRead(ctx, s.inferenceTime())
	if err != nil {
		return fmt.Errorf("console: inference: %w", err)
	}
	if s.inferenceAfterDetect != nil {
		s.inferenceAfterDetect()
	}
	switch {
	case tick.behind && !tick.resumable:
		// Behind: nothing to resume, so no holding, no Get, no Put.
		return inferenceBehindRun
	case tick.due <= 0 && !tick.resumable:
		// Quiet: only the on-demand drift comparison, for apps whose scope
		// moved (spec §6.2).
		return s.inferenceDriftTick(ctx)
	case tick.tooLarge && !tick.resumable:
		err := inferenceUnsignable(tick.reason, nil)
		s.inferenceLogUnsignable(tick.hash, err)
		return err
	}
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		log.Printf("inference publisher: not publishing; %s", ref.Msg)
		return errors.New(ref.Msg)
	}
	rerr := s.inferenceResume(ctx, hold, tick.behind)
	if tick.behind {
		return errors.Join(inferenceBehindRun, rerr)
	}
	if errors.Is(rerr, errInferenceLeaseLost) {
		return rerr
	}
	_, perr := s.publishInference(ctx, hold, false)
	if errors.Is(perr, errInferenceBehind) {
		perr = inferenceBehindRun
	}
	return errors.Join(perr, rerr)
}

// StartInferencePublisher runs the publisher: one tick now, then every
// minute (or on s.inferenceTick) until ctx is done, each one recorded run.
// A console inferenceConfigured refuses logs why once and returns, so
// RunClaimWorker drops the job, as StartRelay does with no regions.
func (s *Server) StartInferencePublisher(ctx context.Context) {
	if err := s.inferenceConfigured(); err != nil {
		if errors.Is(err, errInferenceHostClaim) {
			log.Print(inferenceOffClaimLog)
		} else {
			log.Printf(inferenceOffLog, err.Error())
		}
		return
	}
	minute, stop := s.inferenceMinuteTicker()
	defer stop()
	for {
		_ = s.jobs.Run(ctx, "StartInferencePublisher", s.inferencePublisherPass)
		select {
		case <-ctx.Done():
			return
		case <-minute:
		case <-s.inferenceTick:
		}
	}
}

// inferenceMinuteTicker is the worker's tick every inferenceTickEvery, or
// the test's inferenceTicker.
func (s *Server) inferenceMinuteTicker() (<-chan time.Time, func()) {
	if s.inferenceTicker != nil {
		return s.inferenceTicker()
	}
	t := time.NewTicker(inferenceTickEvery)
	return t.C, t.Stop
}
