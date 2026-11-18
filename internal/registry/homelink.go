package registry

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"math"
	"os"
	"strings"
	"time"
)

// The home side of a linked deployment (spec 2026-11-10-linked-deployments
// §5.1-§5.3, §6.2 home shapes, §6.3): the home console writes the link it
// holds and the set of apps it publishes; the home agent reads them to dial
// the serving console's hub and to decide, per request, which home app a
// publication names.
//
// Where the credential sits. home_link.token is the link credential in
// plaintext: the home dials with it. It lives only in the registry file,
// which no app can see (instances run with an explicit mount layout that
// excludes /data) and which a fresh bootstrap creates 0640 inside a 0750
// /data. The registry runs in WAL mode, so the token is also written to
// registry.db-wal (and its pages may sit in -shm); PutHomeLink refuses to
// write it while the file or any journal beside it can be read by other
// users (CheckCredentialFile). No console API returns the column and
// nothing logs it; Fingerprint hashes only its sha256.

// HomeLink is the link this deployment holds to a serving console: at most
// one row in slice 1. State ("connected", "reconnecting" or "") is the
// claiming agent's report, written by SetHomeLinkState and not hashed by
// Fingerprint. UnlinkPending records that the serving console answered an
// unlink with 202 (revoked there, its connection not cut yet), so the home
// keeps the link and a later remove finishes it; set by the home console,
// not hashed by Fingerprint. RotatePending records the same for a key
// rotation: the serving console answered the new key but its registry had
// not yet stopped accepting the old one (its "revocation":"pending"); set
// with the new key by RotateHomeLinkKey and cleared by
// ClearHomeLinkRotatePending, not hashed by Fingerprint. RotateGen counts
// the link's rotations (RotateHomeLinkKey bumps it with the key), so a
// clear names the rotation it confirmed and a later one's flag survives
// it; not hashed either (the token's own hash moves with it). ConnGen
// counts the changes that must replace the link's
// tunnel connection (DeleteHomeLinkApp, and PutHomeLinkApp retargeting a
// name); it is hashed, so each one reloads the agent.
type HomeLink struct {
	ID, ServingURL, TunnelURL, Token, Account, AppsDomain string
	BoxLabel, State                                       string
	ConnGen, RotateGen                                    uint64
	UnlinkPending, RotatePending                          bool
	CreatedAt                                             time.Time
}

// HomeLinkApp is one published app: Name is the public (serving-side) app
// name; HomeAccount and HomeApp are the home app it serves, the authority;
// HomeHost is the home route the app is found at.
type HomeLinkApp struct {
	Name, HomeAccount, HomeApp, HomeHost string
}

// The agent's tunnel states for SetHomeLinkState.
const (
	HomeLinkConnected    = "connected"
	HomeLinkReconnecting = "reconnecting"
)

// ErrHomeNotLinked is PutHomeLinkApp's answer when this deployment holds no
// link: a publication needs one. Nothing is written. One of remoteErrors.
var ErrHomeNotLinked = errors.New("registry: this deployment is not linked")

// ErrCredentialFileReadable is PutHomeLink's answer when the registry file,
// or a journal beside it, can be read by users other than its owner and
// group (CheckCredentialFile).
// Nothing is written. One of remoteErrors.
var ErrCredentialFileReadable = errors.New("registry: the registry file is readable by other users, so it cannot hold a link credential")

// credentialJournals are the files SQLite keeps beside a database that can
// hold its pages, and so the link credential: the WAL (where every write
// lands first in WAL mode), its shared-memory index, and the rollback
// journal.
var credentialJournals = []string{"-wal", "-shm", "-journal"}

