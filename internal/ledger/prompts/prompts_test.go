package prompts

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
	"github.com/carlosframework/platform/internal/ledger/prompts/transcript"
)

func TestCapsAreTheWriteDoorsOwn(t *testing.T) {
	if MaxCorpusFile != ledger.MaxBlob {
		t.Fatalf("MaxCorpusFile is %d, the write door's blob cap is %d — nothing may exceed the door that has to accept it", MaxCorpusFile, ledger.MaxBlob)
	}
	if MaxPromptsShard*2 != ledger.MaxBlob {
		t.Fatalf("the shard cap %d is not half the blob cap %d", MaxPromptsShard, ledger.MaxBlob)
	}
	if LedgerName != "prompts" {
		t.Fatalf("LedgerName is %q", LedgerName)
	}
}

// TestCorpusTurnHasNowhereToPutAReply is transcript's own trick, applied one
// layer out: the PUBLISHED turn struct has no field an assistant's reply text
// could land in, so "the corpus carries no reply text" is a property of the
// type rather than of a line of code somebody has to remember.
func TestCorpusTurnHasNowhereToPutAReply(t *testing.T) {
	raw, err := json.Marshal(corpusTurn{N: 2, Role: "assistant", TS: "2026-08-03T09:14:31Z", Gist: "g", Tools: []string{"Bash"}})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"n": true, "role": true, "ts": true, "text": true, "gist": true, "tools": true}
	for k := range got {
		if !allowed[k] {
			t.Fatalf("corpusTurn grew the key %q — the published line shape is an allowlist", k)
		}
	}
	if _, ok := got["text"]; ok {
		t.Fatalf("an assistant turn serialised a text key: %s", raw)
	}
}

func TestUserTurnPublishesTextAndNoGist(t *testing.T) {
	raw, err := json.Marshal(corpusTurn{N: 1, Role: "user", TS: "2026-08-03T09:14:02Z", Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "gist") || strings.Contains(string(raw), "tools") {
		t.Fatalf("a user turn carries a gist or tool names: %s", raw)
	}
	if !strings.Contains(string(raw), `"text":"hello"`) {
		t.Fatalf("a user turn lost its text: %s", raw)
	}
}

func TestTruncateNeverSplitsAMarker(t *testing.T) {
	mark := redact.Mark(redact.APIKey)
	for cut := 1; cut < 60; cut++ {
		s := strings.Repeat("a", 20) + mark + strings.Repeat("b", 40)
		got := truncate(s, cut)
		if len(got) > cut {
			t.Fatalf("truncate(%d) returned %d bytes", cut, len(got))
		}
		if strings.Contains(got, "⟦") && !strings.Contains(got, mark) {
			t.Fatalf("truncate(%d) split a marker: %q", cut, got)
		}
		if strings.Contains(got, "⟧") && !strings.Contains(got, mark) {
			t.Fatalf("truncate(%d) kept a marker's tail: %q", cut, got)
		}
	}
}

func TestTruncateStaysOnRuneBoundaries(t *testing.T) {
	s := strings.Repeat("é", 40)
	for cut := 1; cut < 80; cut++ {
		got := truncate(s, cut)
		if !utf8.ValidString(got) {
			t.Fatalf("truncate(%d) produced invalid UTF-8: %q", cut, got)
		}
	}
}

func TestTruncateLeavesShortTextAlone(t *testing.T) {
	if got := truncate("short", 240); got != "short" {
		t.Fatalf("truncate mangled a short string: %q", got)
	}
}

func TestPromptTextCapIsTheReadersOwn(t *testing.T) {
	// The published per-prompt cap belongs to the reader (it is what a prompt
	// shard was measured against); restating it here would let the two drift.
	if promptTextCap != transcript.MaxPromptText {
		t.Fatalf("the prompt text cap is %d, the reader's is %d", promptTextCap, transcript.MaxPromptText)
	}
	if snippetCap != transcript.MaxSnippet {
		t.Fatalf("the snippet cap is %d, the reader's is %d", snippetCap, transcript.MaxSnippet)
	}
}

func TestShardNamesSortInOrder(t *testing.T) {
	got := []string{shardName(0), shardName(1), shardName(10)}
	want := []string{"prompts-000.json", "prompts-001.json", "prompts-010.json"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("shardName(%d) is %q, want %q", i, got[i], want[i])
		}
	}
}

func TestSkipMapOmitsZeroes(t *testing.T) {
	got := skipMap(transcript.SkipCounts{ToolResults: 2, Overlong: 1})
	if len(got) != 2 || got["tool_results"] != 2 || got["overlong"] != 1 {
		t.Fatalf("skipMap: %v", got)
	}
	if len(skipMap(transcript.SkipCounts{})) != 0 {
		t.Fatal("a clean session got a skipped map full of zeroes")
	}
}
