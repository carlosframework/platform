package console

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestGettingStartedMarksRoundTrip(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	if err := st.SetGettingStartedMark(1, "a@example.com", gsHidden, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGettingStartedMark(1, "a@example.com", gsHidden, now); err != nil {
		t.Fatal(err)
	}
	got, err := st.GettingStartedMarks(context.Background(), 1, "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[gsMark]bool{gsHidden: true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestGettingStartedDoneReplacesSkip(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	for _, c := range [][2]gsMark{{gsSecretsSkip, gsSecretsDone}, {gsSecretsDone, gsSecretsSkip}, {gsDomainSkip, gsDomainDone}, {gsDomainDone, gsDomainSkip}} {
		addr := "p-" + string(c[0]) + "@example.com"
		for _, m := range c {
			if err := st.SetGettingStartedMark(1, addr, m, now); err != nil {
				t.Fatal(err)
			}
		}
		got, err := st.GettingStartedMarks(context.Background(), 1, addr)
		if err != nil {
			t.Fatal(err)
		}
		if want := map[gsMark]bool{c[1]: true}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%v: got %v want %v", c, got, want)
		}
	}
}

func TestGettingStartedReset(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	for _, m := range []gsMark{gsHidden, gsSecretsDone, gsDomainSkip} {
		if err := st.SetGettingStartedMark(1, "a@example.com", m, now); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := st.CompleteGettingStarted(context.Background(), 1, "a@example.com", now); err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	if err := st.SetGettingStartedMark(1, "b@example.com", gsHidden, now); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetGettingStarted(1, "a@example.com"); err != nil {
		t.Fatal(err)
	}
	got, err := st.GettingStartedMarks(context.Background(), 1, "a@example.com")
	if err != nil || len(got) != 0 {
		t.Fatalf("after reset: %v %v", got, err)
	}
	if other, _ := st.GettingStartedMarks(context.Background(), 1, "b@example.com"); !other[gsHidden] {
		t.Fatal("reset touched another person")
	}
}

func TestGettingStartedMarksPerAccount(t *testing.T) {
	st := openTestStore(t)
	if err := st.SetGettingStartedMark(1, "a@example.com", gsHidden, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GettingStartedMarks(context.Background(), 2, "a@example.com"); len(got) != 0 {
		t.Fatalf("leaked to account 2: %v", got)
	}
	if got, _ := st.GettingStartedMarks(context.Background(), 1, "b@example.com"); len(got) != 0 {
		t.Fatalf("leaked to another address: %v", got)
	}
}

func TestGettingStartedCleanup(t *testing.T) {
	now := time.Now()
	st := openTestStore(t)
	id := tempStoreAccount(t, st)
	if err := st.AddMember(id, "member@example.com", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGettingStartedMark(id, "member@example.com", gsHidden, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveMember(id, "member@example.com"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GettingStartedMarks(context.Background(), id, "member@example.com"); err != nil || len(got) != 0 {
		t.Fatalf("after RemoveMember: %v %v", got, err)
	}
	for _, reap := range []bool{false, true} {
		st := openTestStore(t)
		id := tempStoreAccount(t, st)
		if err := st.SetGettingStartedMark(id, "member@example.com", gsHidden, now); err != nil {
			t.Fatal(err)
		}
		var err error
		if reap {
			err = st.ReapAccount(id, now)
		} else {
			err = st.DeleteAccount(id, now)
		}
		if err != nil {
			t.Fatal(err)
		}
		if got, err := st.GettingStartedMarks(context.Background(), id, "member@example.com"); err != nil || len(got) != 0 {
			t.Fatalf("reap=%v: %v %v", reap, got, err)
		}
	}
}

// Completed is written only while both manual steps are still satisfied in
// the database, in the same statement, and SetGettingStartedMark refuses it.
func TestGettingStartedCompleteConditional(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	const addr = "a@example.com"
	complete := func(want bool) {
		t.Helper()
		ok, err := st.CompleteGettingStarted(context.Background(), 1, addr, now)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := st.GettingStartedMarks(context.Background(), 1, addr)
		if ok != want || got[gsCompleted] != want {
			t.Fatalf("complete = %v, stored %v, want %v (marks %v)", ok, got[gsCompleted], want, got)
		}
	}
	complete(false) // nothing marked
	if err := st.SetGettingStartedMark(1, addr, gsSecretsDone, now); err != nil {
		t.Fatal(err)
	}
	complete(false) // domain unmarked
	// Another person's or account's domain mark does not count.
	if err := st.SetGettingStartedMark(2, addr, gsDomainSkip, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGettingStartedMark(1, "b@example.com", gsDomainSkip, now); err != nil {
		t.Fatal(err)
	}
	complete(false)
	if err := st.SetGettingStartedMark(1, addr, gsDomainSkip, now); err != nil {
		t.Fatal(err)
	}
	complete(true)
	complete(true) // repeating it is a no-op
	if err := st.ResetGettingStarted(1, addr); err != nil {
		t.Fatal(err)
	}
	complete(false)
	if err := st.SetGettingStartedMark(1, addr, gsCompleted, now); err == nil {
		t.Fatal("SetGettingStartedMark wrote completed unconditionally")
	}
	if got, _ := st.GettingStartedMarks(context.Background(), 1, addr); got[gsCompleted] {
		t.Fatal("refused completed was stored")
	}
}