// CheckCredentialFile is nil when the registry file at path is a regular
// file that other users cannot read (no world-read bit), and so is every
// journal beside it that exists (credentialJournals). Otherwise it is an
// error wrapping ErrCredentialFileReadable naming the file. A missing
// database, a symbolic link (the database or a journal), anything other
// than a regular file, or any other stat failure is an error too: the
// credential is written only where every file it can land in has been
// seen. A journal that does not exist is fine: SQLite creates it with the
// database's own mode.
func CheckCredentialFile(path string) error {
	for _, suffix := range append([]string{""}, credentialJournals...) {
		p := path + suffix
		fi, err := os.Lstat(p)
		if err != nil {
			if suffix != "" && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return fmt.Errorf("%w: %s is not a regular file", ErrCredentialFileReadable, p)
		}
		if perm := fi.Mode().Perm(); perm&0o004 != 0 {
			return fmt.Errorf("%w: %s has mode %04o", ErrCredentialFileReadable, p, perm)
		}
	}
	return nil
}

// migrateHomeLink creates home_link and home_link_apps, additive like
// migrateLinks. See the comment at the top of this file for where the token
// column's value may live.
func (r *Registry) migrateHomeLink() error {
	if _, err := r.sql.Exec(`
CREATE TABLE IF NOT EXISTS home_link (
  id          TEXT PRIMARY KEY,
  serving_url TEXT,
  tunnel_url  TEXT,
  token       TEXT,
  account     TEXT,
  apps_domain TEXT,
  box_label   TEXT NOT NULL DEFAULT '',
  state       TEXT NOT NULL DEFAULT '',
  conn_gen    INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER
);`); err != nil {
		return err
	}
	// unlink_pending, rotate_pending and rotate_gen: additive, beside the
	// brief's columns (SetHomeLinkUnlinkPending, RotateHomeLinkKey,
	// ClearHomeLinkRotatePending).
	for _, col := range []string{"unlink_pending", "rotate_pending", "rotate_gen"} {
		if _, err := r.sql.Exec(`ALTER TABLE home_link ADD COLUMN ` + col + ` INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	_, err := r.sql.Exec(`
CREATE TABLE IF NOT EXISTS home_link_apps (
  name         TEXT PRIMARY KEY,
  home_account TEXT NOT NULL,
  home_app     TEXT NOT NULL,
  home_host    TEXT NOT NULL,
  created_at   INTEGER
);`)
	return err
}

const homeLinkCols = `id, COALESCE(serving_url, ''), COALESCE(tunnel_url, ''), COALESCE(token, ''),
  COALESCE(account, ''), COALESCE(apps_domain, ''), box_label, state, conn_gen, unlink_pending, rotate_pending, rotate_gen, COALESCE(created_at, 0)`

func scanHomeLink(scan func(...any) error) (*HomeLink, error) {
	var l HomeLink
	var gen, pending, rotating, rotateGen, created int64
	if err := scan(&l.ID, &l.ServingURL, &l.TunnelURL, &l.Token, &l.Account, &l.AppsDomain,
		&l.BoxLabel, &l.State, &gen, &pending, &rotating, &rotateGen, &created); err != nil {
		return nil, err
	}
	l.ConnGen = uint64(gen)
	l.RotateGen = uint64(rotateGen)
	l.UnlinkPending = pending != 0
	l.RotatePending = rotating != 0
	if created != 0 {
		l.CreatedAt = time.Unix(created, 0)
	}
	return &l, nil
}

// HomeLink returns the link this deployment holds, or nil when it is not
// linked. Fresh connection: the agent reads what the console wrote.
func (r *Registry) HomeLink() (*HomeLink, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "HomeLink"}, nil)
		return out.HomeLink, err
	}
	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	l, err := scanHomeLink(db.QueryRow(`SELECT ` + homeLinkCols + ` FROM home_link ORDER BY id LIMIT 1`).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return l, err
}

// PutHomeLink stores l as this deployment's one link. For the link already
// held (same ID) it rewrites the serving console's answer (serving URL,
// tunnel URL, token, account, apps domain) and keeps the claim, the state,
// conn_gen and created_at, so a rotation is a token change and nothing else.
// A different ID replaces the held link and clears the published set, in
// one transaction. It refuses a malformed link ID, an empty token, and a
// registry file other users can read (ErrCredentialFileReadable).
func (r *Registry) PutHomeLink(l HomeLink) error {
	switch {
	case !ValidLinkID(l.ID):
		return fmt.Errorf("registry: invalid link id %q", l.ID)
	case l.Token == "":
		return fmt.Errorf("registry: link %s: no token", l.ID)
	}
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "PutHomeLink", HomeLink: l}, nil)
		return err
	}
	if err := CheckCredentialFile(r.path); err != nil {
		return err
	}
	created := time.Now().Unix()
	if !l.CreatedAt.IsZero() {
		created = l.CreatedAt.Unix()
	}
	return r.inImmediateTx(func(tx txer) error {
		res, err := tx.Exec(`DELETE FROM home_link WHERE id <> ?`, l.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n > 0 {
			if _, err := tx.Exec(`DELETE FROM home_link_apps`); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`
INSERT INTO home_link (id, serving_url, tunnel_url, token, account, apps_domain, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  serving_url = excluded.serving_url, tunnel_url = excluded.tunnel_url, token = excluded.token,
  account = excluded.account, apps_domain = excluded.apps_domain`,
			l.ID, l.ServingURL, l.TunnelURL, l.Token, l.Account, l.AppsDomain, created)
		return err
	})
}

// DeleteHomeLink forgets the link and the published set, in one
// transaction. No link is no error.
func (r *Registry) DeleteHomeLink() error {
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "DeleteHomeLink"}, nil)
		return err
	}
	return r.inImmediateTx(func(tx txer) error {
		if _, err := tx.Exec(`DELETE FROM home_link_apps`); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM home_link`)
		return err
	})
}

