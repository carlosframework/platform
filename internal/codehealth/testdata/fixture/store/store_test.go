package store

import (
	"database/sql"
	"testing"
)

func TestCalls(t *testing.T) {
	var db *sql.DB
	if db != nil {
		db.Exec("a test file: not counted")
	}
}
