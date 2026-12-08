package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/edgerules"
)

// erConsole is a fake console for `carlos reserved`: the edge-rules GET and
// PUT with the real door's contract (no ETag for an absent object, 412 on a
// lost compare, 428 with no precondition), the telemetry GET the CLI asks to
// tell an old console from a wrong app, and every request recorded.
type erConsole struct {
	ts *httptest.Server

	mu     sync.Mutex
	seen   []string
	stored *edgerules.Rules // nil: no object
	etag   string
	gen    int

	// getStatus, when set, answers every edge-rules GET with this status,
	// getBody and (when set) getETag instead of the stored object.
	getStatus int
	getBody   string
	getETag   string
	// putAnswers answer the next PUTs, one each, before any compare: a
	// status and a body.
	putAnswers []erAnswer
	// telemetryStatus and telemetryBody answer GET .../telemetry (200 {}).
	telemetryStatus int
	telemetryBody   string

	puts []erPut
}

type erAnswer struct {
	status int
	body   string
}

// erPut is one PUT as the console received it.
type erPut struct {
	ifMatch, ifNoneMatch, body string
}

func newERConsole(t *testing.T) *erConsole {
	t.Helper()
	fc := &erConsole{}
	fc.ts = httptest.NewServer(http.HandlerFunc(fc.serve))
	t.Cleanup(fc.ts.Close)
	return fc
}

func (fc *erConsole) store(r edgerules.Rules) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	n := edgerules.Normalize(r)
	fc.stored = &n
	fc.gen++
	fc.etag = `"e` + strconv.Itoa(fc.gen) + `"`
}

