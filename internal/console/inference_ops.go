package console

// Platform inference: enable, disable, key delivery, resume and drift (plan 4
// Task 5; spec §2.1, §5.2, §6, §6.2).
//
// An enabled app holds one key. It is minted here with creds.NewAppKey and
// delivered once, sealed, as CARLOS_INFERENCE in the app's default bundle;
// the console keeps only its hash. Each operation walks an inference_apps
// row through three phases:
//
//   - config: the row is written, then the bundle is applied;
//   - publish: the row is owed to the signed object (inferenceOweTx in the
//     same transaction);
//   - done: the publisher's success marks the (lifetime, op, phase) it
//     captured (Task 4, R3 P1-1), disabled rows included.
//
// Every bundle write runs under policyAttempt on the holding the operation
// took, so a console that lost the publishing lease writes no config.
//
// Lock order on every path: lockAccount, then the sealer (sealKeyFor takes
// no lock), then inferenceAppLock, then appMutation, then the holding (a
// door's policyWriter; resume uses its caller's), then inferencePublishMu
// inside publishInference.
//
// A disable retires the credential first: its first transaction empties the
// credentials, and a config removal that fails afterwards does not stop the
// publication (R2 P1-2). Resume is the worker's half: it decides from the
// console database only, each row on its own bounded context, and a row
// that fails records its error and waits 5 minutes while the others go on.
//
// Drift is compared on demand only (spec §6.2): by enable, by status, and by
// a quiet tick for an app whose change scope moved. It is recorded once in
// drifted_at and never repaired: a random secret cannot be sealed again.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
)

// inferenceResumeBudget bounds one row's resume: its lock waits, its bundle
// read and write and its transactions (R2 P1-2).
const inferenceResumeBudget = 20 * time.Second

// inferenceBundleBudget bounds one bundle operation (a read and its write),
// inside its policyAttempt and shorter than the attempt's window. A slow
// bundle then ends on this deadline, the row's own failure, while the
// attempt's context still says whether the holding ended: a slow app must
// never read as a lost lease, which would stop every other row and the
// publication (Astra Task 5 r1-1).
const inferenceBundleBudget = policyAttemptWindow - 2*time.Second

// inferenceDriftReadWait bounds one quiet-tick drift comparison (its bundle
// GET and its drifted_at write), and inferenceDriftPassWait the tick's whole
// drift pass, well inside the minute between ticks. S3's transport bounds
// only inactivity, so a trickling or hung GET would otherwise hold the tick,
// and every later tick's re-signing, until the object expired (Astra final
// P1-1). A row that fails or that the pass never reaches keeps no
// generation, so a later quiet tick compares it again.
const (
	inferenceDriftReadWait = 10 * time.Second
	inferenceDriftPassWait = 30 * time.Second
)

func (s *Server) inferenceDriftWaits() (read, pass time.Duration) {
	read, pass = inferenceDriftReadWait, inferenceDriftPassWait
	if s.inferenceDriftReadBudget > 0 {
		read = s.inferenceDriftReadBudget
	}
	if s.inferenceDriftPassBudget > 0 {
		pass = s.inferenceDriftPassBudget
	}
	return read, pass
}

func (s *Server) inferenceRowWait() time.Duration {
	if s.inferenceRowBudget > 0 {
		return s.inferenceRowBudget
	}
	return inferenceResumeBudget
}

func (s *Server) inferenceBundleWait() time.Duration {
	if s.inferenceBundleBudget > 0 {
		return s.inferenceBundleBudget
	}
	return inferenceBundleBudget
}

// inferenceLockWithin acquires a lock (lock blocks and returns its release)
// unless ctx ends first, so a resumed row's 20 seconds cover its lock waits
// (Astra Task 5 r1-2). On ctx's end it returns ctx's error and leaves a
// goroutine that releases the lock the moment it is acquired; it holds no
// other lock, so the lock order is kept.
func inferenceLockWithin(ctx context.Context, lock func() func()) (func(), error) {
	got := make(chan func(), 1)
	go func() { got <- lock() }()
	select {
	case unlock := <-got:
		return unlock, nil
	case <-ctx.Done():
		go func() { (<-got)() }()
		return nil, ctx.Err()
	}
}

// inferenceTimeLayout is how every approved line prints a time (the copy
// note's "How the placeholders fill").
const inferenceTimeLayout = "2006-01-02 15:04:05Z"

