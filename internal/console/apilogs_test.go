package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

func logsURL(fx *consoleFixture, acct, app, query string) string {
	u := fx.ts.URL + "/api/cli/apps/" + acct + "/" + app + "/logs"
	if query != "" {
		u += "?" + query
	}
	return u
}

// seedLogChunks ships a small timeline for titogo: an app line and a wake
// failure, recent enough for the default 1h window.
func seedLogChunks(t *testing.T, fx *consoleFixture, now time.Time) []applog.Record {
	t.Helper()
	recs := []applog.Record{
		{TS: now.Add(-10 * time.Minute), Box: "box1", Host: "titogo.example.com",
			Stream: applog.StreamApp, Msg: "listening on socket", Seq: 100,
			Fields: map[string]string{"request_id": "r1"}},
		{TS: now.Add(-5 * time.Minute), Box: "box1", Host: "titogo.example.com",
			Stream: applog.StreamPlatform, Level: applog.LevelError,
			Msg: "wake failed: nothing is promoted for this instance's channel", Seq: 101},
	}
	body, err := applog.EncodeChunk(recs)
	if err != nil {
		t.Fatal(err)
	}
	key := applog.ChunkKey(release.OpsAccount, "titogo", "box1", applog.HourOf(recs[0].TS), recs[0].Seq, len(body))
	if _, err := fx.rel.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
	return recs
}

// TestAPILogsTailFiltersAndFollow drives the endpoint end to end: default
// tail, stream/level/grep/field filters, and the cursor follow loop.
func TestAPILogsTailFiltersAndFollow(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-1")
	now := time.Now().UTC()
	seedLogChunks(t, fx, now)

	get := func(query string) logsResponse {
		t.Helper()
		status, _, body := rawReq(t, http.MethodGet, logsURL(fx, fx.sqid, "titogo", query), token, "")
		if status != http.StatusOK {
			t.Fatalf("GET ?%s = %d: %s", query, status, body)
		}
		var resp logsResponse
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("bad JSON: %v: %s", err, body)
		}
		return resp
	}

	// Default window: both records, oldest first, cursor present.
	resp := get("")
	if len(resp.Records) != 2 || resp.Records[0].Msg != "listening on socket" {
		t.Fatalf("tail: %+v", resp)
	}
	if resp.Cursor == "" || resp.Truncated {
		t.Fatalf("cursor/truncated: %+v", resp)
	}

	// Filters compose: stream, level, grep, field.
	if r := get("stream=platform"); len(r.Records) != 1 || r.Records[0].Level != "error" {
		t.Fatalf("stream filter: %+v", r.Records)
	}
	if r := get("level=error"); len(r.Records) != 1 {
		t.Fatalf("level filter: %+v", r.Records)
	}
	if r := get("grep=promoted"); len(r.Records) != 1 || r.Records[0].Stream != "platform" {
		t.Fatalf("grep filter: %+v", r.Records)
	}
	if r := get("field=request_id%3Dr1"); len(r.Records) != 1 || r.Records[0].Stream != "app" {
		t.Fatalf("field filter: %+v", r.Records)
	}
	if r := get("host=titogo.example.com"); len(r.Records) != 2 {
		t.Fatalf("host filter: %+v", r.Records)
	}
	if r := get("host=other.example.com"); len(r.Records) != 0 {
		t.Fatalf("host mismatch filter: %+v", r.Records)
	}

	// limit=1 tails to the NEWEST record and says truncated.
	r := get("limit=1")
	if len(r.Records) != 1 || r.Records[0].Stream != "platform" || !r.Truncated {
		t.Fatalf("limit tail: %+v", r)
	}

	// Follow: the cursor from the full read sees nothing new, keeps itself.
	full := get("")
	fr := get("cursor=" + full.Cursor)
	if len(fr.Records) != 0 || fr.Cursor != full.Cursor {
		t.Fatalf("follow at tip: %+v", fr)
	}
	// A new record lands; the same cursor now yields exactly it.
	extra := []applog.Record{{TS: now.Add(-time.Minute), Box: "box1",
		Host: "titogo.example.com", Stream: applog.StreamApp, Msg: "fresh line", Seq: 102}}
	body, err := applog.EncodeChunk(extra)
	if err != nil {
		t.Fatal(err)
	}
	key := applog.ChunkKey(release.OpsAccount, "titogo", "box1", applog.HourOf(extra[0].TS), 102, len(body))
	if _, err := fx.rel.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
	fr2 := get("cursor=" + full.Cursor)
	if len(fr2.Records) != 1 || fr2.Records[0].Msg != "fresh line" {
		t.Fatalf("follow after new record: %+v", fr2)
	}
}

// TestAPILogsRefusals: a non-member's read is the family's byte-identical
// 404; bad parameters name themselves in a 400.
func TestAPILogsRefusals(t *testing.T) {
	fx, _ := instanceFixture(t, "code-logs-2")
	eve := cliToken(t, fx, "eve@keymail.dev", "code-logs-eve")
	want := canonicalNotFound(t)
	status, h, body := rawReq(t, http.MethodGet, logsURL(fx, fx.sqid, "titogo", ""), eve, "")
	assertNotFound(t, "logs as non-member", want, status, h, body)

	_, token := func() (*consoleFixture, string) { return fx, cliToken(t, fx, "alice@keymail.dev", "code-logs-3") }()
	for _, q := range []string{"since=garbage", "stream=nope", "level=shouting", "grep=%5B", "field=nokey", "limit=zero"} {
		status, _, body := rawReq(t, http.MethodGet, logsURL(fx, fx.sqid, "titogo", q), token, "")
		if status != http.StatusBadRequest {
			t.Errorf("?%s = %d, want 400 (%s)", q, status, body)
		}
	}

	// An app with no logs at all: an empty list, not an error and not null.
	status, _, body = rawReq(t, http.MethodGet, logsURL(fx, fx.sqid, "titogo", ""), token, "")
	if status != http.StatusOK || !json.Valid([]byte(body)) {
		t.Fatalf("empty logs: %d %s", status, body)
	}
	var resp logsResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil || resp.Records == nil {
		t.Fatalf("records must be [], got %s", body)
	}
	_ = fmt.Sprintf("%v", resp)
}

// TestAppLogsPage: the console tab renders the same timeline — filters as
// GET params, member-gated like every app page, honest empty state.
func TestAppLogsPage(t *testing.T) {
	fx, _ := instanceFixture(t, "code-logs-page")
	now := time.Now().UTC()
	seedLogChunks(t, fx, now)
	fx.setUser("paul@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-logs-signin")

	status, _, body := get(t, c, fx.u("/apps/titogo/logs"))
	if status != http.StatusOK {
		t.Fatalf("logs page: %d %s", status, body)
	}
	for _, want := range []string{"listening on socket", "wake failed", "carlos logs --app titogo -f"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// Stream filter narrows.
	status, _, body = get(t, c, fx.u("/apps/titogo/logs?stream=platform"))
	if status != http.StatusOK || strings.Contains(body, "listening on socket") || !strings.Contains(body, "wake failed") {
		t.Fatalf("stream filter page: %d", status)
	}
	// Window with nothing in it: the honest empty state, still a 200.
	status, _, body = get(t, c, fx.u("/apps/titogo/logs?since=1ns"))
	if status != http.StatusOK || !strings.Contains(body, "No log lines in this window") {
		t.Fatalf("empty window page: %d", status)
	}
}
