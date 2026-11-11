package main

// Tests for `carlos link` (the home console's /api/cli/link doors,
// internal/console/homelink.go) and `carlos links` (the serving console's
// GET /api/cli/links/{account}, internal/console/accountlinks.go). Each
// verb's request path and body, and what it prints, against a fake console.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testServing = "https://console.example.com"
	testApprove = "https://console.example.com/auth/cli?code=ABCD-1234&from=x"
)

// fakeLinkConsole is a home console (and, for links ls, a serving one):
// it records each request and answers what the test set.
type fakeLinkConsole struct {
	ts *httptest.Server

	mu       sync.Mutex
	requests []string // "METHOD path?query"
	bodies   map[string]map[string]string

	// status answers GET /api/cli/link in turn; the last repeats.
	statuses []func(w http.ResponseWriter)
	polls    atomic.Int64

	answer map[string]func(w http.ResponseWriter) // by "METHOD path"
}

func newFakeLinkConsole(t *testing.T) *fakeLinkConsole {
	t.Helper()
	fc := &fakeLinkConsole{bodies: map[string]map[string]string{}, answer: map[string]func(http.ResponseWriter){}}
	fc.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		fc.mu.Lock()
		req := key
		if r.URL.RawQuery != "" {
			req += "?" + r.URL.RawQuery
		}
		fc.requests = append(fc.requests, req)
		if r.Body != nil {
			raw, _ := io.ReadAll(r.Body)
			if len(raw) > 0 {
				var m map[string]string
				json.Unmarshal(raw, &m)
				fc.bodies[key] = m
			}
		}
		if r.Header.Get("Authorization") != "Bearer cli-token" {
			fc.mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if key == "GET /api/cli/link" && len(fc.statuses) > 0 {
			n := int(fc.polls.Add(1)) - 1
			if n >= len(fc.statuses) {
				n = len(fc.statuses) - 1
			}
			f := fc.statuses[n]
			fc.mu.Unlock()
			f(w)
			return
		}
		f := fc.answer[key]
		fc.mu.Unlock()
		if f == nil {
			http.NotFound(w, r)
			return
		}
		f(w)
	}))
	t.Cleanup(fc.ts.Close)
	return fc
}

func (fc *fakeLinkConsole) on(key string, status int, body any) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.answer[key] = jsonAnswer(status, body)
}

func (fc *fakeLinkConsole) session() *apiSession { return newTestSession(fc.ts.URL) }

func (fc *fakeLinkConsole) seen() []string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return append([]string(nil), fc.requests...)
}

func (fc *fakeLinkConsole) body(key string) map[string]string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.bodies[key]
}

func jsonAnswer(status int, body any) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	}
}

func fastLinkPolls(t *testing.T) {
	t.Helper()
	orig := linkCreatePollEvery
	linkCreatePollEvery = time.Millisecond
	t.Cleanup(func() { linkCreatePollEvery = orig })
}

// ---- carlos link create ------------------------------------------------------

func TestLinkCreatePrintsApprovalAndWaits(t *testing.T) {
	fastLinkPolls(t)
	fc := newFakeLinkConsole(t)
	fc.on("POST /api/cli/link/start", http.StatusOK, map[string]string{
		"verification_uri": testApprove, "user_code": "ABCD-1234"})
	pending := jsonAnswer(http.StatusOK, map[string]any{"linked": false, "box": "", "state": "", "apps": []any{},
		"start": map[string]string{"status": "pending"}})
	fc.statuses = []func(http.ResponseWriter){
		pending,
		// A hiccup while the person approves is not a failed link.
		jsonAnswer(http.StatusServiceUnavailable, map[string]string{"error": "the link could not be read just now. try again"}),
		jsonAnswer(http.StatusTooManyRequests, map[string]string{"error": "too many requests"}),
		pending,
		jsonAnswer(http.StatusOK, map[string]any{"linked": true, "console": testServing, "account": "shop",
			"name": "pi", "box": "", "state": "", "apps": []any{}}),
	}
	var out bytes.Buffer
	if err := linkCreate(context.Background(), fc.session(), testServing, "pi", &out); err != nil {
		t.Fatalf("linkCreate: %v", err)
	}
	want := "open this link to approve: " + testApprove + "\n" +
		"code: ABCD-1234\n" +
		"waiting for approval. press Ctrl-C to stop\n" +
		"linked to shop on " + testServing + ". publish an app with carlos link publish <app>\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	if b := fc.body("POST /api/cli/link/start"); b["to"] != testServing || b["name"] != "pi" {
		t.Fatalf("start body = %v", b)
	}
	if n := fc.polls.Load(); n != 5 {
		t.Fatalf("polled %d times, want 5", n)
	}
}

