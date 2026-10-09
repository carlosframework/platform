//go:build linux

package hostbox

import (
	"errors"
	"path/filepath"
	"testing"
)

// Use the reviewer's exact expression. The larger CHECK regression separately
// proves the allowlist runs before SQLite can evaluate any such expression.
func TestPlan9Fix2MigrationRefusesReviewerCheck(t *testing.T) {
	service, _, in := journalFixture(t)
	legacy := plan9Fix1Legacy(t, in)
	plan9Fix2Schema(t, filepath.Join(legacy, "launches.db"), "UPDATE sqlite_schema SET sql='CREATE TABLE launches (identity TEXT PRIMARY KEY, body BLOB NOT NULL, CHECK(length(hex(zeroblob(150000000)))>0))' WHERE name='launches'")
	if err := service.MigrateLegacy(t.Context(), legacy, "box", "enrollment", plan9Fix1Freeze, plan9Fix1Accept); !errors.Is(err, ErrTypedJournal) {
		t.Fatalf("reviewer CHECK was not refused: %v", err)
	}
}
