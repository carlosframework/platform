package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// seedFileConsole is a console for one --seed-file create: begin, the
// upload and the record looks answer as configured, and the order of the
// requests is kept.
type seedFileConsole struct {
	mu          sync.Mutex
	calls       []string
	begin       map[string]any
	beginStatus int
	beginBody   string
	uploadCode  int
	uploadBody  string
	uploaded    string
	gets        []string // record bodies, one per look; the last repeats
	looks       int
}

func newSeedFileConsole(gets ...string) *seedFileConsole {
	return &seedFileConsole{beginStatus: http.StatusCreated, uploadCode: http.StatusAccepted, gets: gets,
		beginBody: `{"host":"new.example.com","channel":"stable","region_name":"fleet main","seed":{"id":"sd_f","kind":"file","state":"reserving"}}`}
}

func (c *seedFileConsole) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case r.Method == http.MethodPost:
		c.calls = append(c.calls, "begin")
		_ = json.Unmarshal(raw, &c.begin)
		w.WriteHeader(c.beginStatus)
		io.WriteString(w, c.beginBody)
	case r.Method == http.MethodPut:
		c.calls = append(c.calls, "upload")
		c.uploaded = string(raw)
		w.WriteHeader(c.uploadCode)
		io.WriteString(w, c.uploadBody)
	default:
		c.calls = append(c.calls, "get")
		i := c.looks
		if c.looks++; i >= len(c.gets) {
			i = len(c.gets) - 1
		}
		if c.gets[i] == "" { // the record is gone
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":"not found"}`)
			return
		}
		io.WriteString(w, c.gets[i])
	}
}

func seedFileRec(state, reason string) string {
	return fmt.Sprintf(`{"host":"new.example.com","channel":"stable","seed":{"id":"sd_f","kind":"file","sha256":"3f2a9c1e0b7d55aa","bytes":3,"state":%q,"reason":%q}}`, state, reason)
}

func runSeedFile(t *testing.T, c *seedFileConsole, body string) (string, error) {
	t.Helper()
	fakeSeedWait(t, 0)
	ts := httptest.NewServer(c)
	defer ts.Close()
	file := filepath.Join(t.TempDir(), "shop.db")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := newTestSession(ts.URL).runSeedFileCreate(context.Background(), &out, apiAcct{Seg: "bab"}, "shop", "new.example.com", "", "", "", file, "")
	return strings.ReplaceAll(out.String(), filepath.Dir(file)+"/", ""), err
}

func TestSeedFileCreateBeginsThenUploadsThenWaits(t *testing.T) {
	c := newSeedFileConsole(seedFileRec("reserving", ""), seedFileRec("ready", ""))
	out, err := runSeedFile(t, c, "abc")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.calls, ","); got != "begin,upload,get,get" {
		t.Fatalf("requests = %s", got)
	}
	sum := sha256.Sum256([]byte("abc"))
	imp, _ := c.begin["import"].(map[string]any)
	if imp["kind"] != "file" || imp["sha256"] != hex.EncodeToString(sum[:]) || imp["bytes"] != float64(3) || imp["replaces"] != nil {
		t.Fatalf("begin import = %v", imp)
	}
	if c.uploaded != "abc" {
		t.Fatalf("uploaded %q", c.uploaded)
	}
	want := "uploading shop.db (3B)\n" +
		"checking shop.db. A large database can take several minutes.\n" +
		"created instance new.example.com (channel stable, fleet main)\n" +
		"  seed file awaiting first start\n" +
		"  the host comes live on the next reconcile pass on its box\n"
	if out != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out, want)
	}
}

func TestSeedFileCreatePlacedPrintsTheShortHash(t *testing.T) {
	out, err := runSeedFile(t, newSeedFileConsole(seedFileRec("placed", "")), "abc")
	if err != nil || !strings.Contains(out, "\n  seeded from a file 3f2a9c1e0b7d\n") {
		t.Fatalf("err %v out %q", err, out)
	}
}

