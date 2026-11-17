package console

import (
	"context"
	"testing"
	"time"
)

func TestAppStarsEndWithMembership(t *testing.T) {
	st := openTestStore(t)
	id := tempStoreAccount(t, st)
	now := time.Now()
	if err := st.AddMember(id, "member@example.com", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAppStar(id, "member@example.com", "old-life", true, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveMember(id, "member@example.com"); err != nil {
		t.Fatal(err)
	}
	stars, err := st.StarredLifetimes(context.Background(), id, "member@example.com")
	if err != nil || len(stars) != 0 {
		t.Fatalf("stars after removal: %v %v", stars, err)
	}
}

func TestAppStarsEndWithAccount(t *testing.T) {
	for _, reap := range []bool{false, true} {
		st := openTestStore(t)
		id := tempStoreAccount(t, st)
		now := time.Now()
		if err := st.SetAppStar(id, "member@example.com", "old-life", true, now); err != nil {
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
		stars, err := st.StarredLifetimes(context.Background(), id, "member@example.com")
		if err != nil || len(stars) != 0 {
			t.Fatalf("reap=%v: stars after deletion: %v %v", reap, stars, err)
		}
	}
}

func TestAppStarsEndOnlyWhenAppPurged(t *testing.T) {
	st := openTestStore(t)
	id := tempStoreAccount(t, st)
	now := time.Now()
	if _, err := st.CreateAppIn(id, "demo", "member@example.com", now); err != nil {
		t.Fatal(err)
	}
	life := mustLife(t, st, id, "demo")
	if err := st.SetAppStar(id, "member@example.com", life.Lifetime, true, now); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeAppRow(id, "demo"); err != nil {
		t.Fatal(err)
	}
	stars, err := st.StarredLifetimes(context.Background(), id, "member@example.com")
	if err != nil || len(stars) != 1 {
		t.Fatal("live app lost star")
	}
	if err := st.TrashAppRow(id, "demo", now); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeAppRow(id, "demo"); err != nil {
		t.Fatal(err)
	}
	stars, err = st.StarredLifetimes(context.Background(), id, "member@example.com")
	if err != nil || len(stars) != 0 {
		t.Fatalf("stars after purge: %v %v", stars, err)
	}
}