func TestLinkCreateReportsHowTheRequestEnded(t *testing.T) {
	fastLinkPolls(t)
	for _, tc := range []struct {
		name   string
		status func(http.ResponseWriter)
		want   string
	}{
		{"denied", jsonAnswer(http.StatusOK, map[string]any{"linked": false, "apps": []any{},
			"start": map[string]string{"status": "failed", "error": "the link was not approved. nothing changed"}}),
			"the link was not approved. nothing changed"},
		{"request gone", jsonAnswer(http.StatusOK, map[string]any{"linked": false, "apps": []any{}}),
			copyLinkCreateLost},
		{"refused", jsonAnswer(http.StatusNotFound, map[string]string{"error": "no such thing"}), "no such thing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := newFakeLinkConsole(t)
			fc.on("POST /api/cli/link/start", http.StatusOK, map[string]string{
				"verification_uri": testApprove, "user_code": "ABCD-1234"})
			fc.statuses = []func(http.ResponseWriter){tc.status}
			var out bytes.Buffer
			err := linkCreate(context.Background(), fc.session(), testServing, "", &out)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if !strings.Contains(out.String(), "code: ABCD-1234") {
				t.Fatalf("the code was not printed before waiting:\n%s", out.String())
			}
		})
	}
}

// TestLinkCreateStopsOnPermanentAnswers: a status answer that waiting
// will not change ends the wait at once with what the console said. A
// console-moved redirect is the case getJSON answers with a status and an
// error together.
func TestLinkCreateStopsOnPermanentAnswers(t *testing.T) {
	fastLinkPolls(t)
	for _, tc := range []struct {
		name   string
		status func(http.ResponseWriter)
		check  func(t *testing.T, err error)
	}{
		{"console moved", func(w http.ResponseWriter) {
			w.Header().Set("Location", "https://new.example.com/api/cli/link")
			w.WriteHeader(http.StatusPermanentRedirect)
		}, func(t *testing.T, err error) {
			var moved *consoleMovedError
			if !errors.As(err, &moved) || moved.To != "https://new.example.com" ||
				!strings.Contains(err.Error(), "carlos auth login --console https://new.example.com") {
				t.Fatalf("err = %v, want the console-moved message", err)
			}
		}},
		{"refused", jsonAnswer(http.StatusForbidden, map[string]string{"error": "not yours"}), func(t *testing.T, err error) {
			if err == nil || err.Error() != "not yours" {
				t.Fatalf("err = %v, want the console's refusal", err)
			}
		}},
		{"unreadable", func(w http.ResponseWriter) { w.Write([]byte("<html>")) }, func(t *testing.T, err error) {
			if err == nil || !strings.HasPrefix(err.Error(), copyLinkUnreadable) {
				t.Fatalf("err = %v, want %q", err, copyLinkUnreadable)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := newFakeLinkConsole(t)
			fc.on("POST /api/cli/link/start", http.StatusOK, map[string]string{
				"verification_uri": testApprove, "user_code": "ABCD-1234"})
			fc.statuses = []func(http.ResponseWriter){tc.status}
			err := linkCreate(context.Background(), fc.session(), testServing, "", io.Discard)
			tc.check(t, err)
			if n := fc.polls.Load(); n != 1 {
				t.Fatalf("polled %d times, want 1: a permanent answer is not retried", n)
			}
		})
	}
}

// TestLinkCreateGivesUpAfterTheCodesLifetime: temporary failures are
// tolerated only until the approval code could have expired.
func TestLinkCreateGivesUpAfterTheCodesLifetime(t *testing.T) {
	fastLinkPolls(t)
	orig := linkCreateWaitFor
	linkCreateWaitFor = 30 * time.Millisecond
	t.Cleanup(func() { linkCreateWaitFor = orig })
	fc := newFakeLinkConsole(t)
	fc.on("POST /api/cli/link/start", http.StatusOK, map[string]string{
		"verification_uri": testApprove, "user_code": "ABCD-1234"})
	fc.statuses = []func(http.ResponseWriter){
		jsonAnswer(http.StatusServiceUnavailable, map[string]string{"error": "the link could not be read just now. try again"}),
	}
	err := linkCreate(context.Background(), fc.session(), testServing, "", io.Discard)
	if err == nil || err.Error() != copyLinkCreateTimedOut {
		t.Fatalf("err = %v, want %q", err, copyLinkCreateTimedOut)
	}
	if n := fc.polls.Load(); n < 2 {
		t.Fatalf("polled %d times: the 503s should have been retried until the deadline", n)
	}
}

func TestLinkCreateStartRefused(t *testing.T) {
	fc := newFakeLinkConsole(t)
	refusal := "this deployment is already linked to shop on " + testServing + ". run carlos link remove first to link it somewhere else"
	fc.on("POST /api/cli/link/start", http.StatusConflict, map[string]string{"error": refusal})
	var out bytes.Buffer
	err := linkCreate(context.Background(), fc.session(), testServing, "", &out)
	if err == nil || err.Error() != refusal {
		t.Fatalf("err = %v, want the console's refusal", err)
	}
	if out.Len() != 0 {
		t.Fatalf("printed %q before the start was accepted", out.String())
	}
	if got := fc.seen(); len(got) != 1 {
		t.Fatalf("requests = %v, want the start only", got)
	}
}

// ---- carlos link status ------------------------------------------------------

func TestLinkStatusPrintsLinkConnectionAndApps(t *testing.T) {
	fc := newFakeLinkConsole(t)
	fc.on("GET /api/cli/link", http.StatusOK, map[string]any{
		"linked": true, "console": testServing, "account": "shop", "name": "pi",
		"box": "box-1", "state": "connected",
		"apps": []map[string]string{
			{"app": "blog", "home_account": "bab", "home_app": "blog", "url": "https://blog.shop.example.com"},
			{"app": "demo", "home_account": "bab", "home_app": "shop", "url": "https://demo.shop.example.com"},
		}})
	var out bytes.Buffer
	if err := linkStatus(context.Background(), fc.session(), &out); err != nil {
		t.Fatal(err)
	}
	want := "linked to shop on " + testServing + " as pi\n" +
		"connection: connected (box box-1)\n" +
		"APP   FROM      URL\n" +
		"blog  bab/blog  https://blog.shop.example.com\n" +
		"demo  bab/shop  https://demo.shop.example.com\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	if got := fc.seen(); len(got) != 1 || got[0] != "GET /api/cli/link" {
		t.Fatalf("requests = %v", got)
	}
}

