package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/consolebackup"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/release"
)

func TestParseBackup(t *testing.T) {
	for _, tc := range []struct {
		v, bucket string
		on, bad   bool
	}{
		{"", "", false, false}, {"", "b", false, false}, {"off", "b", false, false}, {" on ", "b", true, false},
		{"on", "", false, true}, {"true", "b", false, true}, {"On", "b", false, true},
	} {
		on, err := parseBackup(tc.v, tc.bucket)
		if on != tc.on || (err != nil) != tc.bad {
			t.Errorf("parseBackup(%q, %q) = %v, %v", tc.v, tc.bucket, on, err)
		}
	}
}

func TestRestoreOptions(t *testing.T) {
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		args string
		want consolebackup.RestoreOptions
		bad  bool
	}{
		{args: ""},
		{args: "-if-missing", want: consolebackup.RestoreOptions{IfMissing: true}},
		{args: "-check -at 2026-12-23T14:00:00Z", want: consolebackup.RestoreOptions{Check: true, At: now.Add(-time.Hour)}},
		{args: "-at 2026-12-23T16:00:00Z", bad: true},
		{args: "-at yesterday", bad: true},
		{args: "-adopt -at 2026-12-23T14:00:00Z", bad: true},
		{args: "-if-missing -check", bad: true},
		{args: "now", bad: true},
	} {
		got, err := restoreOptions(strings.Fields(tc.args), now)
		if (err != nil) != tc.bad {
			t.Errorf("%q: err = %v", tc.args, err)
		} else if err == nil && (got.IfMissing != tc.want.IfMissing || got.Check != tc.want.Check || got.Adopt != tc.want.Adopt || !got.At.Equal(tc.want.At)) {
			t.Errorf("%q = %+v", tc.args, got)
		}
	}
}

// A stop copies the database's last changes after everything that could
// write is done, whether or not the policy lease could be released, and
// frees the copy's lock.
func TestConsoleStopCopiesTheDatabaseLast(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		fx := locktest.NewLockFixture(t)
		t.Setenv("AWS_REGION", "eu-west-1")
		db := filepath.Join(t.TempDir(), "console.db")
		st, err := console.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		store, err := release.NewS3Store(t.Context(), fx.Bucket)
		if err != nil {
			t.Fatal(err)
		}
		r := newBareStopRig(t, time.Second, time.Second, 50*time.Millisecond)
		r.stop.backup = consolebackup.New(consolebackup.Config{DB: db, Bucket: fx.Bucket, Store: store, Logf: t.Logf})
		r.stop.backup.Start()
		for end := time.Now().Add(20 * time.Second); r.stop.backup.Status().LastGood.IsZero(); <-time.After(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("never copied: %+v", r.stop.backup.Status())
			}
		}
		if stuck {
			r.stop.capacityDone = make(chan struct{})
		}
		r.stop.work.Go("last writer", func(ctx context.Context) {
			<-ctx.Done()
			if err := st.SetOperator("paul@keymail.dev", true); err != nil {
				t.Error(err)
			}
		})
		if r.stop.stop(r.sigs) {
			t.Fatal("the stop was forced")
		}
		st.Close()
		keys, err := store.List(t.Context(), consolebackup.Prefix+"/")
		if err != nil || len(keys) == 0 {
			t.Fatalf("no copy: %v", err)
		}
		for _, k := range keys {
			if strings.HasSuffix(k, "lock.json") {
				t.Errorf("stuck=%v: the copy's lock is still held: %s", stuck, k)
			}
		}
		if err := os.Remove(db); err != nil {
			t.Fatal(err)
		}
		if err := consolebackup.Restore(t.Context(), consolebackup.Config{DB: db, Bucket: fx.Bucket, Store: store}, consolebackup.RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		if st, err = console.Open(db); err != nil {
			t.Fatal(err)
		}
		if ok, err := st.IsOperator("paul@keymail.dev"); err != nil || !ok {
			t.Errorf("stuck=%v: the last write is not in the copy (%v)", stuck, err)
		}
		st.Close()
	}
}
