package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// No new instance takes a hostname that ends as the platform's own files do.
// The app's domain is what brings the ending in.
func TestCreateRefusesAReservedEnding(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-reserved")
	m := titoManifest()
	m.Domain = "shop.config"
	enableInstances(t, fx, "titogo", m)
	code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token, `{"host":"a.shop.config","region":"NO SUCH"}`) // refused before the region is read
	if want := "a.shop.config cannot be an instance's hostname. names ending in .config clash with the platform's own file names"; code != http.StatusBadRequest || errorText(out) != want {
		t.Fatalf("create = %d %s, want 400 %q", code, out, want)
	}
	noRecord(t, fx, "a.shop.config")
}

// The two record writers ask too: a demo's instance comes to them directly.
func TestRecordWritersRefuseAReservedEnding(t *testing.T) {
	fx, _ := instanceFixture(t, "code-inst-reserved-writers")
	ctx := context.Background()
	rec := provision.Record{Schema: 1, Host: "able-acorn-00.example.com.config", App: "titogo", Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
	static := rec
	static.Kind = "static"
	if err := refuseReservedEnding(static); err != nil {
		t.Errorf("a static site has no files of its own: %v", err)
	}
	for name, write := range map[string]func() error{
		"marked":   func() error { _, err := fx.srv.createRecordMarked(ctx, rec); return err },
		"lifetime": func() error { _, err := fx.srv.createRecordWithLifetime(ctx, signinHold{}, rec, "x"); return err },
	} {
		var refused *hostsUsedError
		if err := write(); !errors.As(err, &refused) || refused.ref.Status != http.StatusBadRequest || !strings.Contains(refused.ref.Msg, "names ending in .config") {
			t.Errorf("%s: %v, want the refusal", name, err)
		}
		noRecord(t, fx, rec.Host)
	}
}

// noRecord wants no object at the host's record key.
func noRecord(t *testing.T, fx *consoleFixture, host string) {
	t.Helper()
	if _, _, err := fx.rel.Get(context.Background(), provision.RecordKey("bab", "titogo", host)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: a refused create left something at its record key (%v)", host, err)
	}
}

func TestOfflineMoveRefusesHostsThatShareNames(t *testing.T) {
	const other = offlineHost + ".config"
	const msg = offlineHost + " cannot move while " + other + " exists. on one box, some of their files would have the same name"
	se := offlineBox{Box: "se-box", Placement: "se", Bucket: "data-se"}
	t.Run("another box publishes one", func(t *testing.T) {
		se.Hosts = []string{other}
		w := newOfflineWorld(t, ieOff("ie-box"), ukOff("uk-box"), se)
		w.refused(http.MethodPost, "/stage", `{"region":"uk"}`, http.StatusConflict, msg)
	})
	t.Run("another box publishes one after the stage", func(t *testing.T) {
		w := newOfflineWorld(t, oneEach...)
		w.stage()
		w.stageAnswered()
		se.Hosts = []string{other}
		w.fleet(se)
		w.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict, msg)
	})
	t.Run("a host that ends so itself", func(t *testing.T) {
		w := newOfflineWorld(t, oneEach...)
		const host = "old.shop.example.com.db"
		err := provision.CreateRecord(context.Background(), w.fx.rel, provision.Record{Schema: 1, Host: host, App: "shop", Account: "bab",
			Channel: "stable", Region: "ie", Hibernate: ptr(true), CreatedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		code, _, out := rawReq(t, http.MethodPost, instancesURL(w.fx, "bab", "shop")+"/"+host+"/move/offline/stage", w.token, `{"region":"uk"}`)
		if want := host + " cannot move. hostnames ending in .db clash with the platform's own file names. it keeps running where it is"; code != http.StatusConflict || errorText(out) != want {
			t.Fatalf("stage = %d %s, want 409 %q", code, out, want)
		}
	})
	t.Run("names that share nothing", func(t *testing.T) {
		se.Hosts, se.Aliases = []string{offlineHost + ".au", offlineHost + ".au.config"}, []string{other} // an alias has no files
		w := newOfflineWorld(t, ieOff("ie-box"), ukOff("uk-box"), se)
		w.start()
	})
}

func TestMoveRefusesHostsThatShareNames(t *testing.T) {
	const host = "acme.go.tito.io"
	fx, token := operatorInstanceFixture(t, "code-inst-move-shares")
	m := titoManifest()
	m.Regions, m.Pool = nil, ""
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"`+host+`","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	armMoveFleet(t, fx, ieBox("ie-box"), ukBox("uk-box"))
	publishHost(t, fx, "uk-box", host+"-sidecar")
	claimFor(t, fx, host, "ie-box", "ie")
	before := claimBytes(t, fx, host)
	code, _, out := rawReq(t, http.MethodPost, u+"/"+host+"/move", token, `{"region":"uk"}`)
	if want := host + " cannot move while " + host + "-sidecar exists."; code != http.StatusConflict || !strings.HasPrefix(errorText(out), want) {
		t.Fatalf("move = %d %s, want 409 %q", code, out, want)
	}
	if claimBytes(t, fx, host) != before {
		t.Fatal("a refused request wrote the claim")
	}
}

// publishHost adds host to a box's edges file.
func publishHost(t *testing.T, fx *consoleFixture, box, host string) {
	t.Helper()
	key := edgesFilePrefix + box + ".json"
	raw, _, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	f["hosts"].(map[string]any)[host] = map[string]any{"role": "home"}
	if raw, err = json.Marshal(f); err != nil {
		t.Fatal(err)
	}
	offlinePut(t, fx.rel, key, raw)
}
