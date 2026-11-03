package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSystemManagedDispatch(t *testing.T) {
	verb, rest, _ := systemVerb([]string{"managed-fleets", "show"})
	if verb != "managed-fleets" || len(rest) != 1 || rest[0] != "show" {
		t.Fatalf("%s %v", verb, rest)
	}
}

func TestSystemManagedConditionalWrite(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint(conflict), func(t *testing.T) {
			calls := 0
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != systemManagedPath || r.Header.Get("Authorization") != "Bearer cli-token" {
					t.Error("incorrect API request")
				}
				if r.Method == "GET" {
					w.Header().Set("ETag", "revision-1")
					fmt.Fprint(w, `{"enabled":false}`)
					return
				}
				if r.Method != "PUT" || r.Header.Get("If-Match") != "revision-1" {
					t.Error("missing conditional write")
				}
				b, _ := io.ReadAll(r.Body)
				if string(b) != `{"enabled":true}` {
					t.Errorf("body %s", b)
				}
				if conflict {
					http.Error(w, "changed", 409)
					return
				}
				fmt.Fprint(w, `{"enabled":true}`)
			}))
			defer ts.Close()
			sess := &apiSession{c: newConsoleClient(ts.URL, "cli-token")}
			var out bytes.Buffer
			err := sess.systemManagedFleets(context.Background(), json.RawMessage(`{"enabled":true}`), &out)
			if calls != 2 || (err != nil) != conflict {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			if conflict && !strings.Contains(err.Error(), "show and check them") {
				t.Fatal(err)
			}
			if !conflict && !strings.Contains(out.String(), `"enabled": true`) {
				t.Fatal(out.String())
			}
		})
	}
}
