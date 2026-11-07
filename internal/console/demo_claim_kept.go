package console

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"time"
)

// This shell never renders the previous cookie's operation or proof flow.
//
// Accepted trade-offs (Opus review, 2026-11-07): exchanging a kept link
// replaces this browser's claim cookie, so opening someone else's kept link
// mid-proof loses that proof's progress (a nuisance, never more authority);
// and any top-level GET of /demo/claim spends the one-shot reveal marker,
// including a cross-site navigation, which costs only the animation.
func (s *Server) handleDemoClaimKeptPage(w http.ResponseWriter, r *http.Request) {
	if s.cfg.HostClaim || s.store.claimGated() {
		s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
		return
	}
	raw := demoClaimCookie(r)
	if raw == "" {
		var err error
		raw, err = randomToken()
		if err != nil {
			s.demoClaimBrowserError(w, 503, demoClaimUnavailable)
			return
		}
		setDemoClaimCookie(w, raw, time.Now().Add(15*time.Minute))
	}
	_, session, _ := s.session(r)
	demoClaimPageHeaders(w, s.km.Origin())
	_ = demoClaimPageTemplate.ExecuteTemplate(w, "demo_claim.html", demoClaimPageData{Chrome: page{Brand: s.brandName()}, Copy: demoClaimBrowserCopy(), State: "missing", Nonce: demoClaimNonce(raw, session), CSRF: session})
}

func (s *Server) handleDemoClaimKept(w http.ResponseWriter, r *http.Request) {
	if !s.demoClaimBrowserAdmission(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil {
		s.demoClaimKeptInvalid(w)
		return
	}
	cookie := demoClaimCookie(r)
	_, session, _ := s.session(r)
	nonce := r.PostForm.Get("nonce")
	if cookie == "" || nonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(demoClaimNonce(cookie, session))) != 1 || (session != "" && subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(session)) != 1) {
		s.demoClaimBrowserError(w, 403, demoClaimWrongSite)
		return
	}
	if !s.limits.submit(s.clientIP(r)) {
		s.demoClaimBrowserError(w, 429, demoClaimUnavailable)
		return
	}
	if r.URL.RawQuery != "" || len(r.PostForm["keptToken"]) != 1 || len(r.PostForm) != 3 {
		s.demoClaimKeptInvalid(w)
		return
	}
	raw, expiry, err := s.store.exchangeDemoClaimKept(r.Context(), r.PostForm.Get("keptToken"), time.Now())
	if err != nil {
		s.demoClaimKeptInvalid(w)
		return
	}
	setDemoClaimCookie(w, raw, expiry)
	http.Redirect(w, r, "/demo/claim", http.StatusSeeOther)
}

func (s *Server) demoClaimKeptInvalid(w http.ResponseWriter) {
	demoClaimReply(w, 401, map[string]string{"reason": "invalid"})
}

// The writer transaction consumes the hash and issues a separate status-only
// credential together. Neither a flow hash nor identity proof is attached.
func (s *Store) exchangeDemoClaimKept(ctx context.Context, token string, now time.Time) (string, time.Time, error) {
	invalid := func() (string, time.Time, error) { return "", time.Time{}, ErrDemoToken }
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(decoded) != 32 || base64.RawURLEncoding.EncodeToString(decoded) != token || s.claimGated() {
		return invalid()
	}
	hash := hashToken(token)
	tx, err := s.demoTx(ctx)
	if err != nil {
		return invalid()
	}
	defer tx.Rollback()
	if !demoServingEnabled(ctx, tx) {
		return invalid()
	}
	var id, stored, phase string
	var expiry int64
	err = tx.QueryRowContext(ctx, `SELECT id,kept_hash,phase,source_expires_at FROM demo_claim_ops WHERE kept_hash=? AND source_expires_at>?`, hash, now.Unix()).Scan(&id, &stored, &phase, &expiry)
	if err != nil || subtle.ConstantTimeCompare([]byte(hash), []byte(stored)) != 1 {
		return invalid()
	}
	raw, err := randomToken()
	if err != nil {
		return invalid()
	}
	// A link works only until the demo's original end, whatever the phase, so
	// one that has lapsed can never come back when a late abort finishes. An
	// aborted result holds no live app authority; its cookie gets the normal
	// 24h window and still dies with the operation when it is pruned.
	if phase == "aborted" {
		expiry = now.Add(24 * time.Hour).Unix()
	}
	res, err := tx.ExecContext(ctx, `UPDATE demo_claim_ops SET kept_hash='' WHERE id=? AND kept_hash=?`, id, hash)
	if err != nil {
		return invalid()
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return invalid()
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM demo_claim_browsers WHERE expires_at<=?`, now.Unix()); err != nil {
		return invalid()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO demo_claim_browsers(hash,flow_hash,purpose,expires_at,operation_id,reveal) VALUES(?,'',?,?,?,1)`, hashToken(raw), demoClaimBrowserStatusPurpose, expiry, id)
	if err != nil {
		return invalid()
	}
	if err = tx.Commit(); err != nil {
		return invalid()
	}
	return raw, time.Unix(expiry, 0), nil
}

func (s *Store) demoClaimKeptOperation(ctx context.Context, raw string, now time.Time) (claimOp, time.Time, error) {
	if raw == "" || s.claimGated() {
		return claimOp{}, time.Time{}, ErrDemoToken
	}
	var id string
	var expires int64
	err := s.db.QueryRowContext(ctx, `SELECT b.operation_id,b.expires_at FROM demo_claim_browsers b JOIN demo_claim_ops o ON o.id=b.operation_id WHERE b.hash=? AND b.purpose=? AND b.expires_at>? AND (o.source_expires_at>? OR o.phase='aborted')`, hashToken(raw), demoClaimBrowserStatusPurpose, now.Unix(), now.Unix()).Scan(&id, &expires)
	if err != nil {
		return claimOp{}, time.Time{}, ErrDemoToken
	}
	op, err := s.demoClaimOp(ctx, id)
	return op, time.Unix(expires, 0), err
}

// A page visit consumes the reveal even while work is pending: that document
// will animate its live completion. A reload must not replay that completion.
func (s *Store) takeDemoClaimKeptReveal(ctx context.Context, raw, id string) bool {
	res, err := s.db.ExecContext(ctx, `UPDATE demo_claim_browsers SET reveal=0 WHERE hash=? AND operation_id=? AND purpose=? AND reveal=1`, hashToken(raw), id, demoClaimBrowserStatusPurpose)
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}
