package console

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/appicon"
	"github.com/carlosframework/platform/internal/release"
)

// Finding an app's icon on its own site. A page that has just read an app's
// copies (the app list, the Overview, Check again) says which version they
// serve and where, and the worker looks there once for each version. Nothing
// else starts a look, so finding icons reads nothing from storage of its own,
// an app nobody opens is not looked at, and no page waits.
//
// A look goes only to an app last said to be awake within iconFresh. Nothing
// can ask an address without waking what is behind it, so an app that fell
// asleep since then is woken by its look, once for a version.

const (
	// iconLooksQueued is how many looks may wait. A page drops what does not
	// fit, and the next page asks again.
	iconLooksQueued = 64
	// iconFresh is how long after an app was said to be awake it may be asked.
	iconFresh = 2 * time.Minute
	// iconLookTimeout is one app's whole look, and iconFetchTimeout one
	// request of it.
	iconLookTimeout  = 40 * time.Second
	iconFetchTimeout = 5 * time.Second
	// iconSettle is how long after a static site's release its addresses are
	// taken to serve it.
	iconSettle = 2 * time.Minute
)

// iconRetries is how long after each failed look at a version the next may
// be. After the last the version is left alone.
var iconRetries = []time.Duration{10 * time.Minute, time.Hour}

// iconSite is where an app's front page can be read, the version it serves
// and until when that is worth asking. The zero iconSite is nowhere.
type iconSite struct {
	host, version string
	until         time.Time
}

// iconSiteOf is an address that answers for the app's live version: one with
// every copy awake on it, or a static site's. Behind a password or a sign-in
// there is nothing to read.
func iconSiteOf(v *AppView, acct string, tallies map[string]*copyTally, r copyReadings, now time.Time) iconSite {
	live := v.liveChannel()
	c, t := v.channel(live), tallies[live]
	if c.Err != "" || c.Version == "" || c.held(now) || t == nil {
		return iconSite{}
	}
	static := t.Served > 0 && t.Total() == 0 && !t.Blind && now.Sub(c.PromotedAt) >= iconSettle
	if !static && !t.serves(c.Version) {
		return iconSite{}
	}
	for _, rt := range v.Routes {
		if !rt.serves(acct, live) || rt.Gated {
			continue
		}
		host := shownHost(rt.Host, rt.PublicHost)
		site := iconSite{host, c.Version, now.Add(iconFresh)}
		if static {
			if rt.Kind == "static" && rt.Status != "failed" {
				return site
			}
			continue
		}
		if rt.Kind == "sidecar" || !slices.Contains(t.UpHosts, host) {
			continue
		}
		if rt.Hibernate {
			site.until = r.awakeAt(rt, now).Add(iconFresh)
		}
		if now.Before(site.until) {
			return site
		}
	}
	return iconSite{}
}

// serves is whether the route is one of acct's own on channel.
func (rt RouteView) serves(acct, channel string) bool {
	ch := rt.Channel
	if ch == "" {
		ch = release.RungStable
	}
	return rt.Account == acct && !rt.Platform && ch == channel
}

// mayHaveIcon is whether the account's app has an address icons are looked
// for at, or has nothing running yet and may get one.
func (v *AppView) mayHaveIcon(acct string) bool {
	some, live := false, v.liveChannel()
	for _, rt := range v.Routes {
		if rt.serves(acct, live) && rt.Kind != "sidecar" && !rt.Gated {
			return true
		}
		some = some || rt.Account == acct && !rt.Platform
	}
	return !some
}

// awakeAt is when a copy that counts as up was last said to be.
func (r copyReadings) awakeAt(rt RouteView, now time.Time) time.Time {
	if _, live := r.copies[rt.Host]; live {
		return now
	}
	at := r.seen[rt.Host]
	if rt.boxAwake && rt.boxAt.After(at) {
		at = rt.boxAt
	}
	return at
}

// iconLook is one app for the worker.
type iconLook struct {
	acct          int64
	app, lifetime string
	site          iconSite
}

// queueIconLook has the worker look at site for the icon of the account's
// app, if one is owed and the queue has room. i must have been read before
// site was: then its lifetime is never that of an app which took the name
// from the one site belongs to (startIconLook checks the other way round).
func (s *Server) queueIconLook(acct *Account, app string, i AppIcon, site iconSite) {
	if i.Lifetime == "" || i.Source == iconSet || site.host == "" || !s.findsIcons() || !i.looked.owes(site.version, s.now()) {
		return
	}
	select {
	case s.iconLooks <- iconLook{acct.ID, app, i.Lifetime, site}:
	default:
	}
}

// findsIcons is whether this console looks for icons. A host-claim console,
// which may be one of several, does not.
func (s *Server) findsIcons() bool { return !s.cfg.HostClaim }

// StartIconFinder looks for apps' icons one at a time until ctx is done.
func (s *Server) StartIconFinder(ctx context.Context) {
	if !s.findsIcons() {
		log.Printf("console: %s: off on a host-claim console", jobLabels["IconFinder"])
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case l := <-s.iconLooks:
			if time.Now().After(l.site.until) {
				continue
			}
			_ = s.jobs.Run(ctx, "IconFinder", func(ctx context.Context) error { return s.findIcon(ctx, l, time.Now()) })
		}
	}
}

