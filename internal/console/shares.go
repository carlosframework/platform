package console

// Public shares (spec docs/superpowers/specs/2026-11-28-public-share-design.md,
// discussion #1464): `carlos share <port>` puts a server on a member's own
// computer at a public link. A share is a link (links_store.go) of kind
// 'share' whose "home" is the carlos share process itself: the hub serves
// it exactly as it serves a linked deployment's publication, so nothing on
// the hub knows shares exist. What makes it a share is all here: a
// person-only door mints it, it may publish one name (the one it was minted
// with), it expires, and a sweep ends it.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The two link kinds. Every row written before shares is a home link (the
// column's default).
const (
	linkKindHome  = "home"
	linkKindShare = "share"
)

// ErrShareLimit is MintShareLink's refusal when the account already holds
// its limit of live shares.
var ErrShareLimit = errors.New("console: the account has its limit of live shares")

// liveSharePredicate is what "a live share" means, for the limit count and
// the sweep alike: a share link not yet revoked. A share counts from its
// mint, published or not.
const liveSharePredicate = `kind = 'share' AND revoked_at = 0`

// MintShareLink writes, in one transaction, a share link for accountID and
// its credential, returning the link ID and the raw credential. name is the
// one app name the credential may publish (already normalised and checked
// by the caller); the link and its credential both expire at now+lifetime.
//
// The limit is enforced by the links insert itself (spec §4.1, Codex R1-1):
// the row is inserted only while fewer than limit live shares exist, in one
// statement, so concurrent mints cannot each see room for one more, with or
// without a plan catalog. No row inserted is ErrShareLimit, and the
// credential row, written after it, is then never written.
func (s *Store) MintShareLink(ctx context.Context, accountID int64, address, name, remote string, lifetime time.Duration, limit int, now time.Time) (id, raw string, err error) {
	raw, err = randomToken()
	if err != nil {
		return "", "", err
	}
	hash := hashToken(raw)
	expires := now.Add(lifetime).Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	newID := s.linkIDSource()
	for attempt := 0; ; attempt++ {
		if attempt == 3 {
			return "", "", errors.New("console: could not mint a free link id")
		}
		if id, err = newID(); err != nil {
			return "", "", err
		}
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM links WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return "", "", err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO links
(id, account_id, name, created_by, created_at, token_hash, generation, kind, share_name, expires_at)
SELECT ?, ?, ?, ?, ?, ?, 1, ?, ?, ?
WHERE (SELECT COUNT(*) FROM links WHERE account_id = ? AND `+liveSharePredicate+`) < ?`,
		id, accountID, name, address, now.Unix(), hash, linkKindShare, name, expires, accountID, limit)
	if err != nil {
		return "", "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", "", err
	} else if n == 0 {
		return "", "", ErrShareLimit
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cli_tokens
(token_hash, address, label, remote_addr, created_at, expires_at, kind, account_id, name)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, hash, address, name, remote, now.Unix(), expires, cliKindLink, accountID, id); err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return id, raw, nil
}

// liveShare is one live share as the sweep reads it.
type liveShare struct {
	ID        string
	AccountID int64
	CreatedBy string
	ShareName string
	ExpiresAt time.Time
}

// liveShareLinks lists every live share.
func (s *Store) liveShareLinks(ctx context.Context) ([]liveShare, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account_id, created_by, share_name, expires_at FROM links
WHERE `+liveSharePredicate+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []liveShare
	for rows.Next() {
		var l liveShare
		var exp int64
		if err := rows.Scan(&l.ID, &l.AccountID, &l.CreatedBy, &l.ShareName, &exp); err != nil {
			return nil, err
		}
		l.ExpiresAt = time.Unix(exp, 0).UTC()
		out = append(out, l)
	}
	return out, rows.Err()
}

// ShareSettings is Config.Shares. The zero value is what Paul ruled the
// default (spec §10, 2026-11-28): shares on, 3 live per account, 8 hours.
type ShareSettings struct {
	// Off (CONSOLE_SHARES=off) refuses the share door and ends every live
	// share at the next sweep.
	Off bool
	// Limit is the live shares an account may hold; 0 means
	// DefaultShareLimit.
	Limit int
	// Lifetime is a share's whole life, set at mint; 0 means
	// DefaultShareLifetime. ParseShareSettings refuses more than
	// MaxShareLifetime.
	Lifetime time.Duration
}

const (
	DefaultShareLimit    = 3
	DefaultShareLifetime = 8 * time.Hour
	MaxShareLifetime     = 7 * 24 * time.Hour
)

func (c ShareSettings) limit() int {
	if c.Limit > 0 {
		return c.Limit
	}
	return DefaultShareLimit
}

func (c ShareSettings) lifetime() time.Duration {
	if c.Lifetime > 0 {
		return c.Lifetime
	}
	return DefaultShareLifetime
}

// ParseShareSettings reads the three settings from getenv:
// CONSOLE_SHARES (on or off; unset is on), CONSOLE_SHARE_LIMIT (a positive
// integer) and CONSOLE_SHARE_LIFETIME (a Go duration, more than zero and at
// most MaxShareLifetime). A value it cannot read is an error, so a typo
// stops the boot rather than running with a setting the operator did not
// mean.
func ParseShareSettings(getenv func(string) string) (ShareSettings, error) {
	var c ShareSettings
	switch v := strings.TrimSpace(getenv("CONSOLE_SHARES")); v {
	case "", "on":
	case "off":
		c.Off = true
	default:
		return c, fmt.Errorf("console: CONSOLE_SHARES %q is not on or off", v)
	}
	if v := strings.TrimSpace(getenv("CONSOLE_SHARE_LIMIT")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, fmt.Errorf("console: CONSOLE_SHARE_LIMIT %q is not a positive whole number", v)
		}
		c.Limit = n
	}
	if v := strings.TrimSpace(getenv("CONSOLE_SHARE_LIFETIME")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 || d > MaxShareLifetime {
			return c, fmt.Errorf("console: CONSOLE_SHARE_LIFETIME %q is not a duration between 0 and %s", v, MaxShareLifetime)
		}
		c.Lifetime = d
	}
	return c, nil
}

