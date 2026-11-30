package console

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
)

// hunt H3-M3 at the console's config doors. A v1 envelope already stored in
// shop's config (written before every seal was v2) opens under any binding.
// Someone who can read the bucket copies it into an app they can write
// (blog): the JSON door the CLI uses, and writeConfig, the settings form's
// door, both refuse it by name before anything is stored. Sent back
// unchanged into its own slot it is accepted, so a client that round-trips
// a stored value loses nothing.
//
// Mutation-mindedness: drop checkUnboundSets from appconfig's write and
// both copies are stored (the JSON door answers 200).
func TestHunt_H3_M3_ConfigDoorsRefuseACopiedV1Envelope(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-h3m3-door")
	for _, app := range []string{"shop", "blog"} {
		if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	depPub, depFP := mustTestSecretsKey()
	pub, err := appconfig.ParsePublicKey(depPub, "test")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := appconfig.SealUnbound(pub, []byte("shop-live-key"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(appconfig.Manifest{Schema: 1, App: "shop", Vars: map[string]appconfig.Var{
		"STRIPE_KEY": {Kind: "secret", Envelope: legacy, SealedTo: depFP},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), appconfig.Key(fx.sqid, "shop"), body, ""); err != nil {
		t.Fatal(err)
	}

	secret := map[string]string{"kind": "secret", "envelope": legacy, "sealed_to": depFP}
	status, out := putJSON(t, configURL(fx, "blog"), map[string]any{"set": map[string]any{"LOOT": secret}}, token)
	want := "LOOT was sealed in an older format that blog's config no longer accepts. upgrade the carlos CLI and set LOOT again"
	if status != http.StatusBadRequest || out["error"] != want {
		t.Fatalf("JSON door copy into blog = %d %v, want 400 %q", status, out, want)
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v %v", acct, err)
	}
	_, ref := fx.srv.writeConfig(context.Background(), acct, "blog", "staging", nil,
		map[string]configVarIn{"LOOT": {Kind: "secret", Envelope: legacy, SealedTo: depFP}}, nil)
	if ref == nil || ref.Code != configRefusalSealedOld || ref.Var != "LOOT" {
		t.Fatalf("form door copy into blog staging = %+v, want sealed-old for LOOT", ref)
	}
	if m, err := appconfig.Get(context.Background(), fx.rel, fx.sqid, "blog"); err != nil || len(m.Vars) != 0 {
		t.Fatalf("blog's config after the refusals = %+v, %v; want nothing stored", m, err)
	}
	if _, _, found, err := appconfig.GetEnvironment(context.Background(), fx.rel, fx.sqid, "blog", "staging"); err != nil || found {
		t.Fatalf("blog staging after the refusal: found %v, %v; want no bundle", found, err)
	}

	status, out = putJSON(t, configURL(fx, "shop"), map[string]any{"set": map[string]any{"STRIPE_KEY": secret}}, token)
	if status != http.StatusOK {
		t.Fatalf("unchanged in its own slot = %d %v, want 200", status, out)
	}
	if got := skStored(t, fx).Vars["STRIPE_KEY"].Envelope; got != legacy {
		t.Fatal("shop's legacy envelope changed")
	}
}
