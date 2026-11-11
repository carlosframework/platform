package main

import (
	"database/sql"
	_ "embed"
	"flag"
	"fmt"
	"html"
	"log"
	"net/http"
	"strings"
	"time"

	"amadan.net/rastrillo/rastrillo"
	_ "amadan.net/rastrillo/rastrillo/locales/en"
	"amadan.net/rastrillo/rastrillo/ui"
)

//go:embed app.js
var appJS string

//go:embed style.css
var appCSS string

var revision = "one"

func main() {
	socket := flag.String("socket", "", "")
	db := flag.String("db", "", "")
	flag.Parse()
	if *socket == "" || *db == "" {
		log.Fatal("--socket and --db required")
	}
	err := rastrillo.Serve(rastrillo.Options{Socket: *socket, DBPath: *db,
		Migrations: []string{`CREATE TABLE IF NOT EXISTS shop (id INTEGER PRIMARY KEY)`},
		Router: func(db *sql.DB) (*http.ServeMux, error) {
			mux := http.NewServeMux()
			assets, ok := ui.VendoredAssets("day")
			if !ok {
				return nil, fmt.Errorf("missing day assets")
			}
			for name, body := range assets {
				mux.HandleFunc("GET /static/"+name, func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(name, ".css") {
						w.Header().Set("Content-Type", "text/css")
					} else {
						w.Header().Set("Content-Type", "application/javascript")
					}
					_, _ = w.Write(body)
				})
			}
			mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/javascript")
				_, _ = fmt.Fprint(w, appJS)
			})
			mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/css")
				_, _ = fmt.Fprint(w, appCSS)
			})
			mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for {
					if _, err := fmt.Fprint(w, "data: "+strings.Repeat("shop", 1024)+"\n\n"); err != nil {
						return
					}
					if err := http.NewResponseController(w).Flush(); err != nil {
						return
					}
					select {
					case <-r.Context().Done():
						return
					case <-time.After(time.Millisecond):
					}
				}
			})
			mux.HandleFunc("GET /api/shop", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"shop":true}`)
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					// Like the /start starter's same-origin check, refuse
					// Origin "null". A browser sends that on a same-origin
					// form post when the edge says no-referrer.
					if r.Header.Get("Origin") == "null" {
						http.Error(w, "shop", 403)
						return
					}
					if _, err := db.ExecContext(r.Context(), `INSERT INTO shop DEFAULT VALUES`); err != nil {
						http.Error(w, "shop", 500)
						return
					}
				}
				count := 0
				if err := db.QueryRowContext(r.Context(), `SELECT count(*) FROM shop`).Scan(&count); err != nil {
					http.Error(w, "shop", 500)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Shop-Revision", revision)
				w.Header().Add("Set-Cookie", "shop_server=1; Domain=example.com; Path=/; Secure; SameSite=Lax")
				_, _ = fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta name="viewport" content="width=device-width, initial-scale=1"><title>shop</title><link rel="stylesheet" href="/static/tokens.css"><link rel="stylesheet" href="/static/theme.css"><link rel="stylesheet" href="/style.css"><script src="/static/rastrillo.js" defer></script><script src="/app.js" defer></script><script>window.inlineRan=true</script></head><body><main class="rst-stack"><h1>shop</h1><p id="count">%d</p><p id="revision">%s</p><a id="deep" href="/shop/deep">shop</a><form id="self-form" action="/shop" method="post"><input name="shop" value="shop"><button class="rst-btn rst-btn--primary" type="submit">shop</button></form><form id="foreign-form" action="%s/form" method="post"><input name="shop" value="shop"></form><p id="fetched"></p></main></body></html>`, count, html.EscapeString(revision), html.EscapeString(r.URL.Query().Get("foreign")))
			})
			return mux, nil
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
