package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"path/filepath"
)

// Platform aliases and the socket they copy (#338, #392).
//
// A platform row (Platform, the domains pass's <app>.<sqid>.<apps-domain>
// apex) has no process of its own: mintedRoute copies its source route's
// socket once, at mint time, and the edge dials that path. When the source
// instance's socket moves (the layout pass nests or un-nests it, a move
// lands it nested, `carlos add` re-adds it) an alias still naming the old
// path answers 502. So every registry door that moves a source's socket
// carries the same tenant's aliases with it, in the same transaction, and
// the agent's repair (internal/host, aliassocket.go) fixes aliases left
// stale before this existed.
//
// The one invariant every path here keeps: an alias is only ever pointed at
// a socket of a row of its own tenant, the same effective account and the
// same app. Another tenant's alias that names the same path stays put.

// layoutMaxInstanceID and layoutInstanceID are provision.MaxInstanceID and
// provision.InstanceID, which this package cannot import (provision imports
// it). TestLayoutSiblingIsProvisionsLayout in internal/provision pins the
// two together.
const layoutMaxInstanceID = 40

func layoutInstanceID(host string) string {
	if len(host) <= layoutMaxInstanceID {
		return host
	}
	sum := sha256.Sum256([]byte(host))
	return "_" + host[:22] + "-" + hex.EncodeToString(sum[:8])
}

// LayoutSibling is host's socket in the other layout, given a socket of
// host's in one of them: the nested <dir>/instances/<id>/app.sock for the
// flat <dir>/<host>.sock, and the reverse. Any other path (a foreign
// socket, another host's, a relative or unclean one) has no sibling: "".
// It derives from the path alone, so it holds for any socket directory.
func LayoutSibling(host, socket string) string {
	if host == "" || socket == "" || !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return ""
	}
	dir, base := filepath.Dir(socket), filepath.Base(socket)
	id := layoutInstanceID(host)
	// The nested shape first: for the host "app" its nested socket's base
	// name is also host+".sock" (Astra r1 P2).
	switch {
	case base == "app.sock" && filepath.Base(dir) == id && filepath.Base(filepath.Dir(dir)) == "instances":
		return filepath.Join(filepath.Dir(filepath.Dir(dir)), host+".sock")
	case base == host+".sock":
		return filepath.Join(dir, "instances", id, "app.sock")
	}
	return ""
}

// carriesAliases says whether src is a row whose aliases follow its socket:
// a non-platform, non-sidecar route of a named app with a socket.
func carriesAliases(src Route) bool {
	return !src.Platform && !src.IsSidecar() && src.App != "" && src.Socket != ""
}

// sameTenant compares two rows' tenants as Upsert does: effective account
// and app.
func sameTenant(a, b Route) bool {
	return a.App == b.App && EffectiveAccount(a.Account) == EffectiveAccount(b.Account)
}

// carryAliasesTx points every platform row of src's tenant that names one
// of olds at src's socket. It runs inside the transaction that moved src. A
// forward row neither carries aliases nor is carried as one (fleet public
// routes spec §4.2): a forward src is ErrForwardRow, and the statement never
// matches a forward row.
func carryAliasesTx(tx txer, src Route, olds ...string) error {
	if src.IsForward() {
		return ErrForwardRow
	}
	if !carriesAliases(src) {
		return nil
	}
	acct := EffectiveAccount(src.Account)
	for _, old := range olds {
		if old == "" || old == src.Socket {
			continue
		}
		res, err := tx.Exec(`UPDATE routes SET socket = ? WHERE platform = 1 AND kind <> 'forward' AND host != ? AND app = ? AND `+
			effectiveAccountSQL("account")+` = ? AND socket = ?`, src.Socket, src.Host, src.App, acct, old)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			log.Printf("registry: %d platform alias(es) of %s moved from %s to %s with it", n, src.Host, old, src.Socket)
		}
	}
	return nil
}

// inImmediateTx runs fn in one BEGIN IMMEDIATE transaction at the
// connection's usual synchronous level: inTx's form without FULL, for
// writes that were a single statement before they carried aliases.
func (r *Registry) inImmediateTx(fn func(tx txer) error) error {
	if r.remote != nil {
		return errRemoteMethod
	}
	tx, err := r.beginClaimTransaction(context.Background(), false)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// RepointPlatformSocket is the repair's door: it moves the platform row
// alias onto source's socket, in one transaction, only when
//   - alias is a platform row and source is not (and is no sidecar),
//   - both rows are one tenant's: the same effective account and app,
//   - alias names source's socket in the other layout (LayoutSibling), the
//     shape a nesting or un-nesting before #338 left behind.
//
// It reports whether it changed the row. An alias that already names
// source's socket, or anything else, is no change. A refusal is an error.
// Whether either socket exists is the caller's question: the registry does
// not look at the filesystem. The agent's own handle only, like the import
// journal's doors: root never repairs. Either row being a forward row is
// ErrForwardRow (fleet public routes spec §4.2).
func (r *Registry) RepointPlatformSocket(alias, source string) (bool, error) {
	changed := false
	err := r.inImmediateTx(func(tx txer) error {
		a, err := getRouteTx(tx, alias)
		if err != nil {
			return err
		}
		s, err := getRouteTx(tx, source)
		if err != nil {
			return err
		}
		switch {
		case a == nil || s == nil:
			return fmt.Errorf("registry: repoint %s onto %s: no such route", alias, source)
		case a.IsForward() || s.IsForward():
			return ErrForwardRow
		case !a.Platform:
			return fmt.Errorf("registry: repoint %s: not a platform alias", alias)
		case !carriesAliases(*s):
			return fmt.Errorf("registry: repoint %s onto %s: the source is not an app route with a socket", alias, source)
		case !sameTenant(*a, *s):
			return fmt.Errorf("registry: repoint %s onto %s: another account or app", alias, source)
		case a.Socket == s.Socket || a.Socket != LayoutSibling(s.Host, s.Socket):
			return nil
		}
		res, err := tx.Exec(`UPDATE routes SET socket = ? WHERE host = ? AND kind <> 'forward' AND platform = 1 AND socket = ?`, s.Socket, a.Host, a.Socket)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		changed = err == nil && n == 1
		return err
	})
	return changed, err
}
