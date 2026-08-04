package store

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/ledger/prompts/transcript"
)

func TestSummaryKeyIncludesTurnCount(t *testing.T) {
	st, _ := openTestStore(t, "contributor")

	key3 := idUUID + ":3"
	if err := st.SaveSummaries(map[string]string{key3: "did three things"}); err != nil {
		t.Fatalf("SaveSummaries: %v", err)
	}
	m, err := st.Summaries()
	if err != nil {
		t.Fatalf("Summaries: %v", err)
	}
	if m[key3] != "did three things" {
		t.Fatalf("missing summary at %q: %+v", key3, m)
	}

	// The session grows to 4 turns: a fresh build writes under the NEW key
	// (turn count baked in), which is what makes a summary invalidate when
	// its session grows — store itself enforces nothing here, the changed
	// key IS the invalidation.
	key4 := idUUID + ":4"
	m[key4] = "did four things"
	if err := st.SaveSummaries(m); err != nil {
		t.Fatalf("SaveSummaries (grown): %v", err)
	}
	m2, err := st.Summaries()
	if err != nil {
		t.Fatalf("Summaries (2nd): %v", err)
	}
	if m2[key4] != "did four things" {
		t.Errorf("missing grown summary: %+v", m2)
	}
	if _, stale := m2[key3]; !stale {
		t.Errorf("expected the stale 3-turn key to still be present until a caller prunes it: %+v", m2)
	}
}

func TestGistKeyIsTurnOrdinalOnly(t *testing.T) {
	st, _ := openTestStore(t, "contributor")

	if err := st.SaveGists(idUUID, map[string]string{"1": "a reply gist"}); err != nil {
		t.Fatalf("SaveGists: %v", err)
	}
	g, err := st.Gists(idUUID)
	if err != nil {
		t.Fatalf("Gists: %v", err)
	}
	if g["1"] != "a reply gist" {
		t.Fatalf("gist not at ordinal-only key %q: %+v", "1", g)
	}
	// No composite "<id>:<n>" key crept in: the session id is already the
	// file (gists/<id>.json), so the map key inside it is the ordinal alone.
	for k := range g {
		if strings.Contains(k, idUUID) {
			t.Errorf("gist key %q embeds the session id — the file already does that", k)
		}
	}

	// A fresh id starts with an empty, not-an-error, gist map — a session
	// that has never been summarised is a normal state, not a fault.
	empty, err := st.Gists(idAgent)
	if err != nil {
		t.Fatalf("Gists (never saved): %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("Gists(idAgent) = %+v, want empty", empty)
	}
}

func TestGistsSurviveSessionGrowth(t *testing.T) {
	st, _ := openTestStore(t, "contributor")

	if err := st.SaveGists(idUUID, map[string]string{"1": "gist one", "2": "gist two"}); err != nil {
		t.Fatalf("SaveGists: %v", err)
	}

	// The retained session grows — more turns saved under the same id.
	// Gists key on turn ordinal alone (design decision 4), so growth must
	// not touch anything already cached.
	grown := []transcript.Turn{
		{N: 1, Role: "user", TS: "t1", Text: "one"},
		{N: 2, Role: "assistant", TS: "t2", Text: "two"},
		{N: 3, Role: "user", TS: "t3", Text: "three"},
	}
	if err := st.SaveSession(idUUID, grown); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	g, err := st.Gists(idUUID)
	if err != nil {
		t.Fatalf("Gists after growth: %v", err)
	}
	if g["1"] != "gist one" || g["2"] != "gist two" {
		t.Errorf("cached gists did not survive session growth: %+v", g)
	}
}
