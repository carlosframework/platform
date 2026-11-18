package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// Linked deployments (spec 2026-11-10-linked-deployments-design.md §6.1,
// §6.2): a home deployment publishes apps through the hub over a tunnel
// channel of its own. The serving console writes the link's channel row
// (its token hash) and the publication's forward rows straight into the
// hub's registry, as it does for fleets; the hub's reload picks them up.

// LinkPlacementPrefix is the Region-column prefix of a forward row served
// over a link's channel: "link/<link id>", where a fleet row is
// "fleet/<fleet>". LinkPlacement is its one parser.
const LinkPlacementPrefix = "link/"

// linkIDRe: a link ID is 12 lowercase hex characters, minted from
// crypto/rand by the serving console.
var linkIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// ValidLinkID reports whether id is a well-formed link ID.
func ValidLinkID(id string) bool { return linkIDRe.MatchString(id) }

// LinkPlacement parses a Route.Region value as a link placement:
// "link/0123456789ab" -> ("0123456789ab", true). Anything else, a fleet
// placement or a malformed link ID included, is ("", false).
func LinkPlacement(region string) (linkID string, ok bool) {
	id, hasPrefix := strings.CutPrefix(region, LinkPlacementPrefix)
	if !hasPrefix || !ValidLinkID(id) {
		return "", false
	}
	return id, true
}

// linkChannelPrefix and linkChannelSuffix frame a link's channel name. The
// ':' is outside ValidTunnelName's alphabet, so no fleet name can begin a
// link channel name and no link channel name is "<fleet>/<label>".
const (
	linkChannelPrefix = "link:"
	linkChannelSuffix = "/home"
)

// LinkChannelName is the tunnel channel name a link dials as:
// "link:<link id>/home". It does not validate linkID.
func LinkChannelName(linkID string) string {
	return linkChannelPrefix + linkID + linkChannelSuffix
}

// LinkOfChannel is LinkChannelName's inverse: the link ID of a well-formed
// link channel name. Every fleet channel name ("<fleet>/<label>") is false.
func LinkOfChannel(name string) (linkID string, ok bool) {
	rest, hasPrefix := strings.CutPrefix(name, linkChannelPrefix)
	if !hasPrefix {
		return "", false
	}
	id, hasSuffix := strings.CutSuffix(rest, linkChannelSuffix)
	if !hasSuffix || !ValidLinkID(id) {
		return "", false
	}
	return id, true
}

// LinkChannel is one link's row in the hub registry's link_channels table.
// Status is "active" or "revoked"; revoked is terminal, and a revoked link
// ID is never reused. Generation orders the serving console's writes
// (PutLinkChannel). TokenHash is the sha256 hex of the link credential,
// never the credential itself.
type LinkChannel struct {
	LinkID, Account, TokenHash, Status string
	Generation                         uint64
	CreatedAt                          time.Time
}

// LinkSeen is a link's connection state as the hub last recorded it.
type LinkSeen struct {
	Connected bool
	At        time.Time
}

// ErrLinkInactive is PutForward's answer for a link-placed row when the
// link has no active channel owned by the row's account: never written,
// revoked, or another account's. Nothing is written. One of remoteErrors.
var ErrLinkInactive = errors.New("registry: the link is not active for this account")

// migrateLinks creates link_channels, additive like migrateFleets. The
// connected, seen_at and seq columns are the hub's connection record
// (SetLinkSeen); Fingerprint does not hash them.
func (r *Registry) migrateLinks() error {
	_, err := r.sql.Exec(`
CREATE TABLE IF NOT EXISTS link_channels (
  link_id    TEXT PRIMARY KEY,
  account    TEXT NOT NULL,
  token_hash TEXT NOT NULL,
  status     TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  generation INTEGER NOT NULL DEFAULT 0,
  connected  INTEGER NOT NULL DEFAULT 0,
  seen_at    INTEGER NOT NULL DEFAULT 0,
  seq        INTEGER NOT NULL DEFAULT 0
);`)
	return err
}

// pruneLinkForwardsSQL deletes the forward rows placed on one link (both
// arguments the link ID) that its channel no longer admits: the channel is
// missing or not active, or the row's account is not the channel's. Run in
// the transaction of every link_channels write, so no write can leave a row
// that PutForward would refuse.
const pruneLinkForwardsSQL = `
DELETE FROM routes
 WHERE kind = 'forward' AND region = 'link/' || ?
   AND NOT EXISTS (SELECT 1 FROM link_channels lc
                    WHERE lc.link_id = ? AND lc.status = 'active' AND lc.account = routes.account)`

