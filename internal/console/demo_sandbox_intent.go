package console

// The demo boxes' sandbox intent (gVisor flagship plan, slice 2.3): the
// sandbox the operator means every demo box to run, systemd or gvisor. The
// demo_sandbox alert (alertdemosandbox.go) fires when a box's effective
// sandbox differs. The intent changes only through the ops owner's CLI
// door below, never with a box's own setting: a box says what it runs,
// and this says what it should. systemd until slice 4's flip sets gvisor;
// a deliberate rollback sets it back.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

// demoSandboxCopy is the door's words.
var demoSandboxCopy = map[string]string{
	"stepup": "Changing the demo sandbox needs a sign-in from the last 5 minutes. Run carlos auth login, approve it, then run this again straight away.",
}

// migrateDemoSandboxIntent adds sandbox_intent to demo_settings, systemd
// for every database made before it.
func (s *Store) migrateDemoSandboxIntent() error {
	ctx := context.Background() // a migration at Open, before any request
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('demo_settings') WHERE name='sandbox_intent'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := s.db.ExecContext(ctx, `ALTER TABLE demo_settings ADD COLUMN sandbox_intent TEXT NOT NULL DEFAULT 'systemd' CHECK(sandbox_intent IN ('systemd','gvisor'))`)
	return err
}

// DemoSandboxIntent is the sandbox the demo boxes should run.
func (s *Store) DemoSandboxIntent(ctx context.Context) (string, error) {
	var intent string
	err := s.db.QueryRowContext(ctx, `SELECT sandbox_intent FROM demo_settings WHERE id=1`).Scan(&intent)
	return intent, err
}

// SetDemoSandboxIntent records intent, systemd or gvisor, under the demo
// writer lock, and actor's audit row for it in the same transaction: an
// audit row that cannot be written leaves the intent as it was.
func (s *Store) SetDemoSandboxIntent(ctx context.Context, intent, actor string, now time.Time) error {
	if intent != "systemd" && intent != "gvisor" {
		return demo.ErrConfig
	}
	tx, err := s.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE demo_settings SET sandbox_intent=? WHERE id=1`, intent)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(demo.ErrConfig, err)
	}
	// The row auditSystem writes (RecordEvent), inside this transaction.
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit
  (account_id, app, address, action, target_type, target, message, detail, created_at)
VALUES (?, 'platform', ?, 'demo-sandbox-intent', '', '', '', ?, ?)`, OpsAccountID, actor, intent, now.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// demoSandboxGestureFresh is whether raw is a person's CLI token whose
// approval verified an authentication gesture within window of now. The
// gesture's time is the step-up's auth_time at the `carlos auth login`
// approval (requireFreshAuth), carried on the request into the token
// collected for it (gesture_at); a token without it fails.
//
// It is this door's alone and is not a general step-up: it measures a
// person's presence at a login approval, not consent to this action, and
// any holder of the token inside the window passes it. It must not gate
// doors that move data, money or access; those take requireFreshAuth.
func (s *Store) demoSandboxGestureFresh(ctx context.Context, raw string, now time.Time, window time.Duration) bool {
	if raw == "" {
		return false
	}
	var gesture int64
	var kind string
	err := s.db.QueryRowContext(ctx, `SELECT gesture_at, kind FROM cli_tokens WHERE token_hash=? AND revoked_at=0`, hashToken(raw)).Scan(&gesture, &kind)
	if err != nil || kind != cliKindUser || gesture == 0 {
		return false
	}
	age := now.Sub(time.Unix(gesture, 0))
	return age >= -stepUpSkew && age <= window
}

// handleAPIDemosSandboxIntent is PUT /api/cli/system/demos/sandbox-intent
// (`carlos system demos sandbox-intent gvisor|systemd`). The gates in
// order: a person; an ops account owner, where everyone else, listed
// system operators included, gets the demo doors' 404; a demo console;
// the body; then a fresh sign-in, last. The change and its audit row are
// one write.
func (s *Server) handleAPIDemosSandboxIntent(w http.ResponseWriter, r *http.Request) {
	actor, owner, ok := s.apiSystemRoller(w, r)
	if !ok {
		return
	}
	if !owner || s.cfg.HostClaim || !s.cfg.Demo.BoxMode() {
		http.NotFound(w, r)
		return
	}
	var in struct {
		Intent string `json:"intent"`
	}
	if !decodeDemoOperator(r, &in) || in.Intent != "systemd" && in.Intent != "gvisor" {
		http.NotFound(w, r)
		return
	}
	now := s.now() // the operator doors' clock (opboxes.go)
	if !s.store.demoSandboxGestureFresh(r.Context(), bearer(r), now, StepUpWindow) {
		jsonError(w, http.StatusForbidden, demoSandboxCopy["stepup"])
		return
	}
	if err := s.store.SetDemoSandboxIntent(r.Context(), in.Intent, actor, now); err != nil {
		log.Printf("console: demo sandbox intent: %v", err)
		jsonError(w, http.StatusServiceUnavailable, demoCopy["DEMO-BUILD"])
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Intent string `json:"intent"`
	}{in.Intent})
}