// ClaimHomeLink makes label the box that dials the link, only while no box
// holds it (one conditional update), and reports whether label won. A
// second label, or no link, is false. An empty label is refused.
func (r *Registry) ClaimHomeLink(label string) (bool, error) {
	if label == "" {
		return false, errors.New("registry: claiming the home link needs a box label")
	}
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "ClaimHomeLink", Label: label}, nil)
		return out.Changed, err
	}
	res, err := r.sql.Exec(`UPDATE home_link SET box_label = ? WHERE box_label = ''`, label)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetHomeLinkState records the claiming agent's tunnel state: "connected",
// "reconnecting" or "". No link changes nothing. Not hashed by Fingerprint.
func (r *Registry) SetHomeLinkState(state string) error {
	switch state {
	case HomeLinkConnected, HomeLinkReconnecting, "":
	default:
		return fmt.Errorf("registry: home link state %q is not connected, reconnecting or empty", state)
	}
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "SetHomeLinkState", Status: state}, nil)
		return err
	}
	_, err := r.sql.Exec(`UPDATE home_link SET state = ?`, state)
	return err
}

// SetHomeLinkUnlinkPending records whether link id's serving-side unlink is
// pending (the serving console answered 202). Another ID, or no link,
// changes nothing. Not hashed by Fingerprint.
func (r *Registry) SetHomeLinkUnlinkPending(id string, pending bool) error {
	if !ValidLinkID(id) {
		return fmt.Errorf("registry: invalid link id %q", id)
	}
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "SetHomeLinkUnlinkPending", LinkID: id, On: pending}, nil)
		return err
	}
	v := 0
	if pending {
		v = 1
	}
	_, err := r.sql.Exec(`UPDATE home_link SET unlink_pending = ? WHERE id = ?`, v, id)
	return err
}

