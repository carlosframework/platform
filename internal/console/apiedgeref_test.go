package console

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
)

var edgeRefTestKey = []byte("0123456789abcdef0123456789abcdef")

func edgeRefURL(fx *consoleFixture, acct, app, code string) string {
	return fx.ts.URL + "/api/cli/apps/" + acct + "/" + app + "/edge-refs/" + code
}

// edgeRefFixture is an app with a member and the deployment's mesh key in
// the store, so the console can verify a sealed code.
func edgeRefFixture(t *testing.T, oauthCode string) (*consoleFixture, string) {
	t.Helper()
	fx, token := instanceFixture(t, oauthCode)
	if _, err := fx.rel.Put(context.Background(), edgeproof.MeshKeyObject, []byte(hex.EncodeToString(edgeRefTestKey)), ""); err != nil {
		t.Fatal(err)
	}
	return fx, token
}

// seedEdgeRecord ships one edge request record carrying code in its ref
// field, the way the box's shipper does.
func seedEdgeRecord(t *testing.T, fx *consoleFixture, code string, at time.Time) {
	t.Helper()
	recs := []applog.Record{{TS: at, Box: "box1", Host: "titogo.example.com",
		Stream: applog.StreamEdge, Msg: "blocked", Seq: 500,
		Fields: map[string]string{"ref": code, "rule": "probe-paths"}}}
	body, err := applog.EncodeChunk(recs)
	if err != nil {
		t.Fatal(err)
	}
	key := mustKey(t)(applog.ChunkKey(release.OpsAccount, "titogo", "box1", applog.HourOf(at), recs[0].Seq, len(body)))
	if _, err := fx.rel.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
}

func getEdgeRef(t *testing.T, fx *consoleFixture, token, code string) apiEdgeRef {
	t.Helper()
	status, _, body := rawReq(t, http.MethodGet, edgeRefURL(fx, fx.sqid, "titogo", code), token, "")
	if status != http.StatusOK {
		t.Fatalf("GET edge-refs/%s = %d: %s", code, status, body)
	}
	var resp apiEdgeRef
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("bad JSON: %v: %s", err, body)
	}
	return resp
}

func TestEdgeRefFound(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-found")
	at := time.Now().UTC()
	code := reqrec.NewRef(at, reqrec.TierProbe, "probe-paths", "box1", edgeRefTestKey)
	seedEdgeRecord(t, fx, code, at)

	resp := getEdgeRef(t, fx, token, code)
	if !resp.Verified || resp.Tier != "probe" {
		t.Fatalf("verified/tier: %+v", resp)
	}
	if resp.Code != code {
		t.Fatalf("code = %q, want %q", resp.Code, code)
	}
	if want := reqrec.RuleHash("probe-paths"); resp.RuleHash != fmt.Sprintf("%08x", want) {
		t.Fatalf("rule_hash = %q, want %08x", resp.RuleHash, want)
	}
	if resp.Record == nil || resp.Record.Fields["ref"] != code || resp.RecordStatus != "found" {
		t.Fatalf("record %+v, status %q", resp.Record, resp.RecordStatus)
	}
}

func TestEdgeRefRecordGone(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-gone")
	at := time.Now().UTC()
	code := reqrec.NewRef(at, reqrec.TierAttack, "probe-paths", "box1", edgeRefTestKey)

	status, _, body := rawReq(t, http.MethodGet, edgeRefURL(fx, fx.sqid, "titogo", code), token, "")
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	if !strings.Contains(body, `"record":null`) || !strings.Contains(body, `"record_status":"absent"`) {
		t.Fatalf("want record null and status absent: %s", body)
	}
	var resp apiEdgeRef
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Tier != "attack" || !resp.Verified {
		t.Fatalf("tier/verified: %+v", resp)
	}
	if want := at.Truncate(time.Minute); !resp.At.Equal(want) {
		t.Fatalf("at = %v, want the minute %v", resp.At, want)
	}
	if !strings.Contains(body, `"at":"`+at.Truncate(time.Minute).Format(time.RFC3339)+`"`) {
		t.Fatalf("at is not RFC3339 UTC: %s", body)
	}
}

// TestEdgeRefForged: a code sealed with another key, and a malformed one,
// both get the instance gate's own 404, byte for byte, so neither confirms
// that the console looked at the code.
func TestEdgeRefForged(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-forged")
	want := canonicalNotFound(t)
	forged := reqrec.NewRef(time.Now(), reqrec.TierProbe, "probe-paths", "box1", []byte("some other deployment's key....."))
	for what, code := range map[string]string{"forged": forged, "malformed": "not-a-code"} {
		status, h, body := rawReq(t, http.MethodGet, edgeRefURL(fx, fx.sqid, "titogo", code), token, "")
		assertNotFound(t, what, want, status, h, body)
	}
}

func TestEdgeRefOtherAccount(t *testing.T) {
	fx, _ := edgeRefFixture(t, "code-edgeref-owner")
	now := time.Now()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-edgeref-bob")
	code := reqrec.NewRef(now, reqrec.TierProbe, "probe-paths", "box1", edgeRefTestKey)
	seedEdgeRecord(t, fx, code, now)

	status, h, body := rawReq(t, http.MethodGet, edgeRefURL(fx, fx.sqid, "titogo", code), bob, "")
	assertNotFound(t, "other account's member", canonicalNotFound(t), status, h, body)
}