func TestLinkStatusStates(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire map[string]any
		want string
	}{
		{"not linked", map[string]any{"linked": false, "box": "", "state": "", "apps": []any{}}, "not linked\n"},
		{"request waiting", map[string]any{"linked": false, "apps": []any{}, "start": map[string]string{"status": "pending"}},
			"not linked\n" + copyLinkStatusRequestPending + "\n"},
		{"request failed", map[string]any{"linked": false, "apps": []any{},
			"start": map[string]string{"status": "failed", "error": "the approval code expired. run carlos link create again"}},
			"not linked\nthe approval code expired. run carlos link create again\n"},
		{"no box yet, no apps", map[string]any{"linked": true, "console": testServing, "account": "shop", "name": "pi",
			"box": "", "state": "", "apps": []any{}},
			"linked to shop on " + testServing + " as pi\n" +
				"connection: no box has picked up the link yet\n" +
				"no apps published\n"},
		{"reconnecting", map[string]any{"linked": true, "console": testServing, "account": "shop", "name": "pi",
			"box": "box-2", "state": "reconnecting", "apps": []any{}},
			"linked to shop on " + testServing + " as pi\n" +
				"connection: reconnecting (box box-2)\n" +
				"no apps published\n"},
		{"claimed, not connected", map[string]any{"linked": true, "console": testServing, "account": "shop", "name": "pi",
			"box": "box-2", "state": "", "apps": []any{}},
			"linked to shop on " + testServing + " as pi\n" +
				"connection: not connected (box box-2)\n" +
				"no apps published\n"},
		{"serving console unreachable: no home name", map[string]any{"linked": true, "console": testServing, "account": "shop",
			"box": "box-1", "state": "connected", "apps": []any{},
			"serving_error": "could not reach " + testServing + ". try again"},
			"linked to shop on " + testServing + "\n" +
				"could not reach " + testServing + ". try again\n" +
				"connection: connected (box box-1)\n" +
				"no apps published\n"},
		// The serving console could not be asked while a rotation is
		// pending: the change is only unconfirmed, never "still accepts the
		// old key" (Astra final re-review, C).
		{"rotation pending, serving console unreachable", map[string]any{"linked": true, "console": testServing, "account": "shop",
			"box": "box-1", "state": "connected", "apps": []any{}, "key_revocation": "pending",
			"serving_error": "Carloku couldn't update this link just now. Try again in a minute."},
			"linked to shop on " + testServing + "\n" +
				"Carloku couldn't update this link just now. Try again in a minute.\n" +
				strings.ReplaceAll(copyLinkStatusRotateUnconfirmed, "{console}", testServing) + "\n" +
				"connection: connected (box box-1)\n" +
				"no apps published\n"},
		// The serving console confirmed the new key (the home cleared the
		// flag and sent no key_revocation): nothing extra.
		{"rotation confirmed", map[string]any{"linked": true, "console": testServing, "account": "shop", "name": "pi",
			"box": "box-1", "state": "connected", "apps": []any{}},
			"linked to shop on " + testServing + " as pi\n" +
				"connection: connected (box box-1)\n" +
				"no apps published\n"},
		{"unlink pending", map[string]any{"linked": true, "console": testServing, "account": "shop", "name": "pi",
			"box": "box-1", "state": "connected", "apps": []any{}, "revocation": "pending"},
			"linked to shop on " + testServing + " as pi\n" +
				strings.ReplaceAll(copyLinkStatusUnlinkPending, "{console}", testServing) + "\n" +
				"connection: connected (box box-1)\n" +
				"no apps published\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := newFakeLinkConsole(t)
			fc.on("GET /api/cli/link", http.StatusOK, tc.wire)
			var out bytes.Buffer
			if err := linkStatus(context.Background(), fc.session(), &out); err != nil {
				t.Fatal(err)
			}
			if out.String() != tc.want {
				t.Fatalf("output:\n%s\nwant:\n%s", out.String(), tc.want)
			}
		})
	}
}

