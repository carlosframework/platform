package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// CheckSaysDamaged separates a verdict on the file from a check that could
// not run: a seed file's placement on a fleet box reports only the first as
// final (fleet seeded create, Task 10 review).
func TestCheckSaysDamaged(t *testing.T) {
	dir := t.TempDir()
	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte("not sqlite at all, but long enough to be read as a header and refused"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.db")
	db, err := sql.Open("sqlite", empty)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version=1"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for name, path := range map[string]string{"not a database": garbage, "no tables": empty} {
		if err := CheckDB(path); err == nil || !CheckSaysDamaged(err) {
			t.Errorf("%s: CheckDB = %v; want an error that says damaged", name, err)
		}
	}
	// The check could not run: nothing is known about the contents.
	if err := CheckDB(filepath.Join(dir, "missing.db")); err == nil || CheckSaysDamaged(err) {
		t.Errorf("a missing file: CheckDB = %v; want an error that does not say damaged", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	good := filepath.Join(dir, "good.db")
	db, _ = sql.Open("sqlite", good)
	if _, err := db.Exec("create table t(x)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := CheckDBContext(ctx, good); err == nil || CheckSaysDamaged(err) {
		t.Errorf("a cancelled check: %v; want an error that does not say damaged", err)
	}
	for _, err := range []error{nil, os.ErrPermission, errors.New("file is not a database"), fmt.Errorf("open: %w", os.ErrNotExist)} {
		if CheckSaysDamaged(err) {
			t.Errorf("CheckSaysDamaged(%v) = true", err)
		}
	}
	if !CheckSaysDamaged(fmt.Errorf("wrapped: %w", ErrCheckFailed)) {
		t.Error("an error carrying ErrCheckFailed does not say damaged")
	}
}
