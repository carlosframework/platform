package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/startwords"
)

func refusedRecord(reason string, f startwords.Facts) apiInstanceRecord {
	r := apiInstanceRecord{StartRefusal: &apiStartRefusal{Reason: reason, Facts: f}}
	r.Host, r.Channel = "a.example.com", "edge"
	return r
}

// The REASON column: a refused start comes first, except that "may be one of
// them" gives way to a refusal the console is sure of.
func TestReasonCellShowsARefusedStart(t *testing.T) {
	config := &apiConfigRefusal{Reason: "missing", Count: 1}
	for _, tc := range []struct {
		reason string
		config *apiConfigRefusal
		want   string
	}{
		{startwords.NoSavedCopy, nil, startwords.Short(startwords.NoSavedCopy)},
		{startwords.NoSavedCopy, config, startwords.Short(startwords.NoSavedCopy)},
		{startwords.NotListed, nil, startwords.Short(startwords.NotListed)},
		{startwords.NotListed, config, configRefusalReason(apiInstanceRecord{ConfigRefusal: config})},
		{"a reason from\x1b[2J next year", nil, startRefusalUnknown},
	} {
		r := refusedRecord(tc.reason, startwords.Facts{})
		r.ConfigRefusal = tc.config
		if got := reasonCell(r); got != tc.want {
			t.Errorf("%q with config %v: %q, want %q", tc.reason, tc.config, got, tc.want)
		}
	}
}

func TestInstancesListPrintsWhatToDo(t *testing.T) {
	facts := startwords.Facts{App: "shop", Host: "a.example.com", Channel: "edge", Version: "v12", Path: []string{"edge"}}
	var out bytes.Buffer
	printStartAdvice(&out, []apiInstanceRecord{{}, refusedRecord(startwords.NoSavedCopy, facts), refusedRecord(startwords.NotListed, facts)})
	for _, want := range []string{"\na.example.com was tied or moved", "  1. Ship the release again",
		"\n       carlos ship --from-release v12 --app shop --version v12-stateless --stateless\n", "contact support"} {
		if strings.Count(out.String(), want) != 1 {
			t.Errorf("want %q once in:\n%s", want, out.String())
		}
	}
	// A fact that is not a plain word takes every command with it.
	facts.Version = "v12; rm x"
	out.Reset()
	printStartAdvice(&out, []apiInstanceRecord{refusedRecord(startwords.NoSavedCopy, facts)})
	if strings.Contains(out.String(), "rm x") || strings.Contains(out.String(), "carlos ship") || !strings.Contains(out.String(), "contact support") {
		t.Errorf("an unsafe version:\n%s", out.String())
	}
}

// A dry run that could tie it says so when no saved copy is known.
func TestLabelDryRunPrintsNoSavedCopy(t *testing.T) {
	var ans instanceLabelAnswer
	if err := json.Unmarshal([]byte(`{"host":"a.example.com","fleet":"acme","agree":true,"serving_box":"pi-1","box":"pi-1","eligible":true,
		"no_saved_copy":[`+askA+`],"silent_boxes":["pi-3"]}`), &ans); err != nil {
		t.Fatal(err)
	}
	render := func() string {
		var out bytes.Buffer
		if err := renderInstanceLabel(&out, "shop", "a.example.com", false, nil, &ans, time.Now()); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := render(); !strings.Contains(got, msgUnsavedHeading+"\n  a.example.com  shop\n"+askTie+"\n") || !strings.Contains(got, "pi-3") || strings.Contains(got, "[y/N]") {
		t.Errorf("dry run:\n%s", got)
	}
	ans.NoSavedCopy = nil
	if got := render(); strings.Contains(got, msgUnsavedHeading) {
		t.Errorf("a known copy:\n%s", got)
	}
}