func TestLinkStatusRefusal(t *testing.T) {
	fc := newFakeLinkConsole(t)
	fc.on("GET /api/cli/link", http.StatusServiceUnavailable, map[string]string{"error": "this console has no registry, so it can't hold a link"})
	err := linkStatus(context.Background(), fc.session(), io.Discard)
	if err == nil || err.Error() != "this console has no registry, so it can't hold a link" {
		t.Fatalf("err = %v", err)
	}
}

// ---- carlos link publish / unpublish / rotate --------------------------------

func TestLinkPublish(t *testing.T) {
	fc := newFakeLinkConsole(t)
	fc.on("POST /api/cli/link/publications", http.StatusCreated, map[string]string{
		"app": "blog", "url": "https://blog.shop.example.com", "home_account": "bab", "home_app": "shop"})
	var out bytes.Buffer
	if err := linkPublish(context.Background(), fc.session(), "shop", "bab", "blog", &out); err != nil {
		t.Fatal(err)
	}
	if want := "published blog at https://blog.shop.example.com\n"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
	b := fc.body("POST /api/cli/link/publications")
	if b["app"] != "shop" || b["account"] != "bab" || b["name"] != "blog" {
		t.Fatalf("body = %v", b)
	}
	// An already-published name answers 200; same output.
	fc.on("POST /api/cli/link/publications", http.StatusOK, map[string]string{"app": "shop", "url": "https://shop.shop.example.com"})
	out.Reset()
	if err := linkPublish(context.Background(), fc.session(), "shop", "", "", &out); err != nil {
		t.Fatal(err)
	}
	if want := "published shop at https://shop.shop.example.com\n"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
	if b := fc.body("POST /api/cli/link/publications"); b["account"] != "" || b["name"] != "" {
		t.Fatalf("body = %v, want empty account and name for the console's defaults", b)
	}
}