// PutLinkChannel writes c, the serving console's view of one link, and
// reports whether it applied. One writer: only the serving console's
// channel sync calls it. It applies only when c.Generation is greater than
// the stored generation and the stored row is not revoked, so a stale or
// replayed write returns false and changes nothing. A new row applies at any
// generation. CreatedAt is kept from the stored row (now on a new row when
// c.CreatedAt is zero). In the same transaction it deletes the link's
// forward rows the written channel no longer admits (pruneLinkForwardsSQL).
// It refuses, before any write, a malformed link ID, a token hash that is
// not 64 lowercase hex characters, an empty account and a status other than
// "active" or "revoked".
func (r *Registry) PutLinkChannel(c LinkChannel) (applied bool, err error) {
	switch {
	case !ValidLinkID(c.LinkID):
		return false, fmt.Errorf("registry: invalid link id %q", c.LinkID)
	case c.Account == "":
		return false, fmt.Errorf("registry: link %s: no account", c.LinkID)
	case !validTokenHash(c.TokenHash):
		return false, fmt.Errorf("registry: link %s: token hash must be 64 lowercase hex characters", c.LinkID)
	case c.Status != "active" && c.Status != "revoked":
		return false, fmt.Errorf("registry: link %s: status %q is not active or revoked", c.LinkID, c.Status)
	case c.Generation > math.MaxInt64:
		return false, fmt.Errorf("registry: link %s: generation %d out of range", c.LinkID, c.Generation)
	}
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "PutLinkChannel", Link: c}, nil)
		return out.Changed, err
	}

	created := time.Now().Unix()
	if !c.CreatedAt.IsZero() {
		created = c.CreatedAt.Unix()
	}
	err = r.inImmediateTx(func(tx txer) error {
		res, err := tx.Exec(`
INSERT INTO link_channels (link_id, account, token_hash, status, created_at, generation)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(link_id) DO UPDATE SET
  account = excluded.account, token_hash = excluded.token_hash,
  status = excluded.status, generation = excluded.generation
WHERE link_channels.status <> 'revoked' AND excluded.generation > link_channels.generation`,
			c.LinkID, c.Account, c.TokenHash, c.Status, created, int64(c.Generation))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		applied = true
		_, err = tx.Exec(pruneLinkForwardsSQL, c.LinkID, c.LinkID)
		return err
	})
	return applied, err
}

// RevokeLinkChannel marks linkID's channel revoked and, in the same
// transaction, deletes every forward row placed on the link. An ID with no
// row is recorded revoked (account and hash empty), so a channel write that
// arrives after its own revocation is refused. It reports whether the link
// moved to revoked: false when it already was.
func (r *Registry) RevokeLinkChannel(linkID string) (bool, error) {
	if !ValidLinkID(linkID) {
		return false, fmt.Errorf("registry: invalid link id %q", linkID)
	}
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "RevokeLinkChannel", LinkID: linkID}, nil)
		return out.Changed, err
	}

	revoked := false
	err := r.inImmediateTx(func(tx txer) error {
		res, err := tx.Exec(`
INSERT INTO link_channels (link_id, account, token_hash, status, created_at)
VALUES (?, '', '', 'revoked', ?)
ON CONFLICT(link_id) DO UPDATE SET status = 'revoked'
WHERE link_channels.status <> 'revoked'`, linkID, time.Now().Unix())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		revoked = n > 0
		_, err = tx.Exec(`DELETE FROM routes WHERE kind = 'forward' AND region = 'link/' || ?`, linkID)
		return err
	})
	return revoked, err
}

// LinkChannelAuth returns every active link's token hash keyed by its
// channel name (LinkChannelName): the hub's auth table for a link dial-in,
// beside FleetChannelAuth. Fresh connection, for the same cross-process
// reason as FleetChannelAuth.
func (r *Registry) LinkChannelAuth() (map[string]string, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "LinkChannelAuth"}, nil)
		return out.StringMap, err
	}
	return r.activeLinkMap(`SELECT link_id, token_hash FROM link_channels WHERE status = 'active'`, LinkChannelName)
}

// LinkOwners returns every active link's owning account sqid keyed by link
// ID: what the hub judges a link-placed forward row by, as FleetOwners is
// for fleet rows. Never nil when err is nil.
func (r *Registry) LinkOwners() (map[string]string, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "LinkOwners"}, nil)
		return out.StringMap, err
	}
	return r.activeLinkMap(`SELECT link_id, account FROM link_channels WHERE status = 'active'`, func(id string) string { return id })
}

// activeLinkMap runs query (two string columns: the link ID and a value)
// over a fresh connection and folds it into a map keyed by key(link ID).
func (r *Registry) activeLinkMap(query string, key func(string) string) (map[string]string, error) {
	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var id, v string
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[key(id)] = v
	}
	return out, rows.Err()
}

