package democlaim

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
)

func claimWork(t *testing.T) Work {
	t.Helper()
	id, err := demobuild.NewJobID()
	if err != nil {
		t.Fatal(err)
	}
	return Work{ID: id, Demo: demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "bright-otter-42.example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}, Account: "shop", App: "tmp-demo-bright-otter-42", Fleet: "demo", Box: "box", Generation: 1, Action: "freeze", Deadline: time.Now().Add(20 * time.Second).UTC()}
}

func TestDemoClaimWorkBinding(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w := claimWork(t)
	wire, err := SignWork(priv, w)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"replayCurrent", "wrongBox", "fleet", "lifetime", "generation", "signature", "action", "expired", "replayAborted"} {
		t.Run(name, func(t *testing.T) {
			current := w
			raw := append([]byte(nil), wire...)
			switch name {
			case "wrongBox":
				current.Box = "other"
			case "fleet":
				current.Fleet = "other"
			case "lifetime":
				current.Demo.Lifetime = "other"
			case "generation":
				current.Generation++
			case "action", "replayAborted":
				current.Action = "abort"
			case "signature":
				raw[len(raw)-4] ^= 1
			case "expired":
				current.Deadline = time.Now().Add(-time.Second)
			}
			got, err := VerifyWork(pub, raw, time.Now())
			if err == nil {
				err = got.MatchCurrent(current)
			}
			if (err == nil) != (name == "replayCurrent") {
				t.Fatalf("accepted=%v err=%v", err == nil, err)
			}
		})
	}
	for _, action := range []string{"freeze", "export", "abort", "other"} {
		v := w
		v.Action = action
		v.Demo.ExpiresAt = time.Now().Add(-time.Second).Unix()
		raw, e := SignWork(priv, v)
		if action == "abort" {
			if e != nil {
				t.Fatal(e)
			}
			if _, e = VerifyWork(pub, raw, time.Now()); e != nil {
				t.Fatal(e)
			}
		} else if e == nil {
			t.Fatalf("signed %s past expiry", action)
		}
	}
	w.Action = "abort"
	w.Deadline = time.Now().Add(31 * time.Second)
	raw, _ := SignWork(priv, w)
	if _, e := VerifyWork(pub, raw, time.Now()); e == nil {
		t.Fatal("unbounded abort delivery")
	}
}

func TestDemoClaimWorkStrictWire(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	w := claimWork(t)
	b, _ := json.Marshal(w)
	for _, p := range []string{string(b[:len(b)-1]) + `,"action":"abort"}`, string(b[:len(b)-1]) + `,"path":"/data/other.db"}`, string(b) + `{}`} {
		payload := base64.StdEncoding.EncodeToString([]byte(p))
		raw, _ := json.Marshal(map[string]string{"payload": payload, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte("carlos demo claim work v1\n"+payload)))})
		if _, e := VerifyWork(pub, raw, time.Now()); e == nil {
			t.Fatal("ambiguous wire accepted")
		}
	}
}
