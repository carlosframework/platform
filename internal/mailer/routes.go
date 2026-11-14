package mailer

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// How long a route answer is kept: a route that is here stays here for
// 30 s; one that is not is asked again after 5 s, so a route that has just
// been minted is not refused for long.
const (
	routeHereTTL    = 30 * time.Second
	routeNotHereTTL = 5 * time.Second
)

type routeAnswer struct {
	here bool
	at   time.Time
}

type routeCache struct {
	mu      sync.Mutex
	answers map[[3]string]routeAnswer
}

// routeHere reports whether (acct, app, host) is a route of this box
// (design decision 4): its instance record, read from the bucket through
// provision.GetRecord (which refuses a body that disagrees with its key),
// is one BoxServesRecord admits for this box's scope. An absent record
// (a denied read included), a retired one, or a body that does not match
// its key is not here. Only a store error that is none of these is an
// error, for a 503.
func (m *Mailer) routeHere(ctx context.Context, acct, app, host string) (bool, error) {
	k := [3]string{acct, app, host}
	now := m.now()
	m.routes.mu.Lock()
	if a, ok := m.routes.answers[k]; ok {
		ttl := routeNotHereTTL
		if a.here {
			ttl = routeHereTTL
		}
		if now.Sub(a.at) < ttl {
			m.routes.mu.Unlock()
			return a.here, nil
		}
	}
	m.routes.mu.Unlock()

	here := false
	rec, err := provision.GetRecord(ctx, m.storeNow(), acct, app, host)
	switch {
	case err == nil:
		here = provision.BoxServesRecord(m.scope, *rec)
	case errors.Is(err, os.ErrNotExist):
	case errors.Is(err, provision.ErrRecordCorrupt):
		m.logf("mailer: instance record %s/%s/%s refused: %v", acct, app, host, err)
	default:
		return false, err
	}
	m.routes.mu.Lock()
	m.routes.answers[k] = routeAnswer{here: here, at: now}
	m.routes.mu.Unlock()
	return here, nil
}
