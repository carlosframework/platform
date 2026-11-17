// Package store holds every database call form the classifier has to
// see, and the context-taking ones it must not count.
package store

import (
	"context"
	"database/sql"
)

// Queryer is a narrow interface offering only database/sql's QueryRow, as
// console's sqlQueryer does: counted.
type Queryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

// handle offers Begin as *sql.DB does, beside BeginTx, as console's
// sqlHandle does: its Begin is counted.
type handle interface {
	Begin() (*sql.Tx, error)
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// oldStyle spells the variadic interface{}: the same signature, counted.
type oldStyle interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
}

// Row is an alias of sql.Row. Behind a pointer, *Row is still *sql.Row, so
// aliasQueryer's QueryRow is database/sql's: counted.
type Row = sql.Row

type aliasQueryer interface {
	QueryRow(query string, args ...any) *Row
}

// shell has an Exec and a Query that are not database/sql's: not counted.
type shell struct{}

func (shell) Exec(cmd string) error   { return nil }
func (shell) Query(q string) []string { return nil }

// Store embeds *sql.DB, so its promoted methods are *sql.DB's.
type Store struct{ *sql.DB }

func Aliased(a aliasQueryer) { a.QueryRow("q") }

func Calls(ctx context.Context, db *sql.DB, tx *sql.Tx, stmt *sql.Stmt, conn *sql.Conn, q Queryer, h handle, o oldStyle, s Store) {
	db.Query("q")
	db.QueryRow("q")
	db.Exec("q")
	db.Prepare("q")
	db.Begin()
	tx.Exec("q")
	tx.Prepare("q")
	stmt.Exec()
	stmt.QueryRow()
	q.QueryRow("q")
	h.Begin()
	o.Exec("q")
	s.Exec("q")

	// With a context, or not a database call: none of these count.
	db.QueryContext(ctx, "q")
	db.ExecContext(ctx, "q")
	db.BeginTx(ctx, nil)
	h.BeginTx(ctx, nil)
	tx.QueryRowContext(ctx, "q")
	stmt.ExecContext(ctx)
	conn.ExecContext(ctx, "q")
	db.Ping()
	shell{}.Exec("ls")
	shell{}.Query("q")
}