func TestLinkPublishRefused(t *testing.T) {
	fc := newFakeLinkConsole(t)
	msg := "shop is a static site. only apps with instances can be published for now"
	fc.on("POST /api/cli/link/publications", http.StatusConflict, map[string]string{"error": msg})
	var out bytes.Buffer
	err := linkPublish(context.Background(), fc.session(), "shop", "", "", &out)
	if err == nil || err.Error() != msg {
		t.Fatalf("err = %v, want %q", err, msg)
	}
	if out.Len() != 0 {
		t.Fatalf("printed %q on a refusal", out.String())
	}
}

func TestLinkUnpublish(t *testing.T) {
	fc := newFakeLinkConsole(t)
	fc.on("DELETE /api/cli/link/publications/blog", http.StatusOK, map[string]string{
		"app": "blog", "url": "https://blog.shop.example.com"})
	var out bytes.Buffer
	if err := linkUnpublish(context.Background(), fc.session(), "blog", &out); err != nil {
		t.Fatal(err)
	}
	if want := "unpublished blog. https://blog.shop.example.com no longer serves it\n"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
	if got := fc.seen(); len(got) != 1 || got[0] != "DELETE /api/cli/link/publications/blog" {
		t.Fatalf("requests = %v", got)
	}

	fc.on("DELETE /api/cli/link/publications/gone", http.StatusNotFound, map[string]string{"error": "no published app called gone"})
	if err := linkUnpublish(context.Background(), fc.session(), "gone", io.Discard); err == nil || err.Error() != "no published app called gone" {
		t.Fatalf("err = %v", err)
	}
}

func TestLinkRotate(t *testing.T) {
	fc := newFakeLinkConsole(t)
	fc.on("POST /api/cli/link/rotate", http.StatusOK, map[string]bool{"rotated": true})
	var out bytes.Buffer
	if err := linkRotate(context.Background(), fc.session(), &out); err != nil {
		t.Fatal(err)
	}
	if want := "replaced the link's key. the old key no longer works\n"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
	// The serving console's hub may still accept the old key (Astra final
	// review, Important 3): the home console's pending answer, exactly as
	// handleAPIHomeLinkRotate writes it (TestRotatePendingCarriedToTheHome),
	// prints the pending line and never LD-C64.
	fc.on("POST /api/cli/link/rotate", http.StatusOK, map[string]any{"rotated": true, "revocation": "pending", "console": testServing})
	out.Reset()
	if err := linkRotate(context.Background(), fc.session(), &out); err != nil {
		t.Fatal(err)
	}
	if want := strings.ReplaceAll(copyLinkRotatePending, "{console}", testServing) + "\n"; out.String() != want {
		t.Fatalf("pending output %q, want %q", out.String(), want)
	}
	if strings.Contains(out.String(), copyLD64) || strings.Contains(out.String(), "no longer works") {
		t.Fatalf("a pending rotation printed LD-C64: %q", out.String())
	}
	msg := "this deployment is not linked. link it with carlos link create --to <console URL>"
	fc.on("POST /api/cli/link/rotate", http.StatusConflict, map[string]string{"error": msg})
	if err := linkRotate(context.Background(), fc.session(), io.Discard); err == nil || err.Error() != msg {
		t.Fatalf("err = %v", err)
	}
}

