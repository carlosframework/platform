package registry

import "context"

// AddPlatformRoute adds rt, a platform route copied from source, only while
// source still serves as the caller listed it and nothing is at rt's
// hostname. The one row it replaces is the platform's own canary address, by
// another for the same app and account: that one may have been put on another
// channel. It reports whether the row was written. A hostname in the import
// journal is the import's until it lets go, so nothing is added there or
// copied from there: the answer is ErrImportUnderway (#2117).
//
// It is for a pass that decides from a route list read earlier. Since then
// source may have become another account's, or moved, and somebody may have
// put a route at rt's hostname. An Upsert would copy an address that is no
// longer the app's, or write over that route. Nothing brings such a route
// back: its record's own pass takes the row that replaced it for its own.
func (r *Registry) AddPlatformRoute(rt, source Route) (bool, error) {
	if rt.IsForward() || source.IsForward() {
		return false, ErrForwardRow
	}
	added := false
	err := r.inImmediateTx(func(tx txer) error {
		// The transaction runs on no caller's context (inImmediateTx).
		for _, host := range []string{rt.Host, source.Host} {
			if err := noImportAt(context.Background(), tx, host); err != nil {
				return err
			}
		}
		cur, err := getRouteTx(tx, source.Host)
		if err != nil {
			return err
		}
		if cur == nil || !servesAs(*cur, source) {
			return nil
		}
		taken, err := getRouteTx(tx, rt.Host)
		if err != nil || taken != nil && !(ownCanary(*taken, rt.App, rt.Account) && ownCanary(rt, rt.App, rt.Account)) {
			return err
		}
		if err := upsertRoute(tx, rt, ""); err != nil {
			return err
		}
		added = true
		return nil
	})
	return added && err == nil, err
}

// ownCanary says whether rt is the platform's own canary address for this app
// in this account.
func ownCanary(rt Route, app, account string) bool {
	return !rt.IsForward() && rt.Platform && rt.Canary && rt.App == app && rt.Account == account
}

// servesAs says whether two rows of one host are the same app's, served from
// the same place: everything a platform route copies from its source, and
// whether the source may be copied at all.
func servesAs(a, b Route) bool {
	return a.Account == b.Account && a.App == b.App && a.Kind == b.Kind && a.Status == b.Status &&
		a.Socket == b.Socket && a.Addr == b.Addr && a.Backing == b.Backing &&
		a.Channel == b.Channel && a.Region == b.Region && a.Platform == b.Platform
}
