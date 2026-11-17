package console

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// lastSeenPaul is the fixture person's address: the one signInPaul signs in.
const lastSeenPaul = "paul@keymail.dev"

// lastSeenOf reads address's stored last_seen (Unix seconds); ok is false
// when there is no users row. Any other error fails the test.
func lastSeenOf(t *testing.T, fx *consoleFixture, address string) (seen int64, ok bool) {
	t.Helper()
	err := fx.st.db.QueryRow(`SELECT last_seen FROM users WHERE address = ?`, address).Scan(&seen)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read last_seen of %s: %v", address, err)
	}
	return seen, true
}

// expireSeen makes address's reserved hour an hour and a minute old, as if
// that much time had passed since the last write. moveBack also moves the
// stored last_seen back an hour, so the next write can be seen moving it
// (last_seen is whole seconds and the test runs inside one).
func expireSeen(t *testing.T, fx *consoleFixture, address string, moveBack bool) {
	t.Helper()
	fx.srv.seenMu.Lock()
	fx.srv.seen[address] = time.Now().Add(-61 * time.Minute)
	fx.srv.seenMu.Unlock()
	if moveBack {
		if _, err := fx.st.db.Exec(`UPDATE users SET last_seen = last_seen - 3600 WHERE address = ?`, address); err != nil {
			t.Fatal(err)
		}
	}
}

func getKass(t *testing.T, fx *consoleFixture, c *http.Client) int {
	t.Helper()
	status, _, _ := get(t, c, fx.u("/apps/kass"))
	return status
}

// TestLastSeenIsWrittenOncePerHour: signing in writes last_seen, browsing
// within the hour writes nothing more, and the first request after the hour
// writes again and moves it.
func TestLastSeenIsWrittenOncePerHour(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if n := fx.srv.lastSeenWrites.Load(); n != 1 {
		t.Fatalf("lastSeenWrites after sign-in = %d, want 1", n)
	}
	first, ok := lastSeenOf(t, fx, lastSeenPaul)
	if !ok || first == 0 {
		t.Fatalf("last_seen after sign-in = %d (row %v), want set", first, ok)
	}
	for i := 0; i < 10; i++ {
		if s := getKass(t, fx, c); s != http.StatusOK {
			t.Fatalf("GET /apps/kass = %d", s)
		}
	}
	if n := fx.srv.lastSeenWrites.Load(); n != 1 {
		t.Fatalf("lastSeenWrites after ten GETs = %d, want 1", n)
	}
	expireSeen(t, fx, lastSeenPaul, true)
	before, _ := lastSeenOf(t, fx, lastSeenPaul)
	if s := getKass(t, fx, c); s != http.StatusOK {
		t.Fatalf("GET /apps/kass = %d", s)
	}
	if n := fx.srv.lastSeenWrites.Load(); n != 2 {
		t.Fatalf("lastSeenWrites after the hour = %d, want 2", n)
	}
	if after, _ := lastSeenOf(t, fx, lastSeenPaul); after <= before {
		t.Fatalf("last_seen after the hour = %d, want past %d", after, before)
	}
}

// TestLastSeenReservationIsAtomic: once the hour has passed, a burst of
// requests (and a burst of direct calls) writes exactly once. Run with -race.
func TestLastSeenReservationIsAtomic(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	const n = 64

	expireSeen(t, fx, lastSeenPaul, false)
	base := fx.srv.lastSeenWrites.Load()
	start := make(chan struct{})
	var wg sync.WaitGroup
	statuses := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, err := c.Get(fx.u("/apps/kass"))
			if err != nil {
				return
			}
			res.Body.Close()
			statuses[i] = res.StatusCode
		}(i)
	}
	close(start)
	wg.Wait()
	for i, s := range statuses {
		if s != http.StatusOK {
			t.Fatalf("GET %d = %d", i, s)
		}
	}
	if got := fx.srv.lastSeenWrites.Load() - base; got != 1 {
		t.Fatalf("%d concurrent GETs after the hour wrote %d times, want 1", n, got)
	}

	expireSeen(t, fx, lastSeenPaul, false)
	base = fx.srv.lastSeenWrites.Load()
	now := time.Now()
	start = make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fx.srv.noteSeen(context.Background(), lastSeenPaul, now)
		}()
	}
	close(start)
	wg.Wait()
	if got := fx.srv.lastSeenWrites.Load() - base; got != 1 {
		t.Fatalf("%d concurrent noteSeen calls after the hour wrote %d times, want 1", n, got)
	}
}

