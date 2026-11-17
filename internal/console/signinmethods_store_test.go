package console

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSignInMethodsBackfill(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1700000000, 0)
	for _, address := range []string{"a@x.test", "b@x.test", "c@x.test", "d@x.test"} {
		if _, err := s.EnsureUser(address, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetGrantToken("a@x.test", "grant", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO sessions (token_hash, address, created_at, expires_at, method)
VALUES ('email-session', 'b@x.test', ?, ?, 'email')`, now.Unix(), now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSession("d@x.test", "", now); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	for address, kind := range map[string]string{
		"a@x.test": "keymail", "b@x.test": "email", "c@x.test": "email", "d@x.test": "keymail",
	} {
		methods, err := s.SignInMethodsFor(address)
		if err != nil || len(methods) != 1 {
			t.Fatalf("SignInMethodsFor(%q) = %v, %v", address, methods, err)
		}
		m := methods[0]
		if m.Kind != kind || m.Subject != address || m.Address != address || !m.AddedAt.Equal(now) || !m.LastUsedAt.IsZero() {
			t.Errorf("backfill %q = %+v", address, m)
		}
	}
}

func TestSignInMethodsBackfillIdempotent(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1700000000, 0)
	if _, err := s.EnsureUser("a@x.test", now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := migrateSignInMethods(s.db); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE sign_in_methods SET last_used_at = ?`, now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := migrateSignInMethods(s.db); err != nil {
		t.Fatal(err)
	}
	methods, err := s.SignInMethodsFor("a@x.test")
	if err != nil || len(methods) != 1 || !methods[0].LastUsedAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("after repeated migration = %v, %v", methods, err)
	}
	assertSignInCounts(t, s, 1, 1)
}

func TestResolveSignInCreatesPerson(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1700000000, 0)
	m, created, err := s.ResolveSignIn("email", "new@x.test", now)
	if err != nil || !created || m.Address != "new@x.test" || m.Subject != "new@x.test" || m.Kind != "email" || m.ID == 0 || !m.AddedAt.Equal(now) || !m.LastUsedAt.Equal(now) {
		t.Fatalf("first ResolveSignIn = %+v, %v, %v", m, created, err)
	}
	assertSignInCounts(t, s, 1, 1)
	next := now.Add(time.Hour)
	second, created, err := s.ResolveSignIn("email", "new@x.test", next)
	if err != nil || created || second.ID != m.ID || !second.AddedAt.Equal(now) || !second.LastUsedAt.Equal(next) {
		t.Fatalf("second ResolveSignIn = %+v, %v, %v", second, created, err)
	}
	stored, found, err := s.LookupSignIn("email", "new@x.test")
	if err != nil || !found || stored != second {
		t.Fatalf("stored method = %+v, %v, %v; want %+v", stored, found, err, second)
	}
	assertSignInCounts(t, s, 1, 1)
}

func TestResolveSignInExistingUserNoMethod(t *testing.T) {
	s := openTestStore(t)
	if err := s.SetLastAccount(context.Background(), "op@x.test", 7); err != nil {
		t.Fatal(err)
	}
	m, created, err := s.ResolveSignIn("keymail", "op@x.test", time.Unix(1700000000, 0))
	if err != nil || created || m.Address != "op@x.test" {
		t.Fatalf("ResolveSignIn = %+v, %v, %v", m, created, err)
	}
	if id, err := s.LastAccount(context.Background(), "op@x.test"); err != nil || id != 7 {
		t.Fatalf("LastAccount = %d, %v", id, err)
	}
	assertSignInCounts(t, s, 1, 1)
}