// ---- carlos link remove --------------------------------------------------------

func TestLinkRemove(t *testing.T) {
	fc := newFakeLinkConsole(t)
	fc.on("DELETE /api/cli/link", http.StatusOK, map[string]any{"account": "shop", "console": testServing, "local": false})
	var out bytes.Buffer
	if err := linkRemove(context.Background(), fc.session(), false, &out); err != nil {
		t.Fatal(err)
	}
	want := "unlinked from shop on " + testServing + ". the published apps are offline there now and still run here\n"
	if out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
	if got := fc.seen(); len(got) != 1 || got[0] != "DELETE /api/cli/link" {
		t.Fatalf("requests = %v, want a DELETE with no query", got)
	}
}

func TestLinkRemoveLocal(t *testing.T) {
	fc := newFakeLinkConsole(t)
	fc.on("DELETE /api/cli/link", http.StatusOK, map[string]any{"account": "shop", "console": testServing, "local": true})
	var out bytes.Buffer
	if err := linkRemove(context.Background(), fc.session(), true, &out); err != nil {
		t.Fatal(err)
	}
	if want := "forgot the link here. Carloku still lists it: unlink it on the account's Fleet tab\n"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
	if got := fc.seen(); len(got) != 1 || got[0] != "DELETE /api/cli/link?local=1" {
		t.Fatalf("requests = %v, want DELETE /api/cli/link?local=1", got)
	}
}