// findIcon looks once, if this version is still owed a look. A site with no
// icon is not the console's failure: only a database error is returned.
func (s *Server) findIcon(ctx context.Context, l iconLook, now time.Time) error {
	// No request is made after until, the first or a later one, and a look
	// that is too late to begin is not counted.
	until := time.Now().Add(iconLookTimeout)
	if l.site.until.Before(until) {
		until = l.site.until
	}
	fctx, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	owed, err := s.store.startIconLook(fctx, l, now)
	if fctx.Err() != nil {
		return nil
	}
	if err != nil || !owed {
		return err
	}
	png, from, err := appicon.Find(fctx, s.iconHTTP, l.site.host, s.iconPNG)
	if err != nil {
		return nil // tried again later, or left until the next version
	}
	return s.store.foundIcon(ctx, l, png, from, now)
}

// newIconHTTPClient is the client icons are looked for with: public
// addresses only, checked as each connection is made.
func newIconHTTPClient() *http.Client { return newGuardedHTTPClient(refusedAddr, iconFetchTimeout) }

// iconLooked is the last look at an app. tries is how many have failed at
// version, 0 once its icon was found. version is "" when Check again owes one
// whatever was found. foundVersion is the version the found icon came from.
type iconLooked struct {
	version      string
	tries        int
	at           time.Time
	foundVersion string
}

// owes is whether version may be looked at now.
func (l iconLooked) owes(version string, now time.Time) bool {
	if l.version != version {
		// Rolled back to the version the icon is from, it is there already.
		return l.version == "" || l.foundVersion != version
	}
	return l.tries > 0 && l.tries <= len(iconRetries) && now.Sub(l.at) >= iconRetries[l.tries-1]
}

// migrateIconLooks creates the table of last looks, keyed by app lifetime as
// app_icons is and forgotten with it. found_at and found_version are where
// the icon that was found came from; a later look that finds none keeps them,
// as it keeps the icon.
func (s *Store) migrateIconLooks() error {
	_, err := s.db.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS app_icon_looks (
  lifetime      TEXT PRIMARY KEY,
  version       TEXT NOT NULL,
  tries         INTEGER NOT NULL,
  at            INTEGER NOT NULL,
  found_at      TEXT NOT NULL DEFAULT '',
  found_version TEXT NOT NULL DEFAULT ''
);`)
	return err
}

// startIconLook counts a look and is true, unless none is owed: the app is
// gone, a demo or another account's, has another name now, has an icon set
// by hand, or was looked at enough.
func (s *Store) startIconLook(ctx context.Context, look iconLook, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var l iconLooked
	var at int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(l.version, ''), COALESCE(l.tries, 0), COALESCE(l.at, 0), COALESCE(l.found_version, '')
FROM apps a LEFT JOIN app_icon_looks l ON l.lifetime = a.lifetime
WHERE a.account_id = ? AND a.app = ? AND a.lifetime = ? AND a.lifetime != '' AND a.deleted_at = 0 AND a.demo_id = ''
AND NOT EXISTS (SELECT 1 FROM app_icons i WHERE i.lifetime = a.lifetime AND i.source = ?)`,
		look.acct, look.app, look.lifetime, iconSet).Scan(&l.version, &l.tries, &at, &l.foundVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	l.at = time.Unix(at, 0)
	if !l.owes(look.site.version, now) {
		return false, nil
	}
	if l.version != look.site.version {
		l.tries = 0
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO app_icon_looks (lifetime, version, tries, at) VALUES (?, ?, ?, ?)
ON CONFLICT (lifetime) DO UPDATE SET version = excluded.version, tries = excluded.tries, at = excluded.at`,
		look.lifetime, look.site.version, l.tries+1, now.Unix()); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// foundIcon stores the icon a look found at from, and that it did. An app
// that went or moved while it was looked at keeps nothing.
func (s *Store) foundIcon(ctx context.Context, look iconLook, png []byte, from string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := putAppIcon(ctx, tx, look.acct, look.lifetime, iconFound, png, now); err != nil {
		if errors.Is(err, errAppLifetimeNone) {
			return nil
		}
		return err
	}
	// Check again may have been pressed meanwhile: it is owed all the same.
	if _, err := tx.ExecContext(ctx, `UPDATE app_icon_looks SET found_at = ?, found_version = ?,
tries = CASE WHEN version = ? THEN 0 ELSE tries END WHERE lifetime = ?`, from, look.site.version, look.site.version, look.lifetime); err != nil {
		return err
	}
	return tx.Commit()
}

// oweIconLook has the app looked at again whatever was found before.
func (s *Store) oweIconLook(ctx context.Context, lifetime string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE app_icon_looks SET version = '' WHERE lifetime = ?`, lifetime)
	return err
}

// lookAgain is Check again: the app's next look is owed now, and queued if its
// copies say it can be made. A sleeping app's is made when it is next seen
// awake. For an app that has nowhere to look it changes nothing and is false.
func (s *Server) lookAgain(ctx context.Context, by iconSender) (bool, error) {
	app, err := s.store.appNameNow(ctx, by.acct.ID, by.adm.life)
	if err == nil && app == "" {
		err = errSettingAppGone
	}
	if err != nil {
		return false, err
	}
	views, err := s.assembleAppsNamed(ctx, by.acct.Sqid, by.acct.Name, []string{app})
	if err != nil || len(views) != 1 || !views[0].mayHaveIcon(by.acct.Sqid) {
		return false, err
	}
	if err := s.store.oweIconLook(ctx, by.adm.life); err != nil {
		return false, err
	}
	v, read := &views[0], s.readCopies(ctx, by.acct, views, copyReadTimeout)()
	site := iconSiteOf(v, by.acct.Sqid, tallyCopies(v, by.acct.Sqid, read), read, s.now())
	s.queueIconLook(by.acct, app, AppIcon{Lifetime: by.adm.life}, site)
	return true, nil
}
