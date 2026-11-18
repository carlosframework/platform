package console

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// TestCancelledRequestLeavesTheConnectionQueue: the console store has one
// SQLite connection, so a query with no context waits for it however long
// the client that asked has been gone. Each signed-in door below is sent
// while something else holds that connection; once the request is queued
// for it, the client goes away. The request must give up its place and
// return while the connection is still held, without the page's queries
// running.
//
// A case with pauseAt is held up further in: the connection is taken only
// once the request reaches that query (pauseDB), so the request is past
// its bearer lookup and queued at the later one when the client goes.
//
// The wait is on the pool's own counter (the request is queued once
// WaitCount moves), on pauseDB's signal and on the handler returning; the
// timer only bounds a failure.
func TestCancelledRequestLeavesTheConnectionQueue(t *testing.T) {
	fx := newConsoleFixture(t)
	const person = "paul@keymail.dev"
	session, err := fx.st.CreateSession(person, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	token := mintHostClaimToken(t, fx.st, person)
	service := serviceToken(t, fx.st, OpsAccountID, "ci", "kass", svcrole.Publish)
	cookie := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session}) }
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
	serviceBearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+service) }
	for _, c := range []struct {
		name, path string
		auth       func(*http.Request)
		pauseAt    string
	}{
		{"app list", fx.path("/"), cookie, ""},
		{"app page", fx.path("/apps/kass"), cookie, ""},
		{"instances", fx.path("/apps/kass/instances"), cookie, ""},
		{"cli door", "/api/cli/apps", bearer, ""},
		{"cli door, service credential", "/api/cli/apps", serviceBearer, ""},
		// serviceBinding's account read, after the bearer resolved.
		{"cli door, service binding", "/api/cli/apps", serviceBearer, "FROM accounts WHERE id = ?"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The door answers this caller when nothing is in its way.
			req := httptest.NewRequest(http.MethodGet, c.path, nil)
			c.auth(req)
			rec := httptest.NewRecorder()
			fx.srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kass") {
				t.Fatalf("GET %s = %d with the connection free, want 200 naming kass:\n%s", c.path, rec.Code, rec.Body)
			}

			var held *sql.Conn
			released := false
			release := func() {
				if held != nil && !released {
					released = true
					held.Close()
				}
			}
			defer release()
			hold := func() {
				var err error
				if held, err = fx.st.rawPool.Conn(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			var pause *pauseDB
			if c.pauseAt != "" {
				pause = &pauseDB{sqlHandle: fx.st.db, at: c.pauseAt, reached: make(chan struct{}), proceed: make(chan struct{})}
				fx.st.db = pause
				defer func() { fx.st.db = pause.sqlHandle }()
			} else {
				hold()
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req = httptest.NewRequest(http.MethodGet, c.path, nil).WithContext(ctx)
			c.auth(req)
			rec = httptest.NewRecorder()
			waits := fx.st.rawPool.Stats().WaitCount
			done := make(chan struct{})
			go func() {
				defer close(done)
				fx.srv.ServeHTTP(rec, req)
			}()
			bound := time.After(10 * time.Second)
			if pause != nil {
				select {
				case <-pause.reached:
				case <-done:
					t.Fatalf("GET %s returned %d before it reached %q", c.path, rec.Code, c.pauseAt)
				case <-bound:
					t.Fatalf("GET %s never reached %q", c.path, c.pauseAt)
				}
				hold()
				waits = fx.st.rawPool.Stats().WaitCount
				close(pause.proceed)
			}
			for fx.st.rawPool.Stats().WaitCount == waits {
				select {
				case <-done:
					t.Fatalf("GET %s returned %d before it queued for the connection", c.path, rec.Code)
				case <-bound:
					t.Fatalf("GET %s never queued for the connection", c.path)
				default:
					runtime.Gosched()
				}
			}
			cancel()
			select {
			case <-done:
			case <-bound:
				release()
				<-done
				t.Fatalf("GET %s kept its place behind the held connection after the client went away", c.path)
			}
			if released {
				t.Fatal("the held connection was let go before the request returned")
			}
			// It gave up at the query it was queued at: the session or
			// bearer lookup reads as signed out, the service binding as no
			// binding, and nothing of the page was served.
			if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "kass") {
				t.Fatalf("GET %s served the page after the client went away:\n%s", c.path, rec.Body)
			}
		})
	}
}