func TestLinkRemovePending(t *testing.T) {
	fc := newFakeLinkConsole(t)
	msg := testServing + " has unlinked this deployment but has not cut its connection yet, and keeps trying by itself. run carlos link remove again to finish here"
	fc.on("DELETE /api/cli/link", http.StatusAccepted, map[string]string{"revocation": "pending", "message": msg})
	var out bytes.Buffer
	if err := linkRemove(context.Background(), fc.session(), false, &out); err != nil {
		t.Fatalf("a pending unlink is not a failure: %v", err)
	}
	if out.String() != msg+"\n" {
		t.Fatalf("output %q, want the console's message", out.String())
	}

	// A console that sends no message still gets the hint to run it again.
	fc.on("DELETE /api/cli/link", http.StatusAccepted, map[string]string{"revocation": "pending"})
	out.Reset()
	if err := linkRemove(context.Background(), fc.session(), false, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != copyLinkRemovePending+"\n" || !strings.Contains(copyLinkRemovePending, "carlos link remove again") {
		t.Fatalf("output %q", out.String())
	}
}

func TestLinkRemoveRefused(t *testing.T) {
	fc := newFakeLinkConsole(t)
	msg := testServing + " no longer accepts this deployment's link. forget it here with carlos link remove --local, then unlink it on the account's Fleet tab"
	fc.on("DELETE /api/cli/link", http.StatusBadGateway, map[string]string{"error": msg})
	var out bytes.Buffer
	if err := linkRemove(context.Background(), fc.session(), false, &out); err == nil || err.Error() != msg {
		t.Fatalf("err = %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("printed %q on a refusal", out.String())
	}
}

// ---- carlos links ls -----------------------------------------------------------

func TestLinksList(t *testing.T) {
	fc := newFakeLinkConsole(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	seen := now.Add(-90 * time.Second)
	yes, no := true, false
	fc.on("GET /api/cli/links/bab", http.StatusOK, map[string]any{"links": []map[string]any{
		{"id": "0123456789ab", "name": "pi", "created_by": "a@example.com", "created_at": now, "reachable": yes,
			"last_seen": seen, "removing": false,
			"apps": []map[string]string{{"app": "blog", "url": "https://blog.bab.example.com"}, {"app": "demo", "url": "https://demo.bab.example.com"}}},
		{"id": "0123456789ac", "name": "nas", "created_by": "a@example.com", "created_at": now, "reachable": no,
			"removing": false, "apps": []any{}},
		{"id": "0123456789ad", "name": "old", "created_by": "a@example.com", "created_at": now, "reachable": nil,
			"removing": true, "revocation": "pending", "apps": []map[string]string{{"app": "shop", "url": "https://shop.bab.example.com"}}},
		{"id": "0123456789ae", "name": "gone", "created_by": "a@example.com", "created_at": now, "reachable": no,
			"removing": true, "apps": []map[string]string{{"app": "wiki", "url": "https://wiki.bab.example.com"}}},
		{"id": "0123456789af", "name": "dim", "created_by": "a@example.com", "created_at": now, "reachable": nil,
			"removing": true, "revocation": "unknown", "apps": []any{}},
	}})
	var out bytes.Buffer
	if err := linksList(context.Background(), fc.session(), apiAcct{Seg: "bab"}, &out, now); err != nil {
		t.Fatal(err)
	}
	// The three removing states stay apart (Fable final review): the hub
	// has not cut "old" yet, has cut "gone", and could not be read for "dim".
	want := "DEPLOYMENT  REACHABLE                   LAST SEEN  APP   URL\n" +
		"pi          yes                         1m30s ago  blog  https://blog.bab.example.com\n" +
		"pi          yes                         1m30s ago  demo  https://demo.bab.example.com\n" +
		"nas         no                          -          -     -\n" +
		"old         removing, may still answer  -          shop  https://shop.bab.example.com\n" +
		"gone        removing, offline           -          wiki  https://wiki.bab.example.com\n" +
		"dim         removing, not checked       -          -     -\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	if got := fc.seen(); len(got) != 1 || got[0] != "GET /api/cli/links/bab" {
		t.Fatalf("requests = %v", got)
	}
}

func TestLinksListEmptyExactAndRefused(t *testing.T) {
	fc := newFakeLinkConsole(t)
	fc.on("GET /api/cli/links/bab", http.StatusOK, map[string]any{"links": []any{}})
	var out bytes.Buffer
	if err := linksList(context.Background(), fc.session(), apiAcct{Seg: "bab", Exact: true}, &out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if out.String() != "no linked deployments\n" {
		t.Fatalf("output %q", out.String())
	}
	if got := fc.seen(); len(got) != 1 || got[0] != "GET /api/cli/links/bab?exact=sqid" {
		t.Fatalf("requests = %v", got)
	}
	fc.on("GET /api/cli/links/bab", http.StatusServiceUnavailable, map[string]string{"error": "Your linked deployments could not be read just now."})
	if err := linksList(context.Background(), fc.session(), apiAcct{Seg: "bab"}, io.Discard, time.Now()); err == nil ||
		err.Error() != "Your linked deployments could not be read just now." {
		t.Fatalf("err = %v", err)
	}
}

// ---- the verbs end to end: flags on either side, the session -----------------

func TestLinkVerbsParseFlagsAfterTheirArgument(t *testing.T) {
	o, err := linkPublishArgs([]string{"shop", "--name", "blog", "--account", "bab"})
	if err != nil || o.app != "shop" || o.name != "blog" || o.account != "bab" {
		t.Fatalf("publish args = %+v, %v", o, err)
	}
	o, err = linkPublishArgs([]string{"--account", "bab", "shop"})
	if err != nil || o.app != "shop" || o.account != "bab" || o.name != "" {
		t.Fatalf("publish args = %+v, %v", o, err)
	}
	for _, bad := range [][]string{nil, {"shop", "blog"}} {
		if _, err := linkPublishArgs(bad); err == nil || err.Error() != copyLD67 {
			t.Fatalf("publish %q: err = %v, want the usage", bad, err)
		}
	}
	if _, err := linkCreateArgs([]string{"--name", "pi"}); err == nil || err.Error() != copyLD67 {
		t.Fatalf("create without --to: err = %v, want the usage", err)
	}
	c, err := linkCreateArgs([]string{"--to", testServing, "--name", "pi"})
	if err != nil || c.to != testServing || c.name != "pi" {
		t.Fatalf("create args = %+v, %v", c, err)
	}
}

func TestLinkVerbsRunThroughTheSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONSOLE", "")
	t.Setenv("CARLOS_SERVICE_TOKEN", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Chdir(t.TempDir())
	creds := home + "/carlos-credentials"
	t.Setenv("CARLOS_CREDENTIALS", creds)
	fc := newFakeLinkConsole(t)
	writeTestCredential(t, creds, fc.ts.URL)
	fc.on("POST /api/cli/link/publications", http.StatusCreated, map[string]string{"app": "blog", "url": "https://blog.shop.example.com"})
	fc.on("GET /api/cli/links/bab", http.StatusOK, map[string]any{"links": []any{}})
	buf := captureStdout(t)

	RunLink([]string{"publish", "shop", "--name", "blog"})
	RunLinks([]string{"ls", "--account", "bab"})

	if b := fc.body("POST /api/cli/link/publications"); b["app"] != "shop" || b["name"] != "blog" {
		t.Fatalf("publish body = %v", b)
	}
	want := "published blog at https://blog.shop.example.com\nno linked deployments\n"
	if buf.String() != want {
		t.Fatalf("stdout %q, want %q", buf.String(), want)
	}
}

func TestLinkCopyIsTheDeck(t *testing.T) {
	for id, got := range map[string]string{
		"LD-C32": copyLD32, "LD-C33": copyLD33, "LD-C52": copyLD52, "LD-C53": copyLD53, "LD-C54": copyLD54,
		"LD-C55": copyLD55, "LD-C56": copyLD56, "LD-C58": copyLD58, "LD-C59": copyLD59, "LD-C60": copyLD60,
		"LD-C61": copyLD61, "LD-C62": copyLD62, "LD-C63": copyLD63, "LD-C64": copyLD64, "LD-C65": copyLD65,
		"LD-C66": copyLD66, "LD-C67": copyLD67, "LD-C68": copyLD68,
	} {
		want := deckLine(t, id)
		if got != want {
			t.Errorf("%s = %q, deck says %q", id, got, want)
		}
	}
	// LD-C57's alternatives are the three states it fills in.
	want57 := deckLine(t, "LD-C57")
	for _, st := range []string{copyLD57Connected, copyLD57Reconnecting, copyLD57NotConnected} {
		if !strings.Contains(want57, st) {
			t.Errorf("LD-C57 state %q is not in the deck's %q", st, want57)
		}
	}
	if got := strings.Replace(copyLD57, "{state}", "{connected | reconnecting | not connected}", 1); got != want57 {
		t.Errorf("LD-C57 = %q, deck says %q", got, want57)
	}
}

// deckLine is the draft column of the deck row id, with the table's
// escaped pipes unescaped.
func deckLine(t *testing.T, id string) string {
	t.Helper()
	raw, err := readDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "| "+id+" |") {
			continue
		}
		line = strings.ReplaceAll(line, `\|`, "\x00")
		cells := strings.Split(line, "|")
		if len(cells) < 5 {
			t.Fatalf("deck row %s is malformed", id)
		}
		return strings.ReplaceAll(strings.TrimSpace(cells[3]), "\x00", "|")
	}
	t.Fatalf("no deck row %s", id)
	return ""
}

func readDeck() (string, error) {
	raw, err := os.ReadFile("docs/drafts/linked-deployments-copy/deck.md")
	return string(raw), err
}