// ---- the share door (spec §4.1) ----

const shareNameAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// newShareName mints share-<6 lowercase letters and digits> (Paul's Q3).
func newShareName() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = shareNameAlphabet[int(b[i])%len(shareNameAlphabet)]
	}
	return "share-" + string(b), nil
}

// shareHost is the host a share's link names in copy and Activity: its
// public URL without the scheme.
func (s *Server) shareHost(r *http.Request, acct *Account, name string) string {
	return strings.TrimPrefix(s.linkPublicationURL(s.canon(r.Context()), acct, name), "https://")
}

// handleAPIShareCreate is POST /api/cli/shares/{account} {"name"}: a person
// mints a share in an account (spec §4.1). It is registered with the zero
// Set and listed in mintDoors (svcroutes_test.go), and apiPerson is the
// inner wall: a person's sign-in mints this, never another credential.
//
// The refusals come in the spec's order. The live-share limit is the
// insert's own (MintShareLink), so it holds without a plan lock. The name is
// only checked for shape here; the publish door claims it (apilinks.go,
// handleLinkPublish), and it is the only name the share can ever publish.
func (s *Server) handleAPIShareCreate(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.apiPrincipalAccount(w, r)
	if !ok || !s.apiPerson(w, r) {
		return
	}
	// A host-claim console holds no linked apps, so no shares: it answers
	// the link doors' own refusal, which the claim census lists.
	if s.refuseLinkedHostClaim(w) {
		return
	}
	if s.cfg.Shares.Off {
		jsonError(w, http.StatusServiceUnavailable, copySHC14)
		return
	}
	if s.cfg.AppsDomain == "" || s.cfg.TunnelHost == "" {
		jsonError(w, http.StatusServiceUnavailable, copySHC15)
		return
	}
	role, err := s.store.Role(acct.ID, p.Address)
	if err != nil {
		log.Printf("console: share %s: role: %v", acct.Sqid, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	if !linkRoleCreates(role) {
		jsonError(w, http.StatusForbidden, linkCopy(copySHC16, "account", acct.Name))
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name := normalizeAppName(req.Name)
	if req.Name == "" {
		if name, err = newShareName(); err != nil {
			log.Printf("console: share %s: name: %v", acct.Sqid, err)
			jsonError(w, http.StatusInternalServerError, copyLinkPublishFailed)
			return
		}
	}
	if !release.ValidApp(name) {
		jsonError(w, http.StatusBadRequest, copyLinkPublishInvalidName)
		return
	}
	// The sign-in shape lock, shared, held through the mint: a share never
	// takes a protected app's name, whose hosts it would publish at (spec
	// §4).
	_, unhold, ok := s.signinDoorJSON(w, r, acct, name)
	if !ok {
		return
	}
	defer unhold()
	if !s.allowAppCreate(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, copySHC17)
		return
	}
	now := time.Now()
	lifetime := s.cfg.Shares.lifetime()
	limit := s.cfg.Shares.limit()
	id, raw, err := s.store.MintShareLink(r.Context(), acct.ID, p.Address, name, "", lifetime, limit, now)
	switch {
	case errors.Is(err, ErrShareLimit):
		jsonError(w, http.StatusConflict, linkCopy(copySHC18, "account", acct.Name, "limit", strconv.Itoa(limit)))
		return
	case err != nil:
		log.Printf("console: share %s: mint: %v", acct.Sqid, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	s.firstLinkSync(id)
	s.audit(acct, "", p.Address, "share-start", linkCopy(copySHC26, "host", s.shareHost(r, acct, name)))
	log.Printf("console: share %s started in %s by %s", id, acct.Sqid, p.Address)
	writeJSON(w, http.StatusCreated, map[string]any{
		"link_id":    id,
		"token":      raw,
		"name":       name,
		"channel":    registry.LinkChannelName(id),
		"tunnel_url": "https://" + s.cfg.TunnelHost + "/register",
		"expires_at": now.Add(lifetime).UTC().Format(time.RFC3339),
	})
}

// linkIsShare reports whether linkID is a share's link. A read error is
// "no": the caller then keeps a home link's stricter order.
func (s *Server) linkIsShare(ctx context.Context, linkID string) bool {
	l, err := s.store.LinkByIDContext(ctx, linkID)
	return err == nil && l.IsShare()
}

// unlinkRevoked reports whether unlink's err still means the console
// revoked the link: success, or a failure after RevokeLink (the registry
// sync or the apps rows), which the sync pass finishes.
func unlinkRevoked(err error) bool {
	return err == nil || errors.Is(err, errUnlinkPending) || errors.Is(err, errUnlinkAppsLeft)
}

// auditShareEnd records a share's end on its account's Activity: SH-C27
// with reason, one of SH-C28 to SH-C33.
func (s *Server) auditShareEnd(ctx context.Context, l *Link, by, reason string) {
	acct, err := s.store.AccountByID(l.AccountID)
	if err != nil || acct == nil {
		log.Printf("console: share %s ended (%s); account %d unreadable: %v", l.ID, reason, l.AccountID, err)
		return
	}
	host := strings.TrimPrefix(s.linkPublicationURL(s.canon(ctx), acct, l.ShareName), "https://")
	s.audit(acct, "", by, "share-end", linkCopy(copySHC27, "host", host, "reason", reason))
}

// ---- the sweep (spec §4.4) and operator stop (spec §4.5) ----

// shareSweep ends, through unlink, every live share that is past its
// expiry, that this deployment has switched off, or whose creator no longer
// holds a role that creates apps in its account. Nothing ends a share for
// looking dead (Paul's Q4 ruling, 2026-11-28): a share whose CLI vanished
// ends at its expiry. now is the caller's clock, so tests can run it ahead.
// One share's failure does not stop the others.
func (s *Server) shareSweep(ctx context.Context, now time.Time) error {
	shares, err := s.store.liveShareLinks(ctx)
	if err != nil {
		return fmt.Errorf("live shares: %w", err)
	}
	var errs []error
	for _, sh := range shares {
		reason := ""
		switch {
		case s.cfg.Shares.Off:
			reason = copySHC31
		case !now.Before(sh.ExpiresAt):
			reason = copySHC29
		default:
			role, err := s.store.RoleContext(ctx, sh.AccountID, sh.CreatedBy)
			if err != nil {
				errs = append(errs, fmt.Errorf("share %s: creator's role: %w", sh.ID, err))
				continue
			}
			if !linkRoleCreates(role) {
				reason = copySHC30
			}
		}
		if reason == "" {
			continue
		}
		if err := s.endShare(ctx, sh.ID, "share-sweep", reason); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// endShare ends share id through unlink and records why on its Activity.
// A failure after the console revocation (unlinkRevoked) is the sync pass's
// to finish and not an error here.
func (s *Server) endShare(ctx context.Context, id, by, reason string) error {
	l, err := s.store.LinkByIDContext(ctx, id)
	if err != nil || l == nil || !l.IsShare() || !l.RevokedAt.IsZero() {
		return err
	}
	err = s.unlink(ctx, l, by)
	if unlinkRevoked(err) {
		s.auditShareEnd(ctx, l, by, reason)
		if err != nil {
			log.Printf("console: share %s ended, then: %v (linkSyncPass finishes it)", id, err)
		}
		return nil
	}
	return fmt.Errorf("share %s: end: %w", id, err)
}

// shareByHost finds the live share serving host: its app's platform host or
// the account-name form of it. "" when none. Serving means the app row of
// that name is this share's (branch review R1-1): two live grants may hold
// the same mint-time name, but only the one that published owns the app, so
// an unpublished grant, or a share named like an ordinary app, never
// matches.
func (s *Server) shareByHost(ctx context.Context, host string) (string, error) {
	shares, err := s.store.liveShareLinks(ctx)
	if err != nil {
		return "", err
	}
	canon := s.canon(ctx)
	for _, sh := range shares {
		acct, err := s.store.AccountByID(sh.AccountID)
		if err != nil {
			return "", err
		}
		if acct == nil {
			continue
		}
		apex := s.apexHost(acct.Sqid, sh.ShareName)
		if apex == "" || (host != apex && host != canon.host(apex)) {
			continue
		}
		owner, err := s.store.appLinkIDContext(ctx, acct.ID, sh.ShareName)
		if err != nil {
			return "", err
		}
		if owner == sh.ID {
			return sh.ID, nil
		}
	}
	return "", nil
}

// handleAPISystemShareStop is POST /api/cli/system/shares/stop {"host"}: an
// operator ends the share serving a host or URL (spec §4.5). Ops owners and
// SystemOperators only (apiSystemRoller); no demo configuration is needed.
// A host that is not a live share's gets SH-C24 whatever it is.
func (s *Server) handleAPISystemShareStop(w http.ResponseWriter, r *http.Request) {
	addr, _, ok := s.apiSystemRoller(w, r)
	if !ok || s.refuseLinkedHostClaim(w) {
		return
	}
	var req struct {
		Host string `json:"host"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	host := strings.ToLower(strings.TrimSpace(req.Host))
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Hostname()
	}
	host = strings.TrimSuffix(host, "/")
	id, err := s.shareByHost(r.Context(), host)
	if err != nil {
		log.Printf("console: share stop %s: %v", host, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	if id == "" {
		jsonError(w, http.StatusNotFound, linkCopy(copySHC24, "host", host))
		return
	}
	if err := s.endShare(r.Context(), id, addr, copySHC33); err != nil {
		log.Printf("console: share stop %s: %v", host, err)
		jsonError(w, http.StatusServiceUnavailable, copyLD13)
		return
	}
	s.auditSystem(addr, "share-stop", host)
	writeJSON(w, http.StatusOK, map[string]string{"message": linkCopy(copySHC23, "host", host)})
}
