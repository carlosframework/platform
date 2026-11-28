package console

import (
	"context"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestHunt_H4_M10_PipelineCannotBypassLegacyStableGate(t *testing.T) {
	fx, member := huntInstanceFixture(t, "hunt-m10")
	shipVersion(t, fx, "titogo", "abc1234")
	shipVersion(t, fx, "titogo", "def5678")
	if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "titogo", "stable", "def5678"); err != nil {
		t.Fatal(err)
	}
	base := fx.ts.URL + "/api/cli/apps/bab/titogo"
	body := map[string]string{"version": "abc1234", "channel": "stable"}
	if code, out := postJSON(t, base+"/promote", body, member); code != http.StatusForbidden {
		t.Fatalf("legacy stable control: %d %v", code, out)
	}
	code, out := putJSON(t, base+"/pipeline", map[string]any{"channels": []map[string]any{{"name": "stable"}}}, member)
	if code == http.StatusForbidden || code == http.StatusNotFound {
		return
	}
	if code != http.StatusOK {
		t.Fatalf("pipeline setup: %d %v", code, out)
	}
	code, out = postJSON(t, base+"/promote", body, member)
	cp, err := release.Channel(context.Background(), fx.rel, fx.pub, fx.sqid, "titogo", "stable")
	if code != http.StatusForbidden || err != nil || cp.Version != "def5678" {
		version := ""
		if cp != nil {
			version = cp.Version
		}
		t.Errorf("pipeline bypassed legacy stable passkey gate: promote_status=%d signed_pointer_version=%q verify_error=%v; want 403 and original def5678 pointer; response=%v", code, version, err, out)
	}
}
