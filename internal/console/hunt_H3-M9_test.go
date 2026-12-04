package console

import (
	"context"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// hunt H3-M9 (Opus verifier). The fleet already reports v0.19.0. Whoever
// controls latest.txt (apt.carlosframework.com) serves "v0.18.0", a real,
// correctly signed older release; Latest (publicrelease/feed.go:67) checks only
// the tag's shape. The operator runs `carlos system update` with no version,
// and runSystemUpdate (apisystemupdate.go:485) promotes whatever latest.txt
// named: layoutDowngradeBlocked runs only for a NAMED version
// (apisystemupdate.go:378). SECURE: "latest" never resolves to a release older
// than the one the channel's boxes already run.
func TestHunt_H3_M9_UnsignedLatestPushesADowngrade(t *testing.T) {
	fx := newConsoleFixture(t)
	systemFeed(t, fx, map[string][]byte{"carlos-linux-arm64": []byte("ELF arm64 v0.18.0")}) // latest.txt says v0.18.0
	seedBox(t, fx, "ie", "linux-arm64", "canary", "v0.19.0")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-hunt-m9")
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "canary"}, owner)
	if st != http.StatusOK {
		t.Fatalf("update = %d %v", st, out)
	}
	job := waitJob(t, fx, owner, str(t, out, "job"))
	p, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "canary")
	if err == nil && p.Current.Version == "v0.18.0" {
		t.Fatalf("H3-M9: with every box on v0.19.0, an unsigned latest.txt made the console point router/canary at %s (job %v)",
			p.Current.Version, job)
	}
}