func (fc *erConsole) serve(w http.ResponseWriter, r *http.Request) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.seen = append(fc.seen, r.Method+" "+r.URL.Path)
	switch {
	case strings.HasSuffix(r.URL.Path, "/telemetry") && r.Method == http.MethodGet:
		st, body := fc.telemetryStatus, fc.telemetryBody
		if st == 0 {
			st, body = http.StatusOK, `{}`
		}
		w.WriteHeader(st)
		io.WriteString(w, body)
	case strings.HasSuffix(r.URL.Path, "/edge-rules") && r.Method == http.MethodGet:
		if fc.getStatus != 0 {
			if fc.getETag != "" {
				w.Header().Set("ETag", fc.getETag)
			}
			w.WriteHeader(fc.getStatus)
			io.WriteString(w, fc.getBody)
			return
		}
		if fc.stored == nil {
			io.WriteString(w, `{"schema":1,"headers":[],"paths":[]}`)
			return
		}
		w.Header().Set("ETag", fc.etag)
		json.NewEncoder(w).Encode(fc.stored)
	case strings.HasSuffix(r.URL.Path, "/edge-rules") && r.Method == http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		fc.puts = append(fc.puts, erPut{r.Header.Get("If-Match"), r.Header.Get("If-None-Match"), string(b)})
		// The real door's body cap (edgeRulesBodyLimit) and its answer.
		if len(b) > 16<<10 {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			io.WriteString(w, `{"error":"request body too large"}`)
			return
		}
		if len(fc.putAnswers) > 0 {
			a := fc.putAnswers[0]
			fc.putAnswers = fc.putAnswers[1:]
			w.WriteHeader(a.status)
			io.WriteString(w, a.body)
			return
		}
		im, inm := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
		switch {
		case im == "" && inm != "*":
			w.WriteHeader(http.StatusPreconditionRequired)
			io.WriteString(w, `{"error":"Precondition Required"}`)
			return
		case (im != "" && (fc.stored == nil || im != fc.etag)) || (inm == "*" && fc.stored != nil):
			w.WriteHeader(http.StatusPreconditionFailed)
			io.WriteString(w, `{"error":"Precondition Failed"}`)
			return
		}
		var in edgerules.Rules
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"bad body"}`)
			return
		}
		n := edgerules.Normalize(in)
		fc.stored = &n
		fc.gen++
		fc.etag = `"e` + strconv.Itoa(fc.gen) + `"`
		w.Header().Set("ETag", fc.etag)
		json.NewEncoder(w).Encode(n)
	default:
		http.NotFound(w, r)
	}
}

func (fc *erConsole) putsSeen() []erPut {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return append([]erPut(nil), fc.puts...)
}

var erAcct = apiAcct{Seg: "bah"}

const erPickup = "boxes pick a change up within about 6 minutes\n"

func TestReservedShowPrintsTheApprovedLines(t *testing.T) {
	fc := newERConsole(t)
	fc.store(edgerules.Rules{Headers: []string{"X-Tito-Auth-*", "X-Tito-Partner-Brand"}})
	var out bytes.Buffer
	if err := reservedShow(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", &out); err != nil {
		t.Fatal(err)
	}
	want := "reserved headers\n  X-Tito-Auth-*\n  X-Tito-Partner-Brand\nprivate paths\n  none\nCDN address headers\n  removed\n" + erPickup
	if out.String() != want {
		t.Fatalf("show printed\n%q\nwant\n%q", out.String(), want)
	}

	// No object at all reads as two empty lists.
	fc = newERConsole(t)
	out.Reset()
	if err := reservedShow(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", &out); err != nil {
		t.Fatal(err)
	}
	if want := "reserved headers\n  none\nprivate paths\n  none\nCDN address headers\n  removed\n" + erPickup; out.String() != want {
		t.Fatalf("show of nothing printed %q, want %q", out.String(), want)
	}
}

// set -path on an app with headers keeps the headers: it replaces only the
// list it names, on the ETag it read, with both lists in the body.
func TestReservedSetPathKeepsHeaders(t *testing.T) {
	fc := newERConsole(t)
	fc.store(edgerules.Rules{Headers: []string{"X-Tito-Partner-Brand"}, Paths: []string{"/old"}})
	etag := fc.etag
	var out bytes.Buffer
	if err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", nil, []string{"/__internal"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	puts := fc.putsSeen()
	if len(puts) != 1 {
		t.Fatalf("PUTs = %+v, want one", puts)
	}
	if puts[0].ifMatch != etag || puts[0].ifNoneMatch != "" {
		t.Errorf("PUT preconditions = %+v, want If-Match %s", puts[0], etag)
	}
	if want := `{"schema":1,"headers":["X-Tito-Partner-Brand"],"paths":["/__internal"]}`; strings.TrimSpace(puts[0].body) != want {
		t.Errorf("PUT body = %s, want %s", puts[0].body, want)
	}
	if want := "reserved headers and private paths saved for shop\n" + erPickup; out.String() != want {
		t.Errorf("set printed %q, want %q", out.String(), want)
	}

	// -header alone keeps the paths, and several -header values are the list.
	out.Reset()
	if err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", []string{"X-A-One", "X-B-Two"}, nil, nil, &out); err != nil {
		t.Fatal(err)
	}
	puts = fc.putsSeen()
	if want := `{"schema":1,"headers":["X-A-One","X-B-Two"],"paths":["/__internal"]}`; strings.TrimSpace(puts[1].body) != want {
		t.Errorf("PUT body = %s, want %s", puts[1].body, want)
	}
}

// With nothing stored, set creates: If-None-Match: *, and the other list is
// sent empty, never left out or null.
func TestReservedSetCreates(t *testing.T) {
	fc := newERConsole(t)
	var out bytes.Buffer
	if err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", []string{"X-Tito-Partner-Brand"}, nil, nil, &out); err != nil {
		t.Fatal(err)
	}
	puts := fc.putsSeen()
	if len(puts) != 1 || puts[0].ifNoneMatch != "*" || puts[0].ifMatch != "" {
		t.Fatalf("PUTs = %+v, want one create", puts)
	}
	if want := `{"schema":1,"headers":["X-Tito-Partner-Brand"],"paths":[]}`; strings.TrimSpace(puts[0].body) != want {
		t.Errorf("PUT body = %s, want %s", puts[0].body, want)
	}
}

// A 412 is a lost race: read again, merge again, write again.
func TestReservedSetRetriesA412(t *testing.T) {
	fc := newERConsole(t)
	fc.store(edgerules.Rules{Headers: []string{"X-Tito-Partner-Brand"}})
	fc.putAnswers = []erAnswer{{http.StatusPreconditionFailed, `{"error":"Precondition Failed"}`}}
	var out bytes.Buffer
	if err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", nil, []string{"/__internal"}, nil, &out); err != nil {
		t.Fatalf("412 then 200: %v", err)
	}
	if puts := fc.putsSeen(); len(puts) != 2 {
		t.Fatalf("PUTs = %+v, want two", puts)
	}
	gets := 0
	for _, s := range fc.seen {
		if strings.HasPrefix(s, "GET ") && strings.HasSuffix(s, "/edge-rules") {
			gets++
		}
	}
	if gets != 2 {
		t.Errorf("GETs = %d (%v), want one per attempt", gets, fc.seen)
	}
	if !strings.HasPrefix(out.String(), "reserved headers and private paths saved for shop\n") {
		t.Errorf("set printed %q", out.String())
	}
}

// Three lost races in a row stop with the approved sentence, and nothing is
// printed as saved.
func TestReservedSetThree412sIsBusy(t *testing.T) {
	fc := newERConsole(t)
	lost := erAnswer{http.StatusPreconditionFailed, `{"error":"Precondition Failed"}`}
	fc.putAnswers = []erAnswer{lost, lost, lost, {http.StatusOK, `{}`}}
	var out bytes.Buffer
	err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", []string{"X-Tito-Partner-Brand"}, nil, nil, &out)
	if err == nil || err.Error() != "someone else changed these lists while this ran. Run it again to apply yours on top." {
		t.Fatalf("err = %v, want the approved busy sentence", err)
	}
	if puts := fc.putsSeen(); len(puts) != 3 {
		t.Fatalf("PUTs = %d, want 3", len(puts))
	}
	if out.Len() != 0 {
		t.Errorf("printed %q on failure", out.String())
	}
}

// clear sends both lists empty with the ETag it read: it writes the empty
// object, never a delete.
func TestReservedClearSendsEmptyListsWithETag(t *testing.T) {
	fc := newERConsole(t)
	fc.store(edgerules.Rules{Headers: []string{"X-Tito-Partner-Brand"}, Paths: []string{"/__internal"}})
	etag := fc.etag
	var out bytes.Buffer
	if err := reservedClear(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", &out); err != nil {
		t.Fatal(err)
	}
	puts := fc.putsSeen()
	if len(puts) != 1 || puts[0].ifMatch != etag {
		t.Fatalf("PUTs = %+v, want one on %s", puts, etag)
	}
	if want := `{"schema":1,"headers":[],"paths":[]}`; strings.TrimSpace(puts[0].body) != want {
		t.Errorf("PUT body = %s, want %s", puts[0].body, want)
	}
	if want := "reserved headers and private paths removed for shop\nthe edge now removes CF-Connecting-IP and True-Client-IP for shop\n" + erPickup; out.String() != want {
		t.Errorf("clear printed %q, want %q", out.String(), want)
	}
}

// A stored object that does not parse answers 502 with its ETag. show and
// set print the approved sentence and write nothing; clear replaces the
// object on that ETag.
func TestReservedUnreadableObject(t *testing.T) {
	const unreadable = "the saved lists for shop can't be read. Run carlos reserved clear, then set them again."
	fc := newERConsole(t)
	fc.store(edgerules.Rules{Headers: []string{"X-Tito-Partner-Brand"}})
	fc.getStatus, fc.getBody, fc.getETag = http.StatusBadGateway, `{"error":"Host: requests need this header to work, so an app cannot reserve it"}`, fc.etag
	sess := newTestSession(fc.ts.URL)
	var out bytes.Buffer
	if err := reservedShow(t.Context(), sess, erAcct, "shop", &out); err == nil || err.Error() != unreadable {
		t.Errorf("show err = %v, want %q", err, unreadable)
	}
	if err := reservedSet(t.Context(), sess, erAcct, "shop", nil, []string{"/x"}, nil, &out); err == nil || err.Error() != unreadable {
		t.Errorf("set err = %v, want %q", err, unreadable)
	}
	if out.Len() != 0 || len(fc.putsSeen()) != 0 {
		t.Fatalf("show/set printed %q and PUT %+v", out.String(), fc.putsSeen())
	}
	if err := reservedClear(t.Context(), sess, erAcct, "shop", &out); err != nil {
		t.Fatalf("clear of an unreadable object: %v", err)
	}
	puts := fc.putsSeen()
	if len(puts) != 1 || puts[0].ifMatch != fc.getETag || strings.TrimSpace(puts[0].body) != `{"schema":1,"headers":[],"paths":[]}` {
		t.Fatalf("clear PUTs = %+v, want the empty object on %s", puts, fc.getETag)
	}

	// A 502 with no ETag is the store failing to answer, not a damaged
	// object: no advice to clear, and clear does not write either.
	fc = newERConsole(t)
	fc.getStatus, fc.getBody = http.StatusBadGateway, `{"error":"Bad Gateway"}`
	sess = newTestSession(fc.ts.URL)
	for verb, run := range map[string]func() error{
		"show":  func() error { return reservedShow(t.Context(), sess, erAcct, "shop", io.Discard) },
		"clear": func() error { return reservedClear(t.Context(), sess, erAcct, "shop", io.Discard) },
	} {
		if err := run(); err == nil || strings.Contains(err.Error(), "can't be read") {
			t.Errorf("%s on a 502 with no ETag: err = %v, want the console's error", verb, err)
		}
	}
	if len(fc.putsSeen()) != 0 {
		t.Fatalf("PUT on a store failure: %+v", fc.putsSeen())
	}
}

// The console's own refusals (400, 403 and the fleet 409, approved copy)
// are printed in their approved words: a 400 and a 409 as the console words
// them, a 403 always as the owner sentence (TestReservedEvery403IsOwnerOnly).
func TestReservedRelaysConsoleRefusals(t *testing.T) {
	for _, c := range []struct {
		status int
		msg    string
	}{
		{http.StatusBadRequest, "Host: requests need this header to work, so an app cannot reserve it"},
		{http.StatusForbidden, "only an account owner can read or change an app's reserved headers and private paths"},
		{http.StatusConflict, "shop runs on a fleet, and reserved headers and private paths don't work on fleets yet"},
	} {
		fc := newERConsole(t)
		b, _ := json.Marshal(map[string]string{"error": c.msg})
		fc.putAnswers = []erAnswer{{c.status, string(b)}}
		// A valid header, so the CLI's own check (reservedApply) sends it
		// and the console's answer is what comes back.
		err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", []string{"X-Tito-Partner-Brand"}, nil, nil, io.Discard)
		if err == nil || err.Error() != c.msg {
			t.Errorf("%d: err = %v, want %q", c.status, err, c.msg)
		}
	}
	fc := newERConsole(t)
	fc.getStatus, fc.getBody = http.StatusForbidden, `{"error":"only an account owner can read or change an app's reserved headers and private paths"}`
	if err := reservedShow(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", io.Discard); err == nil ||
		err.Error() != "only an account owner can read or change an app's reserved headers and private paths" {
		t.Errorf("show 403: err = %v", err)
	}
}

// A bare 404 is either a console that predates the door or an app the
// caller cannot see: the console answers both alike. The telemetry door,
// which every console with this verb's account rules has, tells them apart.
func TestReservedBare404(t *testing.T) {
	const old = "this console does not know about reserved headers yet. It needs a newer carlos."
	fc := newERConsole(t)
	fc.getStatus, fc.getBody = http.StatusNotFound, "404 page not found\n"
	if err := reservedShow(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", io.Discard); err == nil || err.Error() != old {
		t.Errorf("old console: err = %v, want %q", err, old)
	}
	fc.telemetryStatus, fc.telemetryBody = http.StatusNotFound, "404 page not found\n"
	if err := reservedShow(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", io.Discard); !errors.Is(err, errMembershipNotFound) {
		t.Errorf("unknown app: err = %v, want the membership not-found", err)
	}
	// The PUT's bare 404 is read the same way.
	fc = newERConsole(t)
	fc.putAnswers = []erAnswer{{http.StatusNotFound, "404 page not found\n"}}
	if err := reservedClear(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", io.Discard); err == nil || err.Error() != old {
		t.Errorf("old console PUT: err = %v, want %q", err, old)
	}
}

// reservedBin runs the built carlos with args against fc (nil: no console
// signed in) and returns its stdout, its stderr and its exit status.
func reservedBin(t *testing.T, fc *erConsole, args ...string) (string, string, int) {
	t.Helper()
	return reservedBinEnv(t, fc, nil, args...)
}

// reservedBinEnv is reservedBin with env added last, so it wins.
func reservedBinEnv(t *testing.T, fc *erConsole, env []string, args ...string) (string, string, int) {
	t.Helper()
	bin := buildCarlos(t)
	home := t.TempDir()
	var extra []string
	if fc != nil {
		creds := filepath.Join(home, "credentials")
		writeTestCredential(t, creds, fc.ts.URL)
		extra = append(extra, "CARLOS_CREDENTIALS="+creds)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = carlosTestEnv(t, append(append(extra, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR="), env...)...)
	cmd.Dir = home
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("run carlos %v: %v", args, err)
		}
		code = ee.ExitCode()
	}
	return out.String(), errOut.String(), code
}

// erLogLine matches a whole stderr that is exactly text on one line, after
// the log package's date and time (the binary's logger keeps its standard
// flags; only the clock is not pinned).
func erLogLine(text string) *regexp.Regexp {
	return regexp.MustCompile(`\A[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} ` + regexp.QuoteMeta(text) + `\n\z`)
}

// set with neither flag is refused with the approved sentence alone, exit
// 1, before the CLI looks for a console.
func TestReservedSetNeedsAFlag(t *testing.T) {
	out, errOut, code := reservedBin(t, nil, "reserved", "set", "-app", "shop")
	if code != 1 || out != "" || !erLogLine(reservedSetNothing).MatchString(errOut) {
		t.Fatalf("set with no flags: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// Bare, -h and a bad flag each print the approved usage and nothing else:
// no flag-package diagnostic before it. A bad flag exits 2 and -h 0, as the
// flag package's own handling would; bare exits 1.
func TestReservedUsage(t *testing.T) {
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"reserved"}, 1},
		{[]string{"reserved", "nope"}, 1},
		{[]string{"reserved", "show", "-h"}, 0},
		{[]string{"reserved", "show", "-bogus"}, 2},
		{[]string{"reserved", "set", "-app", "shop", "-headr", "X-A-One"}, 2},
		{[]string{"reserved", "clear", "-app"}, 2},
		{[]string{"reserved", "set", "-app", "shop", "-cdn-ip", "yes"}, 2},
		{[]string{"reserved", "set", "-app", "shop", "-cdn-ip"}, 2},
	} {
		out, errOut, code := reservedBin(t, nil, c.args...)
		if code != c.code || out != "" || errOut != reservedUsage {
			t.Errorf("%v: exit %d (want %d), stdout %q, stderr %q, want the usage alone", c.args, code, c.code, out, errOut)
		}
	}
}

// Through the binary: an unreadable object makes show exit non-zero with the
// approved sentence alone on stderr, never the console's parse error.
func TestRunReservedShowUnreadableExitsNonZero(t *testing.T) {
	fc := newERConsole(t)
	fc.getStatus, fc.getBody, fc.getETag = http.StatusBadGateway, `{"error":"edgerules: unsupported schema: 2"}`, `"e9"`
	out, errOut, code := reservedBin(t, fc, "reserved", "show", "-app", "shop", "-account", "bah")
	if code != 1 || out != "" || !erLogLine("the saved lists for shop can't be read. Run carlos reserved clear, then set them again.").MatchString(errOut) {
		t.Fatalf("show of an unreadable object: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// Through the binary: the app token's refusal by the route's role check
// (the console's own words, not owner copy) prints the approved owner
// sentence alone, at show and at set.
func TestRunReservedRoleRefusalIsOwnerOnly(t *testing.T) {
	const role = `{"error":"this credential holds role \"instance\"; this door needs one of [operate]"}`
	want := erLogLine("only an account owner can read or change an app's reserved headers and private paths")
	fc := newERConsole(t)
	fc.getStatus, fc.getBody = http.StatusForbidden, role
	out, errOut, code := reservedBin(t, fc, "reserved", "show", "-app", "shop", "-account", "bah")
	if code != 1 || out != "" || !want.MatchString(errOut) {
		t.Errorf("show refused by role: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	fc = newERConsole(t)
	fc.putAnswers = []erAnswer{{http.StatusForbidden, role}}
	out, errOut, code = reservedBin(t, fc, "reserved", "set", "-app", "shop", "-account", "bah", "-path", "/__internal")
	if code != 1 || out != "" || !want.MatchString(errOut) {
		t.Errorf("set refused by role: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// Every 403 from the edge-rules door is the approved owner sentence,
// whatever the console's body says: the owner gate's own words, the route's
// role refusal for an app token, or no JSON at all.
func TestReservedEvery403IsOwnerOnly(t *testing.T) {
	const ownerOnly = "only an account owner can read or change an app's reserved headers and private paths"
	for _, body := range []string{
		`{"error":"only an account owner can read or change an app's reserved headers and private paths"}`,
		`{"error":"this credential holds role \"instance\"; this door needs one of [operate]"}`,
		"Forbidden\n",
	} {
		fc := newERConsole(t)
		fc.getStatus, fc.getBody = http.StatusForbidden, body
		if err := reservedShow(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", io.Discard); err == nil || err.Error() != ownerOnly {
			t.Errorf("GET 403 %s: err = %v, want %q", body, err, ownerOnly)
		}
		fc = newERConsole(t)
		fc.putAnswers = []erAnswer{{http.StatusForbidden, body}}
		if err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", nil, []string{"/__internal"}, nil, io.Discard); err == nil || err.Error() != ownerOnly {
			t.Errorf("PUT 403 %s: err = %v, want %q", body, err, ownerOnly)
		}
	}
}

// The CLI speaks api.reserved.ownerOnly itself, so its copy is pinned to
// the record's ER-22 (whose file cell names the console, which says it
// too), byte for byte.
func TestReservedOwnerOnlyIsTheApprovedText(t *testing.T) {
	for _, r := range mustParseEdgeRulesRecord(t) {
		if r.ID == "ER-22" {
			if got := edgeRulesCellText(r.Text); got != reservedOwnerOnly {
				t.Fatalf("reservedOwnerOnly = %q, the record's ER-22 = %q", reservedOwnerOnly, got)
			}
			return
		}
	}
	t.Fatal("the copy record has no ER-22")
}

// The old-console sentence needs proof that the app is there: the telemetry
// probe answering 200. A probe that fails some other way (429, 502) is
// reported as that failure, never as an old console.
func TestReservedConsoleTooOldNeedsAVisibleApp(t *testing.T) {
	const old = "this console does not know about reserved headers yet. It needs a newer carlos."
	for _, c := range []struct {
		status int
		body   string
	}{
		{http.StatusTooManyRequests, `{"error":"too many instance requests, wait a minute"}`},
		{http.StatusBadGateway, `{"error":"could not read the settings"}`},
	} {
		fc := newERConsole(t)
		fc.getStatus, fc.getBody = http.StatusNotFound, "404 page not found\n"
		fc.telemetryStatus, fc.telemetryBody = c.status, c.body
		err := reservedShow(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", io.Discard)
		if err == nil || err.Error() == old {
			t.Errorf("probe %d: err = %v, want the probe's failure, not %q", c.status, err, old)
		}
		var e struct{ Error string }
		json.Unmarshal([]byte(c.body), &e)
		if err != nil && err.Error() != e.Error {
			t.Errorf("probe %d: err = %q, want the probe's %q", c.status, err, e.Error)
		}
	}
}

// Through the binary (Astra R2 P2): a word left over after the flags (a
// mistyped app name, say) is not ignored. Each verb prints the approved
// usage alone and exits 2, as a bad flag does, before any request: the
// console sees nothing.
func TestRunReservedRefusesPositionalArgs(t *testing.T) {
	for _, args := range [][]string{
		{"reserved", "show", "-account", "bah", "shop"},
		{"reserved", "set", "-account", "bah", "-path", "/__internal", "shop"},
		{"reserved", "clear", "-account", "bah", "shop"},
		{"reserved", "clear", "-app", "shop", "-account", "bah", "other"},
	} {
		fc := newERConsole(t)
		out, errOut, code := reservedBin(t, fc, args...)
		if code != 2 || out != "" || errOut != reservedUsage {
			t.Errorf("%v: exit %d, stdout %q, stderr %q, want the usage alone and exit 2", args, code, out, errOut)
		}
		fc.mu.Lock()
		seen := append([]string(nil), fc.seen...)
		fc.mu.Unlock()
		if len(seen) != 0 {
			t.Errorf("%v: the console saw %v, want nothing", args, seen)
		}
	}
}

// Through the binary (Astra R2 P2): set checks the merged lists itself, as
// the console does (edgerules.NormalizeValid), before it sends them. Lists
// over the count limits, an entry over the byte limit, or one that the
// stored list would push over (a path merged onto 16 stored ones is
// replaced, not added) print the approved refusal alone, exit 1, and no PUT
// is sent, so the console's 413 never reaches the owner.
func TestRunReservedSetChecksTheListsFirst(t *testing.T) {
	many := func(flag, prefix string, n int) []string {
		var out []string
		for i := range n {
			out = append(out, flag, prefix+strconv.Itoa(i))
		}
		return out
	}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"17 paths", many("-path", "/p", 17), "at most 16 private paths per app"},
		{"33 headers", many("-header", "X-Partner-", 33), "at most 32 reserved headers per app"},
		// Named in its stored (canonical) form, as the console names it.
		{"a long header", []string{"-header", "X-" + strings.Repeat("a", 200)}, "X-A" + strings.Repeat("a", 199) + ": longer than 128 characters"},
		{"a long path", []string{"-path", "/" + strings.Repeat("p", 4000)}, "/" + strings.Repeat("p", 4000) + ": longer than 128 characters"},
	} {
		fc := newERConsole(t)
		fc.store(edgerules.Rules{Headers: []string{"X-Tito-Partner-Brand"}, Paths: []string{"/__internal"}})
		args := append([]string{"reserved", "set", "-app", "shop", "-account", "bah"}, c.args...)
		out, errOut, code := reservedBin(t, fc, args...)
		if code != 1 || out != "" || !erLogLine(c.want).MatchString(errOut) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, want %q alone", c.name, code, out, errOut, c.want)
		}
		if p := fc.putsSeen(); len(p) != 0 {
			t.Errorf("%s: sent %d PUTs, want none", c.name, len(p))
		}
	}
}

// Through the binary (Astra R3 P2 T7): the largest valid setting, 32
// headers and 16 paths of 128 bytes each, made of &, a token character that
// HTML escaping would send as six bytes, fits the console's 16 KiB body cap.
// The CLI sends the validated rules as compact JSON with HTML escaping off,
// so set succeeds, and the body the console reads is the same lists.
func TestRunReservedSetLargestListsFit(t *testing.T) {
	var args, headers, paths []string
	for i := range edgerules.MaxHeaders {
		h := fmt.Sprintf("X%02d", i) + strings.Repeat("&", edgerules.MaxEntryBytes-3)
		headers = append(headers, h)
		args = append(args, "-header", h)
	}
	for i := range edgerules.MaxPaths {
		p := fmt.Sprintf("/%02d", i) + strings.Repeat("&", edgerules.MaxEntryBytes-3)
		paths = append(paths, p)
		args = append(args, "-path", p)
	}
	if _, err := edgerules.NormalizeValid(edgerules.Rules{Headers: headers, Paths: paths}); err != nil {
		t.Fatalf("the largest setting should be valid: %v", err)
	}
	fc := newERConsole(t)
	out, errOut, code := reservedBin(t, fc, append([]string{"reserved", "set", "-app", "shop", "-account", "bah"}, args...)...)
	if code != 0 || out != "reserved headers and private paths saved for shop\n"+erPickup || errOut != "" {
		t.Fatalf("set of the largest setting: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	p := fc.putsSeen()
	if len(p) != 1 {
		t.Fatalf("sent %d PUTs, want 1", len(p))
	}
	// The escaped form of &: a backslash (0x5c), then u0026.
	const escapedAmp = "\x5cu0026"
	if n := len(p[0].body); n >= 16<<10 || strings.Contains(p[0].body, escapedAmp) {
		t.Fatalf("PUT body is %d bytes (cap %d), HTML-escaped: %v", n, 16<<10, strings.Contains(p[0].body, escapedAmp))
	}
	var sent edgerules.Rules
	if err := json.Unmarshal([]byte(p[0].body), &sent); err != nil {
		t.Fatal(err)
	}
	if strings.Join(sent.Headers, ",") != strings.Join(headers, ",") || strings.Join(sent.Paths, ",") != strings.Join(paths, ",") || sent.Schema != edgerules.Schema {
		t.Fatalf("sent %+v", sent)
	}
}

// Through the binary (Astra R3 P2 T7): in direct bucket mode every verb
// prints the approved usage, which says the verb is signed-in only, alone
// on stderr, and exits 1, as bare does. No other verb's sentence.
func TestRunReservedDirectBucketPrintsUsage(t *testing.T) {
	for _, args := range [][]string{
		{"reserved", "show", "-app", "shop"},
		{"reserved", "set", "-app", "shop", "-path", "/__internal"},
		{"reserved", "clear", "-app", "shop"},
	} {
		out, errOut, code := reservedBinEnv(t, nil, []string{"CARLOS_DEPLOYMENT_DIR=" + t.TempDir()}, args...)
		if code != 1 || out != "" || errOut != reservedUsage {
			t.Errorf("%v in direct bucket mode: exit %d, stdout %q, stderr %q, want the usage alone and exit 1", args, code, out, errOut)
		}
	}
}

// -cdn-ip (#1791): on and off are written on top of what is stored, the
// lists untouched; a set that names no list leaves both lists alone and
// says only the CDN line; the stored setting survives a later -header.
func TestReservedSetCDN(t *testing.T) {
	fc := newERConsole(t)
	fc.store(edgerules.Rules{Headers: []string{"X-Tito-Partner-Brand"}})
	on, off := true, false
	var out bytes.Buffer
	if err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", nil, nil, &on, &out); err != nil {
		t.Fatal(err)
	}
	puts := fc.putsSeen()
	if want := `{"schema":1,"headers":["X-Tito-Partner-Brand"],"paths":[],"cdn_client_ip":true}`; len(puts) != 1 || strings.TrimSpace(puts[0].body) != want {
		t.Fatalf("PUTs = %+v, want one with body %s", puts, want)
	}
	if want := "shop now gets CF-Connecting-IP and True-Client-IP from your CDN\n" + erPickup; out.String() != want {
		t.Errorf("set -cdn-ip on printed %q, want %q", out.String(), want)
	}

	// A later -header keeps the setting.
	out.Reset()
	if err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", []string{"X-A-One"}, nil, nil, &out); err != nil {
		t.Fatal(err)
	}
	if want := `{"schema":1,"headers":["X-A-One"],"paths":[],"cdn_client_ip":true}`; strings.TrimSpace(fc.putsSeen()[1].body) != want {
		t.Errorf("PUT body = %s, want %s", fc.putsSeen()[1].body, want)
	}

	// show says so.
	out.Reset()
	if err := reservedShow(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", &out); err != nil {
		t.Fatal(err)
	}
	if want := "reserved headers\n  X-A-One\nprivate paths\n  none\nCDN address headers\n  passed to the app\n" + erPickup; out.String() != want {
		t.Errorf("show printed %q, want %q", out.String(), want)
	}

	// off: the field is omitted, as a console from before it stores.
	out.Reset()
	if err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", nil, nil, &off, &out); err != nil {
		t.Fatal(err)
	}
	if want := `{"schema":1,"headers":["X-A-One"],"paths":[]}`; strings.TrimSpace(fc.putsSeen()[2].body) != want {
		t.Errorf("PUT body = %s, want %s", fc.putsSeen()[2].body, want)
	}
	if want := "the edge now removes CF-Connecting-IP and True-Client-IP for shop\n" + erPickup; out.String() != want {
		t.Errorf("set -cdn-ip off printed %q, want %q", out.String(), want)
	}
}

// A console from before the setting refuses the field by name; the CLI
// says so in its own words rather than relaying the decode error.
func TestReservedSetCDNOldConsole(t *testing.T) {
	fc := newERConsole(t)
	fc.putAnswers = []erAnswer{{http.StatusBadRequest, `{"error":"json: unknown field \"cdn_client_ip\""}`}}
	on := true
	err := reservedSet(t.Context(), newTestSession(fc.ts.URL), erAcct, "shop", nil, nil, &on, io.Discard)
	if err == nil || err.Error() != reservedCDNOld {
		t.Fatalf("set -cdn-ip on against an old console: %v, want %q", err, reservedCDNOld)
	}
}