// RotateHomeLinkKey stores link id's rotated key and whether the rotation
// is still pending on the serving console (it answered the new key with
// "revocation":"pending": its registry may still accept the old one), and
// counts the rotation in rotate_gen: one UPDATE, so the new key is never
// saved without its pending flag, nor the flag without the key. Nothing
// else of the link changes. It refuses a malformed ID, an empty token and a
// registry file other users can read (ErrCredentialFileReadable, as
// PutHomeLink); another ID, or no link, is ErrHomeNotLinked. On any error
// nothing was written.
func (r *Registry) RotateHomeLinkKey(id, token string, pending bool) error {
	switch {
	case !ValidLinkID(id):
		return fmt.Errorf("registry: invalid link id %q", id)
	case token == "":
		return fmt.Errorf("registry: link %s: no token", id)
	}
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "RotateHomeLinkKey",
			HomeLink: HomeLink{ID: id, Token: token, RotatePending: pending}}, nil)
		return err
	}
	if err := CheckCredentialFile(r.path); err != nil {
		return err
	}
	v := 0
	if pending {
		v = 1
	}
	res, err := r.sql.Exec(`UPDATE home_link SET token = ?, rotate_pending = ?, rotate_gen = rotate_gen + 1
WHERE id = ? AND rotate_gen < ?`, token, v, id, int64(math.MaxInt64))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrHomeNotLinked
	}
	return nil
}

// ClearHomeLinkRotatePending clears link id's pending rotation only while
// gen is still its rotation (rotate_gen): the rotation the caller saw
// confirmed. A later rotation's flag, another ID or no link changes
// nothing; it reports whether the flag was cleared. Not hashed by
// Fingerprint.
func (r *Registry) ClearHomeLinkRotatePending(id string, gen uint64) (bool, error) {
	if !ValidLinkID(id) {
		return false, fmt.Errorf("registry: invalid link id %q", id)
	}
	if gen > math.MaxInt64 {
		return false, nil
	}
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "ClearHomeLinkRotatePending", LinkID: id, Seq: gen}, nil)
		return out.Changed, err
	}
	res, err := r.sql.Exec(`UPDATE home_link SET rotate_pending = 0 WHERE id = ? AND rotate_gen = ? AND rotate_pending <> 0`, id, int64(gen))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// HomeLinkApps returns the published set, ordered by name. Fresh
// connection.
func (r *Registry) HomeLinkApps() ([]HomeLinkApp, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "HomeLinkApps"}, nil)
		return out.HomeLinkApps, err
	}
	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name, home_account, home_app, home_host FROM home_link_apps ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HomeLinkApp
	for rows.Next() {
		var a HomeLinkApp
		if err := rows.Scan(&a.Name, &a.HomeAccount, &a.HomeApp, &a.HomeHost); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// HomeLinkAppByName returns the app published under name through link
// linkID, or nil when no app is published under it or this deployment no
// longer holds linkID. The home agent's link handler calls it on every
// request with the link ID its connection was dialed for, so a connection
// of a link that has been replaced (PutHomeLink of another ID, which clears
// the published set in the same transaction) never resolves the
// replacement's publications: the name and the link are read in one query.
// It reads over a fresh connection: an unpublish the console committed is
// seen by the next request, never a stale snapshot.
func (r *Registry) HomeLinkAppByName(linkID, name string) (*HomeLinkApp, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "HomeLinkAppByName", LinkID: linkID, Name: name}, nil)
		return out.HomeLinkApp, err
	}
	if !ValidLinkID(linkID) {
		return nil, nil
	}
	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var a HomeLinkApp
	err = db.QueryRow(`SELECT a.name, a.home_account, a.home_app, a.home_host FROM home_link_apps a
JOIN home_link l ON l.id = ? WHERE a.name = ?`, linkID, name).
		Scan(&a.Name, &a.HomeAccount, &a.HomeApp, &a.HomeHost)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// PutHomeLinkApp publishes a under a.Name. A new name is inserted. An
