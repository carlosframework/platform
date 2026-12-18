package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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
			err := sess.systemManagedFleets(context.Background(), json.RawMessage(`{"enabled":true}`), nil, &out)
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

// TestSystemManagedFleetsConfirmGoneCLI drives carlos system managed-fleets
// confirm-gone (managed fleets 2c-lite Task 7): one POST with exactly the
// fleet and label, the console's sentence on stdout, its refusal as the
// error, and systemManagedUsage (C46) for argument errors, all returned.
func TestSystemManagedFleetsConfirmGoneCLI(t *testing.T) {
	if !strings.Contains(systemManagedUsage, "       carlos system managed-fleets confirm-gone <fleet> <label>\n") ||
		!strings.Contains(systemManagedUsage, "confirm-gone records that a lost managed box's machine is gone, after you checked the cloud account. the box is then removed and stops counting toward the limit.") {
		t.Fatal("usage lacks C46:", systemManagedUsage)
	}
	fleetsCLIFixture(t)
	var bodies []string
	refuse := false
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/system/managed-fleets/confirm-gone", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, strings.TrimSpace(string(b)))
		if refuse {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":"production/box-2 is not waiting for an operator. nothing changed"}`)
			return
		}
		fmt.Fprint(w, `{"message":"confirmed. production/box-2 is being removed"}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	writeTestCredential(t, os.Getenv("CARLOS_CREDENTIALS"), ts.URL)
	buf := captureStdout(t)
	if err := runSystemManagedConfirmGone([]string{"production", "box-2"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(buf.String(), "confirmed. production/box-2 is being removed\n") {
		t.Fatalf("stdout %q", buf.String())
	}
	if len(bodies) != 1 || bodies[0] != `{"fleet":"production","label":"box-2"}` {
		t.Fatalf("requests: %v", bodies)
	}
	refuse = true
	if err := runSystemManagedConfirmGone([]string{"production", "box-2"}); err == nil || err.Error() != "production/box-2 is not waiting for an operator. nothing changed" {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"production"}, {"production", "box-2", "extra"}, {"Bad Name", "box-2"}, {"production", "Box 2"}} {
		var ee *exitError
		if err := runSystemManagedConfirmGone(args); !errors.As(err, &ee) || ee.code != 1 || err.Error() != systemManagedUsage {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if len(bodies) != 2 {
		t.Fatal("an argument error reached the console", bodies)
	}
	var ee *exitError
	if err := runSystemManagedConfirmGone([]string{"--zz", "production", "box-2"}); !errors.As(err, &ee) || ee.code != 2 {
		t.Fatal("unknown flag:", err)
	}
}

func TestSystemManagedAllowAccounts(t *testing.T) {
	fleetsCLIFixture(t)
	var puts []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != systemManagedPath {
			t.Error(r.URL)
		}
		if r.Method == "GET" {
			w.Header().Set("ETag", "revision")
			fmt.Fprint(w, `{"enabled":true,"ceiling":7,"allow_accounts":["old"],"account_names":{"old":"old name"}}`)
			return
		}
		if r.Method != "PUT" || r.Header.Get("If-Match") != "revision" {
			t.Error("not a conditional PUT")
		}
		body, _ := io.ReadAll(r.Body)
		puts = append(puts, strings.TrimSpace(string(body)))
		w.Write(body)
	}))
	defer ts.Close()
	writeTestCredential(t, os.Getenv("CARLOS_CREDENTIALS"), ts.URL)
	out := captureStdout(t)
	runSystemManagedFleets("show", nil)
	if !strings.Contains(out.String(), `"old": "old name"`) || !strings.Contains(out.String(), `"allow_accounts"`) {
		t.Fatal(out)
	}
	runSystemManagedFleets("set", []string{"--allow-accounts", "abc, def"})
	runSystemManagedFleets("set", []string{"--clear-allow-accounts"})
	if len(puts) != 2 || puts[0] != `{"allow_accounts":["abc","def"],"ceiling":7,"enabled":true}` || puts[1] != `{"ceiling":7,"enabled":true}` {
		t.Fatalf("PUTs: %v", puts)
	}
}