// TestEdgeRefPastedUpper: a visitor reads the code out in capitals with
// dashes between groups, and the owner pastes it as given.
func TestEdgeRefPastedUpper(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-upper")
	at := time.Now().UTC()
	code := reqrec.NewRef(at, reqrec.TierProbe, "probe-paths", "box1", edgeRefTestKey)
	seedEdgeRecord(t, fx, code, at)

	var groups []string
	for i := 0; i < len(code); i += 4 {
		groups = append(groups, strings.ToUpper(code[i:i+4]))
	}
	resp := getEdgeRef(t, fx, token, strings.Join(groups, "-"))
	if !resp.Verified || resp.Code != code {
		t.Fatalf("code/verified: %+v", resp)
	}
	if resp.Record == nil {
		t.Fatal("record not found for the pasted form")
	}
}

// TestEdgeRefLookAlikes: a code read out with o for 0 or i or l for 1, in
// either case, verifies (ParseRef folds them) and so must also find its
// record, and the answer names the code as the edge wrote it.
func TestEdgeRefLookAlikes(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-lookalike")
	at := time.Now().UTC()
	var code string
	for i := 0; i < 1000 && !(strings.Contains(code, "0") && strings.Contains(code, "1")); i++ {
		code = reqrec.NewRef(at, reqrec.TierProbe, "probe-paths", "box1", edgeRefTestKey)
	}
	if !strings.Contains(code, "0") || !strings.Contains(code, "1") {
		t.Fatal("no code with both a 0 and a 1")
	}
	seedEdgeRecord(t, fx, code, at)
	for _, sub := range [][2]string{{"0", "o"}, {"0", "O"}, {"1", "i"}, {"1", "I"}, {"1", "l"}, {"1", "L"}} {
		pasted := strings.ReplaceAll(code, sub[0], sub[1])
		resp := getEdgeRef(t, fx, token, pasted)
		if !resp.Verified || resp.Code != code || resp.Record == nil || resp.RecordStatus != "found" {
			t.Errorf("%s for %s (%s): code %q verified %v record %v status %q", sub[1], sub[0], pasted, resp.Code, resp.Verified, resp.Record != nil, resp.RecordStatus)
		}
	}
}

// TestEdgeRefRecordUnavailable: when the logs cannot be read, the code still
// explains itself from its seal, and the answer says the record could not be
// looked up rather than that it is gone.
func TestEdgeRefRecordUnavailable(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-unavailable")
	at := time.Now().UTC()
	code := reqrec.NewRef(at, reqrec.TierHard, "dotenv", "box1", edgeRefTestKey)
	body := []byte("not a log chunk")
	key := mustKey(t)(applog.ChunkKey(release.OpsAccount, "titogo", "box1", applog.HourOf(at), 900, len(body)))
	if _, err := fx.rel.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
	status, _, raw := rawReq(t, http.MethodGet, edgeRefURL(fx, fx.sqid, "titogo", code), token, "")
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, raw)
	}
	var resp apiEdgeRef
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RecordStatus != "unavailable" || resp.Record != nil || !resp.Verified || resp.Tier != "hard" ||
		resp.RuleHash != fmt.Sprintf("%08x", reqrec.RuleHash("dotenv")) || resp.Code != code {
		t.Fatalf("got %+v", resp)
	}
}

// TestAPIEdgeRefNamesCatalogueRule: a sealed code for a catalogue rule comes
// back with the rule's id and group, so the owner reads which rule fired
// without decoding the hash.
func TestAPIEdgeRefNamesCatalogueRule(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-catalogue")
	code := reqrec.NewRef(time.Now().UTC(), reqrec.TierHard, "hard.secrets.env", "box1", edgeRefTestKey)

	resp := getEdgeRef(t, fx, token, code)
	if resp.Rule != "hard.secrets.env" || resp.Group != "secrets" || !resp.Sealed || !resp.Verified {
		t.Fatalf("rule/group/sealed/verified: %+v", resp)
	}
}

// TestAPIEdgeRefUnknownRule: a rule the catalogue does not hold (a tenant's
// own rule, or one from a catalogue version this console lacks) is named by
// its hash alone, and the rule and group fields are left out.
func TestAPIEdgeRefUnknownRule(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-unknownrule")
	code := reqrec.NewRef(time.Now().UTC(), reqrec.TierHard, "tenant-x", "box1", edgeRefTestKey)

	status, _, body := rawReq(t, http.MethodGet, edgeRefURL(fx, fx.sqid, "titogo", code), token, "")
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"rule", "group"} {
		if _, ok := fields[k]; ok {
			t.Errorf("%s present for an unknown rule: %s", k, body)
		}
	}
	if want := fmt.Sprintf("%08x", reqrec.RuleHash("tenant-x")); fields["rule_hash"] != want {
		t.Fatalf("rule_hash = %v, want %s", fields["rule_hash"], want)
	}
}

// TestAPIEdgeRefTierMismatch: a code whose hash matches a catalogue rule but
// whose tier is not that rule's tier does not name the rule. The hash is only
// 32 bits, so the tier is the cheap second check against a chance collision.
func TestAPIEdgeRefTierMismatch(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-tiermismatch")
	code := reqrec.NewRef(time.Now().UTC(), reqrec.TierProbe, "hard.secrets.env", "box1", edgeRefTestKey)

	resp := getEdgeRef(t, fx, token, code)
	if resp.Rule != "" || resp.Group != "" {
		t.Fatalf("named a rule of another tier: %+v", resp)
	}
}

// TestAPIEdgeRefUnsealed: a code minted without a key still explains itself,
// but says it was not sealed and so cannot be verified.
func TestAPIEdgeRefUnsealed(t *testing.T) {
	fx, token := edgeRefFixture(t, "code-edgeref-unsealed")
	code := reqrec.NewRef(time.Now().UTC(), reqrec.TierHard, "hard.secrets.env", "box1", nil)

	resp := getEdgeRef(t, fx, token, code)
	if resp.Sealed || resp.Verified {
		t.Fatalf("sealed/verified: %+v", resp)
	}
}