// SetLinkSeen records a link connection's state. seq is the connection's
// registration sequence. A connect always applies and stores seq; a
// disconnect applies only while the stored seq is seq, so the close of an
// older connection never overwrites a re-register's newer connect. An
// unknown link ID changes nothing. Not hashed by Fingerprint.
func (r *Registry) SetLinkSeen(linkID string, seq uint64, connected bool, at time.Time) error {
	if !ValidLinkID(linkID) {
		return fmt.Errorf("registry: invalid link id %q", linkID)
	}
	if seq > math.MaxInt64 {
		return fmt.Errorf("registry: link %s: seq %d out of range", linkID, seq)
	}
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "SetLinkSeen", LinkID: linkID, Seq: seq, On: connected, SeenAt: at}, nil)
		return err
	}

	var seen int64
	if !at.IsZero() {
		seen = at.Unix()
	}
	var err error
	if connected {
		_, err = r.sql.Exec(`UPDATE link_channels SET connected = 1, seq = ?, seen_at = ? WHERE link_id = ?`, int64(seq), seen, linkID)
	} else {
		_, err = r.sql.Exec(`UPDATE link_channels SET connected = 0, seen_at = ? WHERE link_id = ? AND seq = ?`, seen, linkID, int64(seq))
	}
	return err
}

// ResetLinkSeen marks every link disconnected. The hub calls it at start:
// no connection outlives the process that held it.
func (r *Registry) ResetLinkSeen() error {
	if r.remote != nil {
		_, err := r.remote.call(context.Background(), remoteRequest{Method: "ResetLinkSeen"}, nil)
		return err
	}
	_, err := r.sql.Exec(`UPDATE link_channels SET connected = 0 WHERE connected <> 0`)
	return err
}

// LinkSeen returns every link's connection state keyed by link ID, revoked
// links included. Fresh connection.
func (r *Registry) LinkSeen() (map[string]LinkSeen, error) {
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "LinkSeen"}, nil)
		return out.LinkSeen, err
	}

	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT link_id, connected, seen_at FROM link_channels`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]LinkSeen)
	for rows.Next() {
		var id string
		var connected, at int64
		if err := rows.Scan(&id, &connected, &at); err != nil {
			return nil, err
		}
		s := LinkSeen{Connected: connected != 0}
		if at != 0 {
			s.At = time.Unix(at, 0)
		}
		out[id] = s
	}
	return out, rows.Err()
}

// LinkForwards returns every forward row placed on linkID, ordered by host.
// Unlink deletes from this list, not from the console's app rows. Fresh
// connection.
func (r *Registry) LinkForwards(linkID string) ([]Route, error) {
	if !ValidLinkID(linkID) {
		return nil, fmt.Errorf("registry: invalid link id %q", linkID)
	}
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "LinkForwards", LinkID: linkID}, nil)
		return out.Routes, err
	}

	db, err := r.freshFleetsConn()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT `+routeCols+` FROM routes WHERE kind = 'forward' AND region = ? ORDER BY host`, LinkPlacementPrefix+linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Route
	for rows.Next() {
		t, err := scanRoute(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteLinkForward deletes host's row only while it is a forward row placed
// exactly on linkID, in one statement, and reports whether it deleted one.
// It is the only door that deletes a link-placed row besides
// RevokeLinkChannel and the prune of a channel write; DeleteForward refuses
// them.
func (r *Registry) DeleteLinkForward(host, linkID string) (bool, error) {
	if !ValidLinkID(linkID) {
		return false, fmt.Errorf("registry: invalid link id %q", linkID)
	}
	if r.remote != nil {
		out, err := r.remote.call(context.Background(), remoteRequest{Method: "DeleteLinkForward", Host: host, LinkID: linkID}, nil)
		return out.Changed, err
	}

	res, err := r.sql.Exec(`DELETE FROM routes WHERE host = ? AND kind = 'forward' AND region = ?`, host, LinkPlacementPrefix+linkID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// forwardClass is the placement class PutForward keeps disjoint: a row
// placed on a link is its own class per link ("link/<id>"), and every other
// forward row is the fleet class. The prefix decides, not LinkPlacement, so
// a stored "link/..." value that does not parse is still never fleet.
func forwardClass(region string) string {
	if strings.HasPrefix(region, LinkPlacementPrefix) {
		return region
	}
	return "fleet"
}

// linkAdmits is nil when, inside tx, linkID has an active channel owned by
// account, and ErrLinkInactive when it has none.
func linkAdmits(tx txer, linkID, account string) error {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM link_channels WHERE link_id = ? AND status = 'active' AND account = ?`, linkID, account).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: link %s, account %q", ErrLinkInactive, linkID, account)
	}
	return err
}