func TestResolveSignInFollowsMapping(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1700000000, 0)
	if _, err := s.EnsureUser("person@x.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO sign_in_methods (kind, subject, address, label, added_at)
VALUES ('email', 'alias@x.test', 'person@x.test', 'Alias', ?)`, now.Unix()); err != nil {
		t.Fatal(err)
	}
	m, created, err := s.ResolveSignIn("email", "alias@x.test", now.Add(time.Hour))
	if err != nil || created || m.Address != "person@x.test" || m.Label != "Alias" {
		t.Fatalf("ResolveSignIn = %+v, %v, %v", m, created, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE address = 'alias@x.test'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("alias user count = %d, %v", n, err)
	}
	assertSignInCounts(t, s, 1, 1)
}

func TestResolveSignInSecondKindSamePerson(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1700000000, 0)
	for i, kind := range []string{"email", "keymail"} {
		m, created, err := s.ResolveSignIn(kind, "a@x.test", now)
		if err != nil || created != (i == 0) || m.Address != "a@x.test" || m.Kind != kind {
			t.Fatalf("ResolveSignIn(%q) = %+v, %v, %v", kind, m, created, err)
		}
	}
	assertSignInCounts(t, s, 1, 2)
}

func TestResolveSignInConcurrent(t *testing.T) {
	s := openTestStore(t)
	now := time.Unix(1700000000, 0)
	type result struct {
		method  SignInMethod
		created bool
		err     error
	}
	results := make([]result, 8)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i].method, results[i].created, results[i].err = s.ResolveSignIn("email", "race@x.test", now)
		}()
	}
	close(start)
	wg.Wait()
	created := 0
	for _, r := range results {
		if r.err != nil || r.method.ID == 0 || r.method.ID != results[0].method.ID || r.method.Address != "race@x.test" {
			t.Errorf("concurrent ResolveSignIn = %+v", r)
		}
		if r.created {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created count = %d, want 1", created)
	}
	assertSignInCounts(t, s, 1, 1)
}

func TestHoldsAddress(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.db.Exec(`INSERT INTO sign_in_methods (kind, subject, address, added_at) VALUES
('email', 'alias@x.test', 'p@x.test', 1),
('keymail', 'other@x.test', 'q@x.test', 1),
('keymail', 'key@x.test', 'p@x.test', 1),
('google', 'provider@x.test', 'p@x.test', 1)`); err != nil {
		t.Fatal(err)
	}
	check := func(q sqlQueryRower) {
		t.Helper()
		for address, want := range map[string]bool{
			"p@x.test": true, "alias@x.test": true, "other@x.test": false,
			"nobody@x.test": false, "key@x.test": true, "provider@x.test": false,
		} {
			got, err := holdsAddressTx(q, "p@x.test", address)
			if err != nil || got != want {
				t.Errorf("holdsAddressTx(%q) = %v, %v; want %v", address, got, err, want)
			}
		}
	}
	check(s.db)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	check(tx)
}

func TestSignInMethodsReadOnly(t *testing.T) {
	s := openTestStore(t)
	if _, found, err := s.LookupSignIn("email", "new@x.test"); err != nil || found {
		t.Fatalf("missing lookup = %v, %v", found, err)
	}
	if got, err := s.PersonWouldBeNew("email", "new@x.test"); err != nil || !got {
		t.Fatalf("new person = %v, %v", got, err)
	}
	assertSignInCounts(t, s, 0, 0)
	if err := s.SetLastAccount(context.Background(), "person@x.test", 7); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO sign_in_methods (kind, subject, address, label, added_at) VALUES
('email', 'later@x.test', 'person@x.test', 'Later', 20),
('email', 'alias@x.test', 'person@x.test', 'First', 10),
('keymail', 'alias@x.test', 'person@x.test', 'Second', 10)`); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"person@x.test", "alias@x.test"} {
		if got, err := s.PersonWouldBeNew("email", subject); err != nil || got {
			t.Errorf("PersonWouldBeNew(%q) = %v, %v", subject, got, err)
		}
	}
	m, found, err := s.LookupSignIn("email", "alias@x.test")
	if err != nil || !found || m.Address != "person@x.test" || !m.LastUsedAt.IsZero() {
		t.Fatalf("lookup = %+v, %v, %v", m, found, err)
	}
	methods, err := s.SignInMethodsFor("person@x.test")
	if err != nil || len(methods) != 3 {
		t.Fatalf("methods = %+v, %v", methods, err)
	}
	for i, label := range []string{"First", "Second", "Later"} {
		if methods[i].Label != label || !methods[i].LastUsedAt.IsZero() {
			t.Errorf("method %d = %+v, want %s unused", i, methods[i], label)
		}
	}
	assertSignInCounts(t, s, 1, 3)
}

func TestResolveSignInRemovedMapping(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.db.Exec(`INSERT INTO sign_in_methods (kind, subject, address, added_at, removed_at)
VALUES ('email', 'alias@x.test', 'person@x.test', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	m, created, err := s.ResolveSignIn("email", "alias@x.test", time.Unix(1700000000, 0))
	if !errors.Is(err, sql.ErrNoRows) || created || m.ID != 0 {
		t.Fatalf("removed ResolveSignIn = %+v, %v, %v", m, created, err)
	}
	assertSignInCounts(t, s, 0, 1)
}

func TestResolveSignInRollback(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.db.Exec(`CREATE TRIGGER reject_sign_in_use BEFORE UPDATE OF last_used_at ON sign_in_methods
BEGIN SELECT RAISE(ABORT, 'test refusal'); END`); err != nil {
		t.Fatal(err)
	}
	_, created, err := s.ResolveSignIn("email", "new@x.test", time.Unix(1700000000, 0))
	if err == nil || created {
		t.Fatalf("failed ResolveSignIn = %v, %v", created, err)
	}
	assertSignInCounts(t, s, 0, 0)
}

func assertSignInCounts(t *testing.T, s *Store, users, methods int) {
	t.Helper()
	var gotUsers, gotMethods int
	if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM sign_in_methods)`).Scan(&gotUsers, &gotMethods); err != nil {
		t.Fatal(err)
	}
	if gotUsers != users || gotMethods != methods {
		t.Fatalf("counts = users %d, methods %d; want %d, %d", gotUsers, gotMethods, users, methods)
	}
}
