package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestSystemIncidentsPrint: the approved layout, line for line.
func TestSystemIncidentsPrint(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	var v systemIncidentsView
	body := `{"checks":{"state":"ok"},"incidents":[
 {"id":412,"level":"warning","state":"firing","title":"Restore test not running","since":"2026-12-09T15:30:00Z",
  "members":["annie-welding"],"account":"bds","account_name":"oficina","app":"alta",
  "reason":"nothing has been copied yet","what_to_do":"Check the reason above."},
 {"id":409,"level":"warning","state":"quiet","title":"High CPU use","since":"2026-12-15T08:00:00Z","members":["box-a"]},
 {"id":398,"level":"incident","state":"closed","title":"Disk nearly full","since":"2026-12-14T08:00:00Z",
  "closed_at":"2026-12-15T06:48:00Z","members":["box-b","box-c"]}]}`
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printSystemIncidents(&out, v, now)
	want := "2 open incidents\n" +
		"\nwarning Restore test not running open 5d17h #412\n" +
		"   Affected    oficina / alta, on annie-welding\n" +
		"   Reason      nothing has been copied yet\n" +
		"   What to do  Check the reason above.\n" +
		"\nwarning High CPU use on and off, quiet now #409\n" +
		"   Affected  box-a\n" +
		"\nincident Disk nearly full closed 2h12m ago #398\n" +
		"   Affected  box-b, box-c\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// TestSystemIncidentsChecksWarn: a list nothing was checking says so above
// the heading, and one incident or none reads right.
func TestSystemIncidentsChecksWarn(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	ran := now.Add(-3*time.Hour - 12*time.Minute)
	for _, tc := range []struct {
		state string
		n     int
		want  string
	}{
		{"ok", 0, "No open incidents\n"},
		{"ok", 1, "1 open incident\n"},
		{"failed", 0, "The last alert check failed, so this list may be out of date.\nNo open incidents\n"},
		{"late", 0, "The alert checks last ran 3h12m ago, so this list may be out of date.\nNo open incidents\n"},
		{"not_run", 0, "The alert checks haven't run since the console started, so this list may be out of date.\nNo open incidents\n"},
		{"off", 0, "This console doesn't run alert checks.\nNo open incidents\n"},
		{"something-new", 0, "The last alert check failed, so this list may be out of date.\nNo open incidents\n"},
	} {
		var v systemIncidentsView
		v.Checks.State, v.Checks.LastRan = tc.state, &ran
		for range tc.n {
			v.Incidents = append(v.Incidents, systemIncidentRow{ID: 1, Level: "warning", State: "firing", Title: "Disk nearly full", Since: now})
		}
		var out bytes.Buffer
		printSystemIncidents(&out, v, now)
		if got, _, _ := strings.Cut(out.String(), "\n\n"); got+"\n" != tc.want && out.String() != tc.want {
			t.Errorf("%s/%d:\n%s\nwant it to open:\n%s", tc.state, tc.n, out.String(), tc.want)
		}
	}
}

// TestSystemIncidentsDoor: one GET, closed only when asked, a refusal an
// error; and control characters from the console never reach the terminal.
func TestSystemIncidentsDoor(t *testing.T) {
	if verb, _, _ := systemVerb([]string{"incidents"}); verb != "incidents" {
		t.Fatalf("systemVerb = %q", verb)
	}
	var asked []string
	get := func(status int) roleGet {
		return func(_ context.Context, path string) (int, []byte, error) {
			asked = append(asked, path)
			return status, []byte(`{"error":"nope"}`), nil
		}
	}
	if _, err := systemIncidentsBody(context.Background(), get(http.StatusOK), false); err != nil {
		t.Fatal(err)
	}
	if _, err := systemIncidentsBody(context.Background(), get(http.StatusOK), true); err != nil {
		t.Fatal(err)
	}
	if _, err := systemIncidentsBody(context.Background(), get(http.StatusNotFound), false); err == nil {
		t.Fatal("a refusal was not an error")
	}
	if strings.Join(asked, " ") != "/api/cli/system/incidents /api/cli/system/incidents?closed=1 /api/cli/system/incidents" {
		t.Fatalf("asked %v", asked)
	}
	var out bytes.Buffer
	v := systemIncidentsView{Incidents: []systemIncidentRow{{ID: 1, Level: "warning", State: "firing",
		Title: "evil\x1b]52;c;x\x07", WhatToDo: "run\x1b[2J this", Members: []string{"box\x00"}}}}
	v.Checks.State = "ok"
	printSystemIncidents(&out, v, time.Now())
	if strings.ContainsAny(out.String(), "\x1b\x07\x00") {
		t.Fatalf("control characters printed: %q", out.String())
	}
}

// TestSystemIncidentsJSONAndRefusalAreClean: --json prints the same JSON
// with nothing that steers a terminal, a body that is not JSON is refused,
// and a refusal whose words are not fit to print says only its status.
func TestSystemIncidentsJSONAndRefusalAreClean(t *testing.T) {
	body := []byte("{\"title\":\"a\u202eb\U0001F600\u2028\",\"n\":1}")
	out := incidentsJSON(body)
	if !json.Valid(out) {
		t.Fatalf("not JSON: %q", out)
	}
	if strings.ContainsAny(string(out), "\u202e\u2028") {
		t.Fatalf("unprintable runes printed: %q", out)
	}
	var a, b any
	if err := json.Unmarshal(body, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("meaning changed: %v vs %v", a, b)
	}
	ok := func(status int, body string) roleGet {
		return func(context.Context, string) (int, []byte, error) { return status, []byte(body), nil }
	}
	if _, err := systemIncidentsBody(context.Background(), ok(http.StatusOK, "\x1b[2J"), false); err == nil {
		t.Fatal("a body that is not JSON was printed")
	}
	_, err := systemIncidentsBody(context.Background(), ok(http.StatusForbidden, `{"error":"no \u001b]52;c;x\u0007"}`), false)
	if err == nil || strings.ContainsAny(err.Error(), "\x1b\x07") || !strings.Contains(err.Error(), "403") {
		t.Fatalf("refusal = %v", err)
	}
	_, err = systemIncidentsBody(context.Background(), ok(http.StatusForbidden, `{"error":"not yours"}`), false)
	if err == nil || err.Error() != "not yours" {
		t.Fatalf("plain refusal = %v", err)
	}
}