// The approved Task 5 strings (docs/superpowers/notes/inference-console-copy.md,
// sections B and D), pinned by approved_inference_copy_test.go.
const (
	// b.behind_enable: enable while behind.
	inferenceBehindEnableText = "the console cannot enable inference until an operator runs carlos inference authority recover"
	// b.lease_held, b.lease_held_no_owner, b.lease_unavailable: policyWriter
	// refused (inferenceLeaseRefusal). Holder, then time; time alone.
	inferenceLeaseHeldText        = "another console (%s) publishes inference for this deployment until %s; use that console, or try again after that"
	inferenceLeaseHeldNoOwnerText = "another console publishes inference for this deployment until %s; try again after that"
	inferenceLeaseUnavailableText = "could not take the publishing lease; try again"
	// b.lease_lost: the holding ended before the change was saved in full.
	inferenceLeaseLostText = "this console lost the publishing lease during the change; run carlos inference status to see what was saved before you retry"
	// b.undeliverable: %s is the route.
	inferenceUndeliverableText = "route %s is a TCP address the platform does not own, and its config does not use file delivery, so it cannot receive the key; turn on file delivery with carlos env exec-delivery file first"
	// b.no_seal_key and b.keyless_fleet (fleet, app, fleet): sealKeyFor's
	// configuration refusals.
	inferenceNoSealKeyText     = "this console has no secrets key (CARLOS_SECRETS_PUBKEY), so it cannot deliver an inference key and will not mint one"
	inferenceKeylessFleetText  = "%s has no secrets key, so the console cannot deliver an inference key to %s; run carlos fleets secrets-key %s <pubkey>"
	inferenceNotEnabledText    = "inference is not enabled for %s"
	inferenceNoAppText         = "%s is not a live app; restore it from the trash first"
	inferenceEnabledUnpubText  = "enabled, not yet published: the gateway accepts the key once the console publishes; carlos inference status shows when"
	inferenceDisabledCleanText = "disabled, but removing CARLOS_INFERENCE from the app's config failed: %s; the key is retired either way, and the console retries the removal every 5 minutes"
	inferenceDisabledUnpubText = "disabled, not yet published: the gateway's current list expires within an hour, so the key stops working by then at the latest"
	// b.disabled_cleanup_rerun (Task 13, awaiting a Luna pass): the removal
	// failed while the publisher is off (no gateway or no box), so no
	// worker retries it; disable again does.
	inferenceDisabledCleanRerunText = "disabled, but removing CARLOS_INFERENCE from the app's config failed: %s; the key is retired either way, so run disable again to retry the removal"
	// d.drifted: spec §6.2's status line, and enable's refusal on a drifted
	// app (decision 15).
	inferenceDriftedText = "bundle drifted: run disable then enable"
)

// The sentinels a door (Task 8) maps to a status. Every error returned by
// inferenceEnable and inferenceDisable has approved text and wraps one:
//
//   - 503: errInferenceNoGateway, errInferenceNoBox, errInferenceNoSigningKey,
//     errInferenceNoBucket, errInferenceNoLeaser, errInferenceNoSealKey,
//     errInferenceLeaseRefused, errInferenceLeaseLost;
//   - 409: errInferenceBehind (enable), errInferenceUndelivered,
//     errInferenceKeylessFleet, errInferenceDrifted;
//   - 404: errInferenceNotEnabled, errInferenceNoApp;
//   - 202: errInferenceAccepted, returned with the row: the change is saved
//     and the worker finishes it.
var (
	errInferenceNotEnabled   = errors.New("console: inference is not enabled for this app")
	errInferenceUndelivered  = errors.New("console: inference: a route of the app cannot receive the key")
	errInferenceNoApp        = errors.New("console: inference: not a live app")
	errInferenceDrifted      = errors.New(inferenceDriftedText)
	errInferenceNoSealKey    = errors.New(inferenceNoSealKeyText)
	errInferenceKeylessFleet = errors.New("console: inference: the app's fleet has no secrets key")
	errInferenceLeaseRefused = errors.New("console: inference: the publishing lease is held elsewhere or unavailable")
	errInferenceAccepted     = errors.New("console: inference: saved; the worker finishes the change")
	// errInferenceRowMoved: a row this operation wrote changed under it.
	// The app lock makes it unreachable; it guards the op-keyed updates.
	errInferenceRowMoved = errors.New("console: inference: the app's row changed during the operation")

	// inferenceBehindEnable is enable's refusal while behind: b.behind_enable,
	// errors.Is errInferenceBehind.
	inferenceBehindEnable error = &inferenceCopyError{text: inferenceBehindEnableText, errs: []error{errInferenceBehind}}
)

// inferenceAnswer is an error whose text is approved copy, wrapping the
// sentinel and any causes (nil ones dropped).
func inferenceAnswer(text string, errs ...error) error {
	var keep []error
	for _, e := range errs {
		if e != nil {
			keep = append(keep, e)
		}
	}
	return &inferenceCopyError{text: text, errs: keep}
}

// inferenceRowError is one row's resume failure, naming its app.
type inferenceRowError struct {
	Sqid, App string
	err       error
}

func (e *inferenceRowError) Error() string {
	return fmt.Sprintf("inference: %s/%s: %v", e.Sqid, e.App, e.err)
}
func (e *inferenceRowError) Unwrap() error { return e.err }

// inferenceConfigValue is CARLOS_INFERENCE before base64 and sealing (spec
// §2.1). Key is a live bearer: it exists only inside inferenceMint.
type inferenceConfigValue struct {
	URL      string `json:"url"`
	Key      string `json:"key"`
	Identity string `json:"identity"`
}

// inferenceIdentity is the identity the config ack names (spec §2.1):
// <account>:<app>:<incarnation>:<generation>.
func inferenceIdentity(sqid, app, incarnation, generation string) string {
	return sqid + ":" + app + ":" + incarnation + ":" + generation
}

// newInferenceIncarnation is a fresh incarnation: 16 hex from crypto/rand.
func newInferenceIncarnation() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// inferenceReady is enable's up-front gate: inferenceConfigured, then not
// behind the bucket.
func (s *Server) inferenceReady(ctx context.Context) error {
	if err := s.inferenceConfigured(); err != nil {
		return err
	}
	st, err := s.store.inferencePublishStateContext(ctx)
	if err != nil {
		return err
	}
	if st.BehindSince != 0 {
		return inferenceBehindEnable
	}
	return nil
}

