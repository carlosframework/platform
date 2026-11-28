package console

import (
	"context"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The floor under a resolved latest (hunt H6-M3) is only that: re-promoting
// the release the channel already serves is idempotent, and the same older
// tag typed as --version stays the deliberate step back it always was.
func TestResolvedLatestFloorLeavesTypedVersionsAlone(t *testing.T) {
	fx := newConsoleFixture(t)
	feed := newHuntFeed(t, fx)
	feed.publish("v0.30.0", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.30.0 arm64")})
	feed.publish("v0.30.1", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.30.1 arm64")})
	seedBox(t, fx, "ie", "linux-arm64", "stable", "v0.30.0")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-hunt-m3b")
	feed.setLatest("v0.30.1")
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("setup: latest over an empty channel: %v", job)
	}
	// The same release again, resolved: not a step back.
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("the same release resolved again: %v", job)
	}
	// Typed, the older release is the operator's deliberate choice.
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "version": "v0.30.0", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("a typed --version step back was refused: %v", job)
	}
	p, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable")
	if err != nil || p.Current.Version != "v0.30.0" {
		t.Fatalf("pointer after the typed step back = %+v, %v", p, err)
	}
	// And the refusal names what it compared, so the operator knows the way
	// back is --version or rollback.
	feed.setLatest("v0.29.9")
	job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "spread": "0s"})
	if e, _ := job["error"].(string); e == "" || !strings.Contains(e, "v0.29.9, below the v0.30.0") || !strings.Contains(e, "--version") {
		t.Fatalf("refusal = %q", e)
	}
}

// The CLI resolves latest.txt itself and the operator confirms that tag
// (hunt H6-M3, Astra P2-7): the request carries the confirmed tag with
// "latest": true. The console promotes exactly that tag, never a second
// resolution of the feed, and still holds it to the resolved-latest floor:
// a confirmed latest below the release the channel serves is refused as a
// typed --version would not be.
func TestConfirmedLatestPromotesTheConfirmedTagAndKeepsTheFloor(t *testing.T) {
	fx := newConsoleFixture(t)
	feed := newHuntFeed(t, fx)
	feed.publish("v0.30.0", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.30.0 arm64")})
	feed.publish("v0.30.1", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.30.1 arm64")})
	feed.publish("v0.30.2", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.30.2 arm64")})
	seedBox(t, fx, "ie", "linux-arm64", "stable", "v0.30.0")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-hunt-m3c")
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "version": "v0.30.0", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("setup: %v", job)
	}
	// The operator confirmed v0.30.1; the feed has moved on since.
	feed.setLatest("v0.30.2")
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "version": "v0.30.1", "latest": true, "spread": "0s"}); job["error"] != "" {
		t.Fatalf("the confirmed latest: %v", job)
	}
	p, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable")
	if err != nil || p.Current.Version != "v0.30.1" {
		t.Fatalf("pointer = %+v, %v; want the confirmed v0.30.1", p, err)
	}
	// A confirmed latest below the channel's release is refused.
	job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "version": "v0.30.0", "latest": true, "spread": "0s"})
	if e, _ := job["error"].(string); !strings.Contains(e, "v0.30.0, below the v0.30.1") {
		t.Fatalf("a confirmed latest below the channel = %q, want the resolved-latest refusal", e)
	}
	if p, _, _ := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable"); p.Current.Version != "v0.30.1" {
		t.Fatalf("the refused latest moved the pointer to %s", p.Current.Version)
	}
}