// TestSignedInPagesQueryUnderTheRequestContext runs the doors above with
// the store's handle wrapped, and fails any query a door makes with no
// context, or under one that is not the request's (context.Background()
// where the request's was in reach). Plans are on and the fixture account
// is not exempt, so the plan banner's reads run too.
func TestSignedInPagesQueryUnderTheRequestContext(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	fx.st.planExemptID = 0
	const person = "paul@keymail.dev"
	session, err := fx.st.CreateSession(person, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	token := mintHostClaimToken(t, fx.st, person)
	service := serviceToken(t, fx.st, OpsAccountID, "ci", "kass", svcrole.Publish)
	check := &requestCtxDB{sqlHandle: fx.st.db}
	fx.st.db = check
	t.Cleanup(func() { fx.st.db = check.sqlHandle })
	for _, c := range []struct {
		name, path, auth string
	}{
		{"landing", "/", session},
		{"app list", fx.path("/"), session},
		{"app page", fx.path("/apps/kass"), session},
		{"instances", fx.path("/apps/kass/instances"), session},
		{"cli door", "/api/cli/apps", "Bearer " + token},
		{"cli door, service credential", "/api/cli/apps", "Bearer " + service},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), requestCtxMark{}, c.path)
			req := httptest.NewRequest(http.MethodGet, c.path, nil).WithContext(ctx)
			if strings.HasPrefix(c.auth, "Bearer ") {
				req.Header.Set("Authorization", c.auth)
			} else {
				req.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.auth})
			}
			check.reset()
			rec := httptest.NewRecorder()
			fx.srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusFound {
				t.Fatalf("GET %s = %d:\n%s", c.path, rec.Code, rec.Body)
			}
			queries, bad := check.result()
			if queries == 0 {
				t.Fatalf("GET %s made no queries through the store; the check saw nothing", c.path)
			}
			for _, b := range bad {
				t.Errorf("GET %s: %s", c.path, b)
			}
		})
	}
}

// requestCtxMark marks a test request's context.
type requestCtxMark struct{}

// requestCtxDB is the store's handle with every call checked: a method
// with no context, or a context without requestCtxMark, is recorded.
type requestCtxDB struct {
	sqlHandle
	mu      sync.Mutex
	queries int
	bad     []string
}

func (d *requestCtxDB) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.queries, d.bad = 0, nil
}

func (d *requestCtxDB) result() (int, []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.queries, append([]string(nil), d.bad...)
}

func (d *requestCtxDB) note(ctx context.Context, method, query string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.queries++
	q := strings.Join(strings.Fields(query), " ")
	if len(q) > 90 {
		q = q[:90] + "..."
	}
	switch {
	case ctx == nil:
		d.bad = append(d.bad, method+" with no context: "+q)
	case ctx.Value(requestCtxMark{}) == nil:
		d.bad = append(d.bad, method+" under a context that is not the request's: "+q)
	}
}

func (d *requestCtxDB) Exec(query string, args ...any) (sql.Result, error) {
	//lint:ignore SA1012 nil is how note records a call made with no context
	d.note(nil, "Exec", query)
	return d.sqlHandle.Exec(query, args...)
}

func (d *requestCtxDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	d.note(ctx, "ExecContext", query)
	return d.sqlHandle.ExecContext(ctx, query, args...)
}

func (d *requestCtxDB) Query(query string, args ...any) (*sql.Rows, error) {
	//lint:ignore SA1012 nil is how note records a call made with no context
	d.note(nil, "Query", query)
	return d.sqlHandle.Query(query, args...)
}

func (d *requestCtxDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	d.note(ctx, "QueryContext", query)
	return d.sqlHandle.QueryContext(ctx, query, args...)
}

func (d *requestCtxDB) QueryRow(query string, args ...any) *sql.Row {
	//lint:ignore SA1012 nil is how note records a call made with no context
	d.note(nil, "QueryRow", query)
	return d.sqlHandle.QueryRow(query, args...)
}

func (d *requestCtxDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	d.note(ctx, "QueryRowContext", query)
	return d.sqlHandle.QueryRowContext(ctx, query, args...)
}

func (d *requestCtxDB) Begin() (*sql.Tx, error) {
	//lint:ignore SA1012 nil is how note records a call made with no context
	d.note(nil, "Begin", "")
	return d.sqlHandle.Begin()
}

func (d *requestCtxDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	d.note(ctx, "BeginTx", "")
	return d.sqlHandle.BeginTx(ctx, opts)
}

func (d *requestCtxDB) Prepare(query string) (*sql.Stmt, error) {
	//lint:ignore SA1012 nil is how note records a call made with no context
	d.note(nil, "Prepare", query)
	return d.sqlHandle.Prepare(query)
}

func (d *requestCtxDB) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	d.note(ctx, "PrepareContext", query)
	return d.sqlHandle.PrepareContext(ctx, query)
}

// pauseDB holds up the first query containing at: it says so on reached
// and goes on to the store only once proceed is closed.
type pauseDB struct {
	sqlHandle
	at               string
	once             sync.Once
	reached, proceed chan struct{}
}

func (d *pauseDB) wait(query string) {
	if strings.Contains(query, d.at) {
		d.once.Do(func() {
			close(d.reached)
			<-d.proceed
		})
	}
}

func (d *pauseDB) QueryRow(query string, args ...any) *sql.Row {
	d.wait(query)
	return d.sqlHandle.QueryRow(query, args...)
}

func (d *pauseDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	d.wait(query)
	return d.sqlHandle.QueryRowContext(ctx, query, args...)
}