// inferenceAppLock is the per-row mutex every operation and each resume
// takes, keyed by app lifetime: the lease keeps two consoles apart, this
// keeps two callers in one console apart.
func (s *Server) inferenceAppLock(lifetime string) *sync.Mutex {
	v, _ := s.inferenceAppLocks.LoadOrStore(lifetime, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// inferenceSealKey is sealKeyFor with its absent-key refusals answered in
// the approved words, as relaySealKey maps them for the relay: no deployment
// key, a keyless fleet, and an app with no live row (in the Trash).
func (s *Server) inferenceSealKey(ctx context.Context, sqid, app string) (appconfig.Sealer, error) {
	sealer, err := s.sealKeyFor(ctx, sqid, app)
	if err == nil {
		return sealer, nil
	}
	var keyless errFleetNoSecretsKey
	var unknown errUnknownApp
	switch {
	case errors.Is(err, errNoDeploymentKey):
		return appconfig.Sealer{}, inferenceAnswer(inferenceNoSealKeyText, errInferenceNoSealKey, err)
	case errors.As(err, &keyless):
		return appconfig.Sealer{}, inferenceAnswer(fmt.Sprintf(inferenceKeylessFleetText, keyless.Fleet, app, keyless.Fleet),
			errInferenceKeylessFleet, err)
	case errors.As(err, &unknown):
		return appconfig.Sealer{}, inferenceNoApp(app)
	}
	return appconfig.Sealer{}, err
}

func inferenceNoApp(app string) error {
	return inferenceAnswer(fmt.Sprintf(inferenceNoAppText, app), errInferenceNoApp)
}

// inferenceLeaseRefusal answers policyWriter's refusal in the inference
// words: the holder and its expiry, a lease with no owner, no leaser at all
// (the approved policy line, as inferenceConfigured gives it), or
// unavailable.
func inferenceLeaseRefusal(ref *doorRefusal) error {
	var held *lease.HeldError
	switch {
	case errors.As(ref.cause, &held):
		until := held.ExpiresAt.UTC().Format(inferenceTimeLayout)
		if strings.TrimSpace(held.Owner) == "" {
			return inferenceAnswer(fmt.Sprintf(inferenceLeaseHeldNoOwnerText, until), errInferenceLeaseRefused)
		}
		return inferenceAnswer(fmt.Sprintf(inferenceLeaseHeldText, held.Owner, until), errInferenceLeaseRefused)
	case ref.Msg == policyLeaseMissingMsg:
		return errInferenceNoLeaser
	}
	return inferenceAnswer(inferenceLeaseUnavailableText, errInferenceLeaseRefused)
}

// inferenceDeliverable is enable's route check (spec §6 "Route shapes"):
// every route the relay would refuse, inference refuses, naming it.
func (s *Server) inferenceDeliverable(ctx context.Context, sqid, app string) error {
	routes, err := s.relayAppRoutes(ctx, sqid, app)
	if err != nil {
		return err
	}
	for _, rt := range routes {
		none, err := s.relayNoDelivery(ctx, sqid, app, rt)
		if err != nil {
			return err
		}
		if none {
			return inferenceAnswer(fmt.Sprintf(inferenceUndeliverableText, rt.Host), errInferenceUndelivered)
		}
	}
	return nil
}

// inferenceAppByLifetime reads one inference_apps row, nil when none.
func (s *Store) inferenceAppByLifetime(ctx context.Context, lifetime string) (*inferenceAppRow, error) {
	row, err := scanInferenceApp(s.db.QueryRowContext(ctx, inferenceAppSelect+` WHERE ia.lifetime = ?`, lifetime))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ---- enable -----------------------------------------------------------------

// inferenceEnable turns inference on for acct/app and delivers its key
// (spec §6; plan Task 5 steps 1 to 10). A person's operation (R5): nothing
// here reads the caller beyond by, which the audit names.
//
// The transition: an enabled, done row checks drift once and writes nothing
// when it holds; a drifted one refuses (decision 15). An enabled row not
// done keeps its incarnation; a disabled row or none draws a new one. Every
// mint is a new generation and secret. The answer is the row, with
// errInferenceAccepted when the key is delivered but not yet published.
func (s *Server) inferenceEnable(ctx context.Context, acct *Account, app, by string) (*inferenceAppRow, error) {
	if err := s.inferenceReady(ctx); err != nil {
		return nil, err
	}
	defer s.lockAccount(acct.Sqid)()
	sealer, err := s.inferenceSealKey(ctx, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	_, lifetime, err := s.store.inferenceAppByName(ctx, acct.ID, app)
	if err != nil {
		return nil, err
	}
	if lifetime == "" {
		return nil, inferenceNoApp(app)
	}
	mu := s.inferenceAppLock(lifetime)
	mu.Lock()
	defer mu.Unlock()
	var out *inferenceAppRow
	var identity string
	var answer error
	err = s.appMutation(ctx, acct, app, "inference-enable", func(ctx context.Context) error {
		hold, ref := s.policyWriter(ctx)
		if ref != nil {
			return inferenceLeaseRefusal(ref)
		}
		var err error
		out, identity, answer, err = s.inferenceEnableHeld(ctx, hold, sealer, acct, app, lifetime)
		return err
	})
	if err != nil {
		return nil, err
	}
	if identity != "" {
		s.audit(acct, app, "", "inference-enable", "enabled inference as "+identity+" by "+by)
	}
	return out, answer
}

// inferenceEnableHeld is enable steps 3 to 9 under the locks and holding.
// identity is the one delivered, "" when nothing was minted.
func (s *Server) inferenceEnableHeld(ctx context.Context, hold policyHolding, sealer appconfig.Sealer, acct *Account,
	app, lifetime string) (out *inferenceAppRow, identity string, answer, err error) {
	if err := s.inferenceDeliverable(ctx, acct.Sqid, app); err != nil {
		return nil, "", nil, err
	}
	row, live, err := s.store.inferenceAppByName(ctx, acct.ID, app)
	if err != nil {
		return nil, "", nil, err
	}
	if live != lifetime {
		return nil, "", nil, inferenceNoApp(app)
	}
	var incarnation string
	switch {
	case row != nil && row.Enabled && row.Phase == inferencePhaseDone:
		if row.DriftedAt != 0 {
			return nil, "", nil, errInferenceDrifted
		}
		drifted, err := s.inferenceDrift(ctx, *row)
		if err != nil {
			return nil, "", nil, err
		}
		if drifted {
			return nil, "", nil, errInferenceDrifted
		}
		return row, "", nil, nil
	case row != nil && row.Enabled:
		incarnation = row.Incarnation
	default:
		if incarnation, err = newInferenceIncarnation(); err != nil {
			return nil, "", nil, err
		}
	}
	identity, err = s.inferenceMint(ctx, hold, sealer, acct, app, lifetime, incarnation)
	if errors.Is(err, errInferenceLeaseLost) {
		return nil, "", nil, inferenceAnswer(inferenceLeaseLostText, errInferenceLeaseLost)
	}
	if err != nil {
		return nil, "", nil, err
	}
	_, perr := s.publishInference(ctx, hold, false)
	out, err = s.store.inferenceAppByLifetime(ctx, lifetime)
	if err != nil {
		return nil, identity, nil, err
	}
	if perr != nil || out == nil || out.Phase != inferencePhaseDone {
		answer = inferenceAnswer(inferenceEnabledUnpubText, errInferenceAccepted, perr)
	}
	return out, identity, answer, nil
}

// inferenceMint is enable steps 5 to 8 for the row at lifetime, shared with
// resume: a fresh generation and secret from creds.NewAppKey; the row
// written in config (inferenceConfigTx); the value sealed and applied under
// policyAttempt; then, guarded by op, the delivered envelope's digest and
// key recorded and the row moved to publish with the obligation. It
// returns the identity delivered. The token is sealed and never stored,
// logged or returned.
func (s *Server) inferenceMint(ctx context.Context, hold policyHolding, sealer appconfig.Sealer, acct *Account,
	app, lifetime, incarnation string) (string, error) {
	token, key, hash, err := creds.NewAppKey(acct.Sqid, app)
	if err != nil {
		return "", err
	}
	now := s.inferenceTime()
	op, err := s.inferenceConfigTx(ctx, lifetime, acct.ID, app, incarnation,
		inferenceCredential{Generation: key.Generation, Hash: hash, IssuedAt: now.Unix()}, now)
	if err != nil {
		return "", err
	}
	identity := inferenceIdentity(acct.Sqid, app, incarnation, key.Generation)
	raw, err := json.Marshal(inferenceConfigValue{URL: s.cfg.InferenceURL + "/v1", Key: token, Identity: identity})
	if err != nil {
		return "", err
	}
	plain := []byte(base64.StdEncoding.EncodeToString(raw))
	clear(raw)
	v, err := sealer.Seal(appconfig.Binding{Account: acct.Sqid, App: app}, plain)
	clear(plain)
	if err != nil {
		return "", err
	}
	if err := s.inferenceApplyVar(ctx, hold, acct.Sqid, app, &v); err != nil {
		return "", err
	}
	if err := s.inferencePublishPhaseTx(ctx, lifetime, op, relayEnvelopeDigest(v.Envelope), sealer.Fingerprint()); err != nil {
		return "", err
	}
	return identity, nil
}

// inferenceConfigTx is enable step 6, one transaction: refused while behind;
// the live apps row must still have this lifetime under this account and
// name; then the upsert (enabled, the one new credential, op + 1, config,
// enabled_at; drifted_at, issued_digest, sealed_to and the last resume
// error cleared; account_id and app from the live row, preflight F12). It
// returns the row's new op.
func (s *Server) inferenceConfigTx(ctx context.Context, lifetime string, accountID int64, app, incarnation string,
	cred inferenceCredential, now time.Time) (int64, error) {
	credJSON, err := json.Marshal([]inferenceCredential{cred})
	if err != nil {
		return 0, err
	}
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	st, err := inferencePublishStateTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	if st.BehindSince != 0 {
		return 0, inferenceBehindEnable
	}
	var live int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM apps
WHERE lifetime = ? AND account_id = ? AND app = ? AND deleted_at = 0`, lifetime, accountID, app).Scan(&live); err != nil {
		return 0, err
	}
	if live == 0 {
		return 0, inferenceNoApp(app)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO inference_apps (lifetime, account_id, app, enabled, incarnation, credentials,
  op, phase, enabled_at)
VALUES (?, ?, ?, 1, ?, ?, 1, ?, ?)
ON CONFLICT (lifetime) DO UPDATE SET account_id = excluded.account_id, app = excluded.app, enabled = 1,
  incarnation = excluded.incarnation, credentials = excluded.credentials, op = inference_apps.op + 1,
  phase = excluded.phase, enabled_at = excluded.enabled_at, issued_digest = '', sealed_to = '', drifted_at = 0,
  resume_error = '', resume_failed_at = 0`,
		lifetime, accountID, app, incarnation, string(credJSON), inferencePhaseConfig, now.Unix()); err != nil {
		return 0, fmt.Errorf("console: inference: write %s: %w", lifetime, err)
	}
	var op int64
	if err := tx.QueryRowContext(ctx, `SELECT op FROM inference_apps WHERE lifetime = ?`, lifetime).Scan(&op); err != nil {
		return 0, err
	}
	return op, tx.Commit()
}

// inferencePublishPhaseTx is step 8 of enable (digest and key of what was
// delivered) and the end of disable's config phase (both ""): one
// transaction, guarded by op, moving the row to publish with the obligation
// and clearing its last resume error.
func (s *Server) inferencePublishPhaseTx(ctx context.Context, lifetime string, op int64, digest, sealedTo string) error {
	return s.inferenceLeaveConfigTx(ctx, lifetime, op, digest, sealedTo, inferencePhasePublish)
}

// inferenceLeaveConfigTx is inferencePublishPhaseTx moving the row to phase:
// publish, or done for a disable while the publisher is off (Fable final
// P2-1), which no tick would ever finish. The obligation is raised either
// way, so switching the publisher on publishes the list without the app.
func (s *Server) inferenceLeaveConfigTx(ctx context.Context, lifetime string, op int64, digest, sealedTo, phase string) error {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE inference_apps SET issued_digest = ?, sealed_to = ?, phase = ?,
  resume_error = '', resume_failed_at = 0 WHERE lifetime = ? AND op = ? AND phase = ?`,
		digest, sealedTo, phase, lifetime, op, inferencePhaseConfig)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(err, errInferenceRowMoved)
	}
	if err := inferenceOweTx(ctx, tx, "publish phase"); err != nil {
		return err
	}
	return tx.Commit()
}

// inferenceApplyVar writes CARLOS_INFERENCE into the app's default bundle
// (v set) or removes it (v nil), under one policyAttempt of hold. A removal
// reads first, as relayUnsetConfig does: an unset-only Apply against an app
// with no bundle is refused, and "no config" is not a failed disable. A
// write that outlived its holding is errInferenceLeaseLost whatever the
// store answered; one cut off by the bundle's own deadline
// (inferenceBundleBudget) or the caller's is that error, the row's alone.
func (s *Server) inferenceApplyVar(ctx context.Context, hold policyHolding, sqid, app string, v *appconfig.Var) error {
	actx, done, ref := s.policyAttempt(ctx, hold)
	if ref != nil {
		return errInferenceLeaseLost
	}
	bctx, cancel := context.WithTimeout(actx, s.inferenceBundleWait())
	var err error
	if v != nil {
		_, err = appconfig.Apply(bctx, s.cfg.Releases, sqid, app, map[string]appconfig.Var{inferenceVar: *v}, nil)
	} else {
		var m *appconfig.Manifest
		if m, err = appconfig.Get(bctx, s.cfg.Releases, sqid, app); err == nil {
			if _, present := m.Vars[inferenceVar]; present {
				_, err = appconfig.Apply(bctx, s.cfg.Releases, sqid, app, nil, []string{inferenceVar})
			}
		}
	}
	cancel()
	// The holding ended only if the attempt's own context did, and not
	// because the caller's did: the bundle's shorter deadline, or the row's,
	// is this app's failure alone.
	ended := !hold.sole && actx.Err() != nil && ctx.Err() == nil
	done()
	if ended {
		return errInferenceLeaseLost
	}
	return err
}

// ---- disable ----------------------------------------------------------------

// inferenceDisable turns inference off for acct/app (spec §6): the
// credential leaves the tables first, then the var leaves the bundle, then
// the publication and done. A failed removal does not stop the revocation
// (R2 P1-2): the row stays in config with resume_error, the publication
// still runs (the credential is out of the tables, so it is owed), and the
// worker retries the removal. Allowed while behind and with no gateway
// (preflight F8): the publication then waits, and the answer says the
// current list expires within the hour. A person's operation (R5).
func (s *Server) inferenceDisable(ctx context.Context, acct *Account, app, by string) (*inferenceAppRow, error) {
	if s.cfg.HostClaim {
		return nil, errInferenceHostClaim
	}
	if s.cfg.Releases == nil {
		return nil, errInferenceNoBucket
	}
	defer s.lockAccount(acct.Sqid)()
	row, lifetime, err := s.store.inferenceAppByName(ctx, acct.ID, app)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, inferenceAnswer(fmt.Sprintf(inferenceNotEnabledText, app), errInferenceNotEnabled)
	}
	if !row.Enabled && row.Phase == inferencePhaseDone {
		return row, nil // off and finished: nothing owed
	}
	mu := s.inferenceAppLock(lifetime)
	mu.Lock()
	defer mu.Unlock()
	var out *inferenceAppRow
	var answer error
	retired := false
	err = s.appMutation(ctx, acct, app, "inference-disable", func(ctx context.Context) error {
		hold, ref := s.policyWriter(ctx)
		if ref != nil {
			return inferenceLeaseRefusal(ref)
		}
		var err error
		out, retired, answer, err = s.inferenceDisableHeld(ctx, hold, acct, app, lifetime)
		return err
	})
	if err != nil {
		return nil, err
	}
	if retired {
		s.audit(acct, app, "", "inference-disable", "disabled inference by "+by)
	}
	return out, answer
}

// inferenceDisableHeld is disable under the locks and holding. retired
// reports that this call took the credential out of the tables.
func (s *Server) inferenceDisableHeld(ctx context.Context, hold policyHolding, acct *Account, app, lifetime string) (
	out *inferenceAppRow, retired bool, answer, err error) {
	row, err := s.store.inferenceAppByLifetime(ctx, lifetime)
	if err != nil {
		return nil, false, nil, err
	}
	if row == nil {
		return nil, false, nil, inferenceAnswer(fmt.Sprintf(inferenceNotEnabledText, app), errInferenceNotEnabled)
	}
	if !row.Enabled && row.Phase == inferencePhaseDone {
		return row, false, nil, nil
	}
	op := row.Op
	if row.Enabled {
		if op, err = s.inferenceRetireTx(ctx, lifetime, row.Op); err != nil {
			return nil, false, nil, err
		}
		retired = true
	}
	// With the publisher off (no gateway, no box), no tick ever runs: the
	// door finishes the disable itself, and a failed removal is retried by
	// running disable again, not by a worker (Fable final P2-1).
	off := s.inferencePublisherOff()
	finish := inferencePhasePublish
	if off {
		finish = inferencePhaseDone
	}
	var cleanup error
	if row.Enabled || row.Phase == inferencePhaseConfig {
		switch uerr := s.inferenceApplyVar(ctx, hold, acct.Sqid, app, nil); {
		case uerr == nil:
			if err := s.inferenceLeaveConfigTx(ctx, lifetime, op, "", "", finish); err != nil {
				return nil, retired, nil, err
			}
		case errors.Is(uerr, errInferenceLeaseLost):
			// The holding ended: publishInference below is refused too, and
			// the worker's next holding removes the var.
		default:
			cleanup = uerr
			if err := s.inferenceResumeFailedTx(ctx, lifetime, uerr); err != nil {
				return nil, retired, nil, err
			}
		}
	} else if off && row.Phase == inferencePhasePublish {
		// A disable that reached publish before the publisher went off:
		// running disable again finishes it, as no tick will.
		if _, err := s.store.db.ExecContext(ctx, `UPDATE inference_apps SET phase = ? WHERE lifetime = ? AND op = ? AND phase = ?`,
			inferencePhaseDone, lifetime, op, inferencePhasePublish); err != nil {
			return nil, retired, nil, fmt.Errorf("console: inference: finish %s: %w", lifetime, err)
		}
	}
	_, perr := s.publishInference(ctx, hold, false)
	if out, err = s.store.inferenceAppByLifetime(ctx, lifetime); err != nil {
		return nil, retired, nil, err
	}
	switch {
	case off && cleanup != nil:
		answer = inferenceAnswer(fmt.Sprintf(inferenceDisabledCleanRerunText, cleanup), errInferenceAccepted, perr, cleanup)
	case perr != nil:
		answer = inferenceAnswer(inferenceDisabledUnpubText, errInferenceAccepted, perr, cleanup)
	case cleanup != nil:
		answer = inferenceAnswer(fmt.Sprintf(inferenceDisabledCleanText, cleanup), errInferenceAccepted, cleanup)
	}
	return out, retired, answer, nil
}

// inferenceRetireTx is disable's first transaction, guarded by op: enabled
// 0, op + 1, config, disabled_at, no credentials, no issued digest or key,
// no last resume error, and the obligation. It returns the new op.
func (s *Server) inferenceRetireTx(ctx context.Context, lifetime string, op int64) (int64, error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := inferenceRetireRowTx(ctx, tx, lifetime, op, s.inferenceTime()); err != nil {
		return 0, err
	}
	if err := inferenceOweTx(ctx, tx, "disable"); err != nil {
		return 0, err
	}
	return op + 1, tx.Commit()
}

// inferenceRetireRowTx is the disable lifecycle's retirement of one row,
// inside tx and guarded by op: enabled 0, op + 1, config, disabled_at, no
// credentials, no issued digest or key, no last resume error. Disable and
// recover (Task 7) both retire through it; the caller owes the publication
// in the same transaction.
func inferenceRetireRowTx(ctx context.Context, tx *sql.Tx, lifetime string, op int64, now time.Time) error {
	res, err := tx.ExecContext(ctx, `UPDATE inference_apps SET enabled = 0, op = op + 1, phase = ?, disabled_at = ?,
  credentials = '[]', issued_digest = '', sealed_to = '', resume_error = '', resume_failed_at = 0
WHERE lifetime = ? AND op = ?`, inferencePhaseConfig, now.Unix(), lifetime, op)
	if err != nil {
		return fmt.Errorf("console: inference: retire %s: %w", lifetime, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(err, errInferenceRowMoved)
	}
	return nil
}

// inferenceResumeFailedTx records a row's failure in its own statement, if
// the row is still in config: resume_error (bounded) and resume_failed_at,
// so the tick waits inferenceResumeRetry before selecting it again.
func (s *Server) inferenceResumeFailedTx(ctx context.Context, lifetime string, cause error) error {
	_, err := s.store.db.ExecContext(ctx, `UPDATE inference_apps SET resume_error = ?, resume_failed_at = ?
WHERE lifetime = ? AND phase = ?`, cutText(cause.Error(), 500), s.inferenceTime().Unix(), lifetime, inferencePhaseConfig)
	if err != nil {
		return fmt.Errorf("console: inference: record the failure of %s: %w", lifetime, err)
	}
	return nil
}

// ---- resume -----------------------------------------------------------------

// inferenceResume finishes rows left in config, under the holding its
// caller took (the tick, or recover); it never calls policyWriter, signs or
// writes authority.Key, and decides from the console database only (§6).
// A row in config is selected unless its last resume failed under 5
// minutes ago; enabled rows are skipped while behind. Each row runs alone
// (inferenceResumeRow); a row's error is recorded on its row, logged with
// its app and joined, and the loop moves on. Only errInferenceLeaseLost
// stops it.
func (s *Server) inferenceResume(ctx context.Context, hold policyHolding, behind bool) error {
	rows, err := s.store.inferenceAppsWhere(ctx, `ia.phase = ? AND (ia.resume_failed_at = 0 OR ia.resume_failed_at <= ?)
ORDER BY COALESCE(acc.sqid, ''), ia.app, ia.lifetime`,
		inferencePhaseConfig, s.inferenceTime().Add(-inferenceResumeRetry).Unix())
	if err != nil {
		return fmt.Errorf("console: inference: rows to resume: %w", err)
	}
	var errs []error
	for _, row := range rows {
		if behind && row.Enabled {
			continue // no mint while behind; the disabled rows still go
		}
		err := s.inferenceResumeRow(ctx, hold, row)
		if errors.Is(err, errInferenceLeaseLost) {
			return errors.Join(append(errs, errInferenceLeaseLost)...)
		}
		if err == nil {
			continue
		}
		rerr := &inferenceRowError{Sqid: row.Sqid, App: row.App, err: err}
		failed := errors.Join(rerr, s.inferenceResumeFailedTx(ctx, row.Lifetime, rerr))
		log.Printf("inference publisher: resume: %v", failed)
		jobFailed(ctx, failed)
		errs = append(errs, failed)
	}
	return errors.Join(errs...)
}

// inferenceResumeRow finishes one row in config on a context bounded to
// inferenceResumeBudget, under lockAccount, inferenceAppLock and an app
// mutation, each lock waited for within that bound. An enabled row runs enable steps 5 to 8 again: a fresh
// generation, the same incarnation (the earlier secret was never confirmed
// delivered, §6.2), ending in publish. A disabled row removes the var and
// ends in publish. A row that finished or changed meanwhile is left alone.
// A bundle write the holding refuses is errInferenceLeaseLost, with the
// row's phase unchanged.
func (s *Server) inferenceResumeRow(ctx context.Context, hold policyHolding, row inferenceAppRow) error {
	if row.Sqid == "" {
		return errors.New("console: inference: the app's account is gone")
	}
	ctx, cancel := context.WithTimeout(ctx, s.inferenceRowWait())
	defer cancel()
	unlockAccount, err := inferenceLockWithin(ctx, func() func() { return s.lockAccount(row.Sqid) })
	if err != nil {
		return fmt.Errorf("console: inference: wait for the account lock: %w", err)
	}
	defer unlockAccount()
	var sealer appconfig.Sealer
	if row.Enabled {
		if sealer, err = s.inferenceSealKey(ctx, row.Sqid, row.App); err != nil {
			return err
		}
	}
	mu := s.inferenceAppLock(row.Lifetime)
	unlockApp, err := inferenceLockWithin(ctx, func() func() { mu.Lock(); return mu.Unlock })
	if err != nil {
		return fmt.Errorf("console: inference: wait for the app lock: %w", err)
	}
	defer unlockApp()
	acct := &Account{ID: row.AccountID, Sqid: row.Sqid}
	return s.appMutation(ctx, acct, row.App, "inference-resume", func(ctx context.Context) error {
		cur, err := s.store.inferenceAppByLifetime(ctx, row.Lifetime)
		if err != nil {
			return err
		}
		if cur == nil || cur.Phase != inferencePhaseConfig || cur.Enabled != row.Enabled ||
			cur.AccountID != row.AccountID || cur.App != row.App {
			return nil
		}
		if cur.Enabled {
			_, err := s.inferenceMint(ctx, hold, sealer, acct, cur.App, cur.Lifetime, cur.Incarnation)
			return err
		}
		if err := s.inferenceApplyVar(ctx, hold, row.Sqid, cur.App, nil); err != nil {
			return err
		}
		return s.inferencePublishPhaseTx(ctx, cur.Lifetime, cur.Op, "", "")
	})
}

// ---- drift ------------------------------------------------------------------

// inferenceDrift compares an enabled row with the app's default bundle, in
// one bundle GET (spec §6.2): drifted when the var is absent, its envelope's
// digest is not issued_digest, or it is not sealed to the app's current key
// (a fleet key change, say). A drifted row gets drifted_at if it has none,
// guarded by op; no op, phase or publication moves, and nothing repairs it.
func (s *Server) inferenceDrift(ctx context.Context, row inferenceAppRow) (bool, error) {
	if s.cfg.Releases == nil {
		return false, errInferenceNoBucket
	}
	sealer, err := s.sealKeyFor(ctx, row.Sqid, row.App)
	if err != nil {
		return false, err
	}
	m, err := appconfig.Get(ctx, s.cfg.Releases, row.Sqid, row.App)
	if err != nil {
		return false, err
	}
	v, ok := m.Vars[inferenceVar]
	if ok && relayEnvelopeDigest(v.Envelope) == row.IssuedDigest && s.relaySealedToCurrent(v, sealer) {
		return false, nil
	}
	if _, err := s.store.db.ExecContext(ctx, `UPDATE inference_apps SET drifted_at = ?
WHERE lifetime = ? AND op = ? AND enabled = 1 AND drifted_at = 0`, s.inferenceTime().Unix(), row.Lifetime, row.Op); err != nil {
		return true, fmt.Errorf("console: inference: record drift of %s/%s: %w", row.Sqid, row.App, err)
	}
	return true, nil
}

// inferenceDriftTick is a quiet tick's drift comparison: each enabled, done,
// live row not already drifted whose change scope's generation in the
// shared watch differs from the one this process last compared at. It
// never polls the watch (its owners do), and with no usable watch it reads
// nothing. Each comparison and the whole pass are bounded
// (inferenceDriftWaits). A failed read keeps the old generation, and a pass
// that runs out stops before its next row, so the next tick reads them
// again; the failures are joined into the run. Each pass starts after the
// row the previous pass last attempted (inferenceDriftRotate), so one
// read that always outlasts the pass delays the others by a tick at most.
func (s *Server) inferenceDriftTick(ctx context.Context) error {
	w := s.changeWatch
	if w == nil {
		return nil
	}
	readWait, passWait := s.inferenceDriftWaits()
	ctx, cancel := context.WithTimeout(ctx, passWait)
	defer cancel()
	rows, err := s.store.inferenceAppsWhere(ctx, `ia.enabled = 1 AND ia.phase = ? AND ia.drifted_at = 0
  AND acc.deleted_at = 0 AND EXISTS (SELECT 1 FROM apps a WHERE a.lifetime = ia.lifetime
    AND a.account_id = ia.account_id AND a.app = ia.app AND a.deleted_at = 0)
ORDER BY acc.sqid, ia.app`, inferencePhaseDone)
	if err != nil {
		return fmt.Errorf("console: inference: rows to compare: %w", err)
	}
	var errs []error
	listed := make(map[string]bool, len(rows))
	for _, row := range rows {
		listed[row.Lifetime] = true
	}
	for _, row := range s.inferenceDriftRotate(rows) {
		scope, ok := release.ChangeScope(appconfig.Key(row.Sqid, row.App))
		if !ok {
			continue
		}
		gen, ok := w.Gen(scope)
		if !ok {
			return errors.Join(errs...) // the watch cannot vouch: compare nothing more
		}
		if s.inferenceDriftCompared(row.Lifetime, gen) {
			continue
		}
		if err := ctx.Err(); err != nil {
			// The pass ran out: this row and the rest wait for a later
			// tick, and the rows not listed yet keep their generations.
			errs = append(errs, fmt.Errorf("console: inference: drift pass: %w", err))
			return errors.Join(errs...)
		}
		s.inferenceDriftAttempted(row)
		rctx, rcancel := context.WithTimeout(ctx, readWait)
		_, err := s.inferenceDrift(rctx, row)
		rcancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("console: inference: compare %s/%s: %w", row.Sqid, row.App, err))
			continue
		}
		s.inferenceDriftMark(row.Lifetime, gen)
	}
	s.inferenceDriftForget(listed)
	return errors.Join(errs...)
}

// inferenceDriftCompared reports whether lifetime was last compared at gen.
func (s *Server) inferenceDriftCompared(lifetime string, gen uint64) bool {
	s.inferenceDriftMu.Lock()
	defer s.inferenceDriftMu.Unlock()
	last, ok := s.inferenceDriftGens[lifetime]
	return ok && last == gen
}

func (s *Server) inferenceDriftMark(lifetime string, gen uint64) {
	s.inferenceDriftMu.Lock()
	defer s.inferenceDriftMu.Unlock()
	if s.inferenceDriftGens == nil {
		s.inferenceDriftGens = map[string]uint64{}
	}
	s.inferenceDriftGens[lifetime] = gen
}

// inferenceDriftRotate returns rows (in the pass's account, app order)
// starting after the row the last pass attempted, wrapping round.
func (s *Server) inferenceDriftRotate(rows []inferenceAppRow) []inferenceAppRow {
	s.inferenceDriftMu.Lock()
	after := s.inferenceDriftAfter
	s.inferenceDriftMu.Unlock()
	if after == "" {
		return rows
	}
	i := 0
	for i < len(rows) && inferenceDriftOrder(rows[i]) <= after {
		i++
	}
	return append(append(make([]inferenceAppRow, 0, len(rows)), rows[i:]...), rows[:i]...)
}

func (s *Server) inferenceDriftAttempted(row inferenceAppRow) {
	s.inferenceDriftMu.Lock()
	defer s.inferenceDriftMu.Unlock()
	s.inferenceDriftAfter = inferenceDriftOrder(row)
}

// inferenceDriftOrder is a row's place in the pass's ORDER BY acc.sqid,
// ia.app.
func inferenceDriftOrder(row inferenceAppRow) string {
	return row.Sqid + "\x00" + row.App
}

// inferenceDriftForget drops the generations of rows the tick no longer
// lists (disabled, drifted, gone), so the map stays the size of the rows.
func (s *Server) inferenceDriftForget(listed map[string]bool) {
	s.inferenceDriftMu.Lock()
	defer s.inferenceDriftMu.Unlock()
	for lt := range s.inferenceDriftGens {
		if !listed[lt] {
			delete(s.inferenceDriftGens, lt)
		}
	}
}
