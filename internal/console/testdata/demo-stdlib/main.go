package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
)

const revision = "one"

func main() {
	listener, err := net.Listen("unix", os.Getenv("CARLOS_SOCKET"))
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		db := os.Getenv("CARLOS_DB")
		if r.Method == http.MethodPost {
			if err := os.WriteFile(db, []byte(r.URL.Query().Get("value")), 0600); err != nil {
				http.Error(w, "write failed", 500)
				return
			}
		}
		value, err := os.ReadFile(db)
		if err != nil && !os.IsNotExist(err) {
			http.Error(w, "read failed", 500)
			return
		}
		fmt.Fprintf(w, "%s:%s", revision, value)
	})
	log.Fatal(http.Serve(listener, handler))
}