// TestLastSeenFromTheCLI: a person's CLI token counts as being seen, through
// both a cliRoute door and a cliUser door; a service credential is not a
// person and writes nothing.
func TestLastSeenFromTheCLI(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := cliToken(t, fx, lastSeenPaul, "code-"+t.Name())

	for _, door := range []string{"/api/cli/apps", "/auth/cli/whoami"} {
		expireSeen(t, fx, lastSeenPaul, true)
		before, _ := lastSeenOf(t, fx, lastSeenPaul)
		base := fx.srv.lastSeenWrites.Load()
		if status, _ := getJSON(t, fx.ts.URL+door, tok); status != http.StatusOK {
			t.Fatalf("GET %s with Paul's CLI token = %d", door, status)
		}
		if got := fx.srv.lastSeenWrites.Load() - base; got != 1 {
			t.Fatalf("GET %s with Paul's CLI token wrote %d times, want 1", door, got)
		}
		if after, _ := lastSeenOf(t, fx, lastSeenPaul); after <= before {
			t.Fatalf("GET %s: last_seen = %d, want past %d", door, after, before)
		}
	}

	// A service credential: its request reaches the door (or is refused at
	// the person-only one) and writes nothing for anyone.
	svc := serviceToken(t, fx.st, OpsAccountID, "hub", "", svcrole.Publish)
	expireSeen(t, fx, lastSeenPaul, false)
	snapshot := func() map[string]int64 {
		rows, err := fx.st.db.Query(`SELECT address, last_seen FROM users`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]int64{}
		for rows.Next() {
			var a string
			var s int64
			if err := rows.Scan(&a, &s); err != nil {
				t.Fatal(err)
			}
			out[a] = s
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := snapshot()
	base := fx.srv.lastSeenWrites.Load()
	if status, _ := getJSON(t, fx.ts.URL+"/api/cli/apps", svc); status != http.StatusOK {
		t.Fatalf("GET /api/cli/apps with a publish credential = %d", status)
	}
	if status, _ := getJSON(t, fx.ts.URL+"/auth/cli/whoami", svc); status != http.StatusUnauthorized {
		t.Fatalf("GET /auth/cli/whoami with a service credential = %d, want 401", status)
	}
	if got := fx.srv.lastSeenWrites.Load() - base; got != 0 {
		t.Fatalf("service credential requests wrote %d times, want 0", got)
	}
	after := snapshot()
	if len(after) != len(before) {
		t.Fatalf("users rows %v after a service credential's requests, was %v", after, before)
	}
	for a, s := range before {
		if after[a] != s {
			t.Fatalf("%s last_seen moved %d -> %d on a service credential's request", a, s, after[a])
		}
	}
}

// TestLastSeenWithNoUserRowIsHarmless: a session whose person has no users
// row still answers as it does today; the write creates no row, and the
// hour stays reserved so the next request does not try again.
func TestLastSeenWithNoUserRowIsHarmless(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	want := getKass(t, fx, c)
	if _, err := fx.st.db.Exec(`DELETE FROM users WHERE address = ?`, lastSeenPaul); err != nil {
		t.Fatal(err)
	}
	fx.srv.seenMu.Lock()
	clear(fx.srv.seen)
	fx.srv.seenMu.Unlock()
	base := fx.srv.lastSeenWrites.Load()
	if got := getKass(t, fx, c); got != want {
		t.Fatalf("GET /apps/kass with no users row = %d, want %d as before", got, want)
	}
	if got := fx.srv.lastSeenWrites.Load() - base; got != 1 {
		t.Fatalf("lastSeenWrites = +%d, want +1", got)
	}
	// The page's own landing-spot upsert (SetLastAccount) has always made a
	// users row for a session without one, and it runs after the gate. The
	// touch ran first, against no row, so a row the page made carries no
	// last_seen. That upsert stays as it is (controller ruling 2026-10-26):
	// this test asserts last_seen 0 on that row, not that no row exists.
	if seen, ok := lastSeenOf(t, fx, lastSeenPaul); ok && seen != 0 {
		t.Fatalf("last_seen = %d on a row the touch found missing, want 0", seen)
	}
	if got := getKass(t, fx, c); got != want {
		t.Fatalf("second GET /apps/kass = %d, want %d", got, want)
	}
	if got := fx.srv.lastSeenWrites.Load() - base; got != 1 {
		t.Fatalf("lastSeenWrites after a second GET within the hour = +%d, want +1", got)
	}

	// The touch on its own, with no page after it, creates no users row.
	if _, err := fx.st.db.Exec(`DELETE FROM users WHERE address = ?`, lastSeenPaul); err != nil {
		t.Fatal(err)
	}
	expireSeen(t, fx, lastSeenPaul, false)
	fx.srv.noteSeen(context.Background(), lastSeenPaul, time.Now())
	if got := fx.srv.lastSeenWrites.Load() - base; got != 2 {
		t.Fatalf("lastSeenWrites after a direct noteSeen past the hour = +%d, want +2", got)
	}
	if _, ok := lastSeenOf(t, fx, lastSeenPaul); ok {
		t.Fatal("touching last_seen created a users row")
	}
}

// TestLastSeenFailedWriteKeepsTheHour: when the last_seen UPDATE fails, the
// request still answers, the failure is not retried on every request, and
// the hour stays reserved: the next request within it makes no new attempt.
func TestLastSeenFailedWriteKeepsTheHour(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	want := getKass(t, fx, c)
	// Expire the hour and move last_seen back first, so the next UPDATE
	// matches the row and reaches the trigger below.
	expireSeen(t, fx, lastSeenPaul, true)
	// Every write to users.last_seen now fails inside the database, the
	// same error path a locked or broken database takes.
	if _, err := fx.st.db.Exec(`CREATE TRIGGER lastseen_refused BEFORE UPDATE OF last_seen ON users
BEGIN SELECT RAISE(ABORT, 'test: last_seen refused'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.TouchLastSeen(context.Background(), lastSeenPaul, time.Now()); err == nil {
		t.Fatal("TouchLastSeen succeeded past the refusing trigger; the test would not exercise a failed write")
	}
	before, _ := lastSeenOf(t, fx, lastSeenPaul)
	base := fx.srv.lastSeenWrites.Load()
	if got := getKass(t, fx, c); got != want {
		t.Fatalf("GET /apps/kass with a failing last_seen write = %d, want %d", got, want)
	}
	if got := fx.srv.lastSeenWrites.Load() - base; got != 1 {
		t.Fatalf("lastSeenWrites after the hour = +%d, want +1", got)
	}
	if after, _ := lastSeenOf(t, fx, lastSeenPaul); after != before {
		t.Fatalf("last_seen moved %d -> %d through a failing write", before, after)
	}
	if got := getKass(t, fx, c); got != want {
		t.Fatalf("second GET /apps/kass = %d, want %d", got, want)
	}
	if got := fx.srv.lastSeenWrites.Load() - base; got != 1 {
		t.Fatalf("lastSeenWrites after a second GET within the hour = +%d, want +1 (the failed write's reservation kept)", got)
	}
}

// rollSeen puts the console where a roll leaves it: a fresh process holds no
// reservation, and the stored last_seen is the column's default for address.
func rollSeen(t *testing.T, fx *consoleFixture, address string) {
	t.Helper()
	fx.srv.seenMu.Lock()
	clear(fx.srv.seen)
	fx.srv.seenMu.Unlock()
	if _, err := fx.st.db.Exec(`UPDATE users SET last_seen = 0 WHERE address = ?`, address); err != nil {
		t.Fatal(err)
	}
}

// TestLastSeenAfterARollThroughTheRealRoutes is the flagship report's
// witness (People showed "not yet" for a person who had used ship, promote
// and run since the roll): through the console's own wiring, a person's CLI
// token on the deploy doors and a browser session on an app page and on
// People each set users.last_seen on a console that has just started.
func TestLastSeenAfterARollThroughTheRealRoutes(t *testing.T) {
	fx := newConsoleFixture(t)
	shipVersion(t, fx, "kass", "v3")
	seedChannel(t, fx, "kass", "beta", "v3")
	tok := cliToken(t, fx, lastSeenPaul, "code-"+t.Name())

	for _, door := range []string{
		"/api/cli/apps/" + fx.sqid + "/kass/channels",
		"/api/cli/apps/" + fx.sqid + "/kass/releases",
		"/api/cli/apps",
	} {
		rollSeen(t, fx, lastSeenPaul)
		if status, out := getJSON(t, fx.ts.URL+door, tok); status != http.StatusOK {
			t.Fatalf("GET %s with Paul's CLI token = %d %v", door, status, out)
		}
		if seen, _ := lastSeenOf(t, fx, lastSeenPaul); seen == 0 {
			t.Fatalf("GET %s with Paul's CLI token left last_seen 0", door)
		}
	}

	// A promote: the deploy door's POST.
	rollSeen(t, fx, lastSeenPaul)
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/promote",
		map[string]string{"channel": "canary/x", "version": "v3"}, tok)
	if status != http.StatusOK {
		t.Fatalf("POST promote with Paul's CLI token = %d %v", status, out)
	}
	if seen, _ := lastSeenOf(t, fx, lastSeenPaul); seen == 0 {
		t.Fatal("POST promote with Paul's CLI token left last_seen 0")
	}

	browser := signInPaul(t, fx)
	if err := fx.st.SetOperator(lastSeenPaul, true); err != nil {
		t.Fatal(err)
	}
	for _, page := range []string{"/apps/kass", "/fleet/people"} {
		rollSeen(t, fx, lastSeenPaul)
		u := fx.ts.URL + page
		if !strings.HasPrefix(page, "/fleet") {
			u = fx.u(page)
		}
		status, _, body := get(t, browser, u)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d", page, status)
		}
		if seen, _ := lastSeenOf(t, fx, lastSeenPaul); seen == 0 {
			t.Fatalf("GET %s in a browser session left last_seen 0", page)
		}
		if page == "/fleet/people" && strings.Contains(body, ">not yet<") {
			t.Fatalf("People shows the viewer as not yet seen:\n%s", body)
		}
	}
}

// TestLastSeenOnTheGatedStore: with CARLOS_HOST_CLAIM on, the database
// opens gated (OpenGated) and users is a NonApp table; the gate does not
// refuse the last-seen write on either path.
func TestLastSeenOnTheGatedStore(t *testing.T) {
	cx := newClaimCase(t)
	if !cx.srv.cfg.HostClaim {
		t.Fatal("the claim console is not enabled")
	}
	addr := lastSeenPaul
	for name, do := range map[string]func(){
		"a CLI token": func() { cx.apiReply(t, http.MethodGet, "/api/cli/apps", "") },
		"a session":   func() { cx.pageReply(t, "/settings") },
	} {
		rollSeen(t, cx.consoleFixture, addr)
		do()
		if seen, ok := lastSeenOf(t, cx.consoleFixture, addr); !ok || seen == 0 {
			t.Errorf("%s on the gated store left last_seen %d (row %v)", name, seen, ok)
		}
	}
}
