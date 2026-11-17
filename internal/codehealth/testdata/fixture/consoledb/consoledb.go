// Package consoledb is where store's calls went after a move to another
// package: the metric follows them.
package consoledb

import (
	"database/sql"

	"fixture.test/store"
)

type sqlQueryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

// rowQueryer names its result through store's alias, from another package:
// still database/sql's QueryRow.
type rowQueryer interface {
	QueryRow(query string, args ...any) *store.Row
}

func Get(db *sql.DB, q sqlQueryer, sq store.Queryer, rq rowQueryer) {
	db.QueryRow("q") // counted here as it was in store
	q.QueryRow("q")  // its own narrow interface: counted
	sq.QueryRow("q") // store's interface, from another package: counted
	rq.QueryRow("q") // an alias behind a pointer, after the move: counted
}