func TestSeedFileCreateRefusalBeforeUploadPrintsNoUploadLine(t *testing.T) {
	c := newSeedFileConsole()
	c.beginStatus = http.StatusConflict
	c.beginBody = `{"error":"fleet main has more than one active box. A seeded instance needs a fleet with one active box for now."}`
	out, err := runSeedFile(t, c, "abc")
	if err == nil || err.Error() != "fleet main has more than one active box. A seeded instance needs a fleet with one active box for now." {
		t.Fatalf("err = %v", err)
	}
	if out != "" || strings.Join(c.calls, ",") != "begin" {
		t.Fatalf("out %q calls %v", out, c.calls)
	}
}

func TestSeedFileCreateAbortedPrintsReason(t *testing.T) {
	const hold = "\n  the hostname is free again once its box has cleaned up, unless other data is stored under it"
	for _, tc := range []struct{ name, rec, want string }{
		{"reason", seedFileRec("aborted", "the seed file on the box failed its integrity check"), "the seed file on the box failed its integrity check" + hold},
		{"no reason", seedFileRec("rolled-back", ""), "the seed file was not kept, so new.example.com was not created. Try again." + hold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runSeedFile(t, newSeedFileConsole(seedFileRec("reserving", ""), tc.rec), "abc")
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSeedFileCreateAbortedAddsHoldLine(t *testing.T) {
	const hold = "\n  the hostname is free again once its box has cleaned up, unless other data is stored under it"
	// A 422 (FS-17, the door aborted the seed) gets the hold line.
	c := newSeedFileConsole()
	c.uploadCode = http.StatusUnprocessableEntity
	c.uploadBody = `{"error":"the upload does not match the file this create began with, so it was not kept."}`
	out, err := runSeedFile(t, c, "abc")
	if err == nil || err.Error() != "the upload does not match the file this create began with, so it was not kept."+hold {
		t.Fatalf("422: err = %v", err)
	}
	if out != "uploading shop.db (3B)\n" {
		t.Fatalf("422: out %q", out)
	}
	// A 503 left the seed reserving: no hold line.
	c = newSeedFileConsole()
	c.uploadCode = http.StatusServiceUnavailable
	c.uploadBody = `{"error":"could not store the upload. Try again."}`
	_, err = runSeedFile(t, c, "abc")
	if err == nil || err.Error() != "could not store the upload. Try again." {
		t.Fatalf("503: err = %v", err)
	}
}

func TestSeedFileEmptyOrTooLargeRefusedBeforeBegin(t *testing.T) {
	c := newSeedFileConsole()
	_, err := runSeedFile(t, c, "")
	if err == nil || !strings.HasSuffix(err.Error(), "/shop.db must be more than 0 bytes and at most 4 GiB") || len(c.calls) != 0 {
		t.Fatalf("empty: err %v calls %v", err, c.calls)
	}
	if err := seedFileSizeRefusal("big.db", seedFileMaxBytes+1); err == nil || err.Error() != "big.db must be more than 0 bytes and at most 4 GiB" {
		t.Fatalf("large: %v", err)
	}
	if err := seedFileSizeRefusal("ok.db", seedFileMaxBytes); err != nil {
		t.Fatalf("exactly 4 GiB: %v", err)
	}
}

func TestSeedFileUnreadableRefusedBeforeBegin(t *testing.T) {
	fakeSeedWait(t, 0)
	c := newSeedFileConsole()
	ts := httptest.NewServer(c)
	defer ts.Close()
	err := newTestSession(ts.URL).runSeedFileCreate(context.Background(), io.Discard, apiAcct{Seg: "bab"}, "shop", "new.example.com", "", "", "", "/nope/shop.db", "")
	if err == nil || err.Error() != "could not read /nope/shop.db. Check the path, then try again." || len(c.calls) != 0 {
		t.Fatalf("err %v calls %v", err, c.calls)
	}
}

func TestSeedFileAndFromRefused(t *testing.T) {
	tests := []struct {
		name                      string
		from, seedFile, kind, rol string
		addr, restore             bool
		want                      string
	}{
		{"both", "a.example.com", "x.db", "", "", false, false, "use --seed-file or --from, not both"},
		{"seed file with kind", "", "x.db", "static", "", false, false, "a seeded instance is an ordinary instance. Drop --kind, --addr and --role."},
		{"from with role", "a.example.com", "", "", "replica", false, false, "a seeded instance is an ordinary instance. Drop --kind, --addr and --role."},
		{"restore", "", "x.db", "", "", false, true, "a restore is a plain instance. Drop --seed-file."},
		{"plain", "", "", "", "", false, false, ""},
		{"seed file alone", "", "x.db", "", "", false, false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			if tc.restore {
				got = restoreRefusal(tc.seedFile)
			} else {
				got = seededFlagsRefusal(tc.from, tc.seedFile, tc.kind, tc.addr, tc.rol, "")
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	if got := restoreRefusal(""); got != "a restore is a plain instance. Drop --from, --kind, --addr and --role." {
		t.Fatalf("existing restore sentence changed: %q", got)
	}
}

func TestSeedCellFileRows(t *testing.T) {
	cell := func(state, reason string) string {
		return seedCell(apiInstanceRecord{Seed: &apiSeed{Kind: "file", State: state, Reason: reason, SHA256: "3f2a9c1e0b7d55aa"}})
	}
	for _, tc := range []struct{ state, reason, want string }{
		{"reserving", "", "seed file awaiting upload"},
		{"ready", "", "seed file awaiting first start"},
		{"placed", "", "seeded from a file 3f2a9c1e0b7d"},
		{"aborted", "a copy of data already exists for this hostname", "not created: a copy of data already exists for this hostname"},
		{"aborted", "", "aborting"},
		{"rolled-back", "", "aborting"},
	} {
		if got := cell(tc.state, tc.reason); got != tc.want {
			t.Errorf("%s/%q: %q, want %q", tc.state, tc.reason, got, tc.want)
		}
	}
}

// A record gone between polls: FS-11 with the held line, never the
// membership sentence.
func TestSeedFileCreateRecordGonePrintsNotKept(t *testing.T) {
	_, err := runSeedFile(t, newSeedFileConsole(seedFileRec("reserving", ""), ""), "abc")
	want := "the seed file was not kept, so new.example.com was not created. Try again.\n  the hostname is free again once its box has cleaned up, unless other data is stored under it"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

// A delete the console accepted but cannot finish yet (a file seed that
// never became ready) prints the console's FS-13 sentence, not the
// ordinary deleted line.
func TestInstancesDeletePendingPrintsSentence(t *testing.T) {
	const fs13 = "new.example.com is being deleted. Its hostname is free again once its box has cleaned up, unless other data is stored under it."
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"state":"aborting","message":"`+fs13+`"}`)
	}))
	defer ts.Close()
	pending, err := newTestSession(ts.URL).instanceDeleteAnswer(context.Background(), apiAcct{Seg: "bab"}, "shop", "new.example.com")
	if err != nil || pending != fs13 {
		t.Fatalf("pending %q, err %v", pending, err)
	}
	var out bytes.Buffer
	printInstanceDeleted(&out, "new.example.com", pending)
	if out.String() != fs13+"\n" {
		t.Fatalf("output %q", out.String())
	}
	out.Reset()
	printInstanceDeleted(&out, "new.example.com", "")
	if !strings.Contains(out.String(), "deleted instance new.example.com — its route retires on the next reconcile pass; parked data stays") {
		t.Fatalf("ordinary output %q", out.String())
	}
	// instanceDelete, for callers that only need "accepted", takes it.
	if err := newTestSession(ts.URL).instanceDelete(context.Background(), apiAcct{Seg: "bab"}, "shop", "new.example.com"); err != nil {
		t.Fatal(err)
	}
}