// existing name whose home account, app or host changes is rewritten and,
// in the same transaction, the link's conn_gen is incremented: requests
// already on the connection were admitted for the old target, so the agent
// replaces the connection. The same values again change nothing. It refuses
// an empty field, and a deployment with no link (ErrHomeNotLinked).
func (r *Registry) PutHomeLinkApp(a HomeLinkApp) error {
	if a.Name == "" || a.HomeAccount == "" || a.HomeApp == "" || a.HomeHost == "" {
		return fmt.Errorf("registry: home link app %+v: every field is required", a)
	}
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "PutHomeLinkApp", HomeLinkApp: a}, nil)
		return err
	}
	return r.inImmediateTx(func(tx txer) error {
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM home_link LIMIT 1`).Scan(&one); errors.Is(err, sql.ErrNoRows) {
			return ErrHomeNotLinked
		} else if err != nil {
			return err
		}
		var acct, app, host string
		err := tx.QueryRow(`SELECT home_account, home_app, home_host FROM home_link_apps WHERE name = ?`, a.Name).
			Scan(&acct, &app, &host)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.Exec(`INSERT INTO home_link_apps (name, home_account, home_app, home_host, created_at) VALUES (?, ?, ?, ?, ?)`,
				a.Name, a.HomeAccount, a.HomeApp, a.HomeHost, time.Now().Unix())
			return err
		case err != nil:
			return err
		case acct == a.HomeAccount && app == a.HomeApp && host == a.HomeHost:
			return nil
		}
		if _, err := tx.Exec(`UPDATE home_link_apps SET home_account = ?, home_app = ?, home_host = ? WHERE name = ?`,
			a.HomeAccount, a.HomeApp, a.HomeHost, a.Name); err != nil {
			return err
		}
		return bumpHomeLinkConnGen(tx)
	})
}

// DeleteHomeLinkApp unpublishes name and reports whether it was published.
// A deletion increments the link's conn_gen in the same transaction, so the
// agent replaces the connection and every stream open for the app ends.
func (r *Registry) DeleteHomeLinkApp(name string) (bool, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "DeleteHomeLinkApp", Name: name}, nil)
		return out.Changed, err
	}
	deleted := false
	err := r.inImmediateTx(func(tx txer) error {
		res, err := tx.Exec(`DELETE FROM home_link_apps WHERE name = ?`, name)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		deleted = true
		return bumpHomeLinkConnGen(tx)
	})
	return deleted, err
}

func bumpHomeLinkConnGen(tx txer) error {
	_, err := tx.Exec(`UPDATE home_link SET conn_gen = conn_gen + 1 WHERE conn_gen < ?`, int64(math.MaxInt64))
	return err
}

// fingerprintHomeLink folds home_link and home_link_apps into h, each under
// its own section marker written only when a row exists, so a registry that
// holds no link digests as it did before the tables existed. home_link
// hashes everything the agent's link loop acts on, conn_gen and the token's
// sha256 included (never the token itself); state, unlink_pending,
// rotate_pending, rotate_gen and created_at are not hashed: the agent
// writes state on every connect and disconnect, and the two pending flags
// and the rotation count are the home console's own bookkeeping.
func fingerprintHomeLink(db *sql.DB, h hash.Hash) error {
	rows, err := db.Query(`SELECT ` + homeLinkCols + ` FROM home_link ORDER BY id`)
	if err != nil {
		return err
	}
	marked := false
	for rows.Next() {
		l, err := scanHomeLink(rows.Scan)
		if err != nil {
			rows.Close()
			return err
		}
		if !marked {
			fmt.Fprint(h, "\x1dhome_link\x1e")
			marked = true
		}
		fmt.Fprintf(h, "%q\x1f%q\x1f%q\x1f%x\x1f%q\x1f%q\x1f%q\x1f%d\x1e", l.ID, l.ServingURL, l.TunnelURL,
			sha256.Sum256([]byte(l.Token)), l.Account, l.AppsDomain, l.BoxLabel, l.ConnGen)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	arows, err := db.Query(`SELECT name, home_account, home_app, home_host FROM home_link_apps ORDER BY name`)
	if err != nil {
		return err
	}
	defer arows.Close()
	marked = false
	for arows.Next() {
		var a HomeLinkApp
		if err := arows.Scan(&a.Name, &a.HomeAccount, &a.HomeApp, &a.HomeHost); err != nil {
			return err
		}
		if !marked {
			fmt.Fprint(h, "\x1dhome_link_apps\x1e")
			marked = true
		}
		fmt.Fprintf(h, "%q\x1f%q\x1f%q\x1f%q\x1e", a.Name, a.HomeAccount, a.HomeApp, a.HomeHost)
	}
	return arows.Err()
}
