package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"

	"amadan.net/rastrillo/rastrillo"
)

const revision = "one"

func main() {
	socket := flag.String("socket", "", "path to the Unix socket")
	database := flag.String("db", "", "path to the SQLite database")
	flag.Parse()
	db, err := rastrillo.OpenDB(*database, []string{`CREATE TABLE IF NOT EXISTS state (id INTEGER PRIMARY KEY, value TEXT NOT NULL)`})
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	listener, err := net.Listen("unix", *socket)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost {
			_, err := db.ExecContext(r.Context(), `INSERT INTO state VALUES(1, ?) ON CONFLICT(id) DO UPDATE SET value=excluded.value`, r.URL.Query().Get("value"))
			if err != nil {
				http.Error(w, "write failed", 500)
				return
			}
		}
		var value string
		_ = db.QueryRowContext(r.Context(), `SELECT value FROM state WHERE id=1`).Scan(&value)
		fmt.Fprintf(w, "%s:%s", revision, value)
	})
	log.Fatal(http.Serve(listener, handler))
}
