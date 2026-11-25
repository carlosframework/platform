package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
)

// TestManagedReadySigned: the published ready object is the record signed
// with Config.Key, verifiable with Config.ReleasePub; anything else at the
// key is 2a's mismatch (uncertainty: no PUT, no revoke, no terminate); with
// no signing key nothing is written and the box waits with a reason.
func TestManagedReadySigned(t *testing.T) {
	t.Run("published object is signed", func(t *testing.T) {
		s, b, now := readyFixture(t)
		st := countReadiness(s)
		b = workerStep(t, s, now)
		if b.State != "ready" || st.puts != 1 {
			t.Fatalf("state %s puts %d", b.State, st.puts)
		}
		raw, _, err := st.Store.Get(context.Background(), managedReadyKey(b))
		if err != nil {
			t.Fatal(err)
		}
		got, err := managedboot.VerifyReady(s.cfg.ReleasePub, raw, managedboot.Identity{Fleet: b.Fleet, Label: b.Label, Op: b.OpID})
		if err != nil || !got.ReadyAt.Equal(b.ReadyAt) || got.Kind != managedboot.ReadyKind {
			t.Fatalf("published object does not verify: %s %v", raw, err)
		}
		want, _ := s.managedReadyWire(b)
		if !bytes.Equal(raw, want) {
			t.Fatal("published bytes are not the deterministic signed wire")
		}
	})
	sign := func(priv ed25519.PrivateKey, payload any, extra map[string]any) []byte {
		p, _ := json.Marshal(payload)
		b64 := base64.StdEncoding.EncodeToString(p)
		w := map[string]any{"payload": b64, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))}
		for k, v := range extra {
			w[k] = v
		}
		out, _ := json.Marshal(w)
		return out
	}
	_, foreign, _ := ed25519.GenerateKey(nil)
	bad := map[string]func(s *Server, b managedBox) []byte{
		"foreign key": func(s *Server, b managedBox) []byte {
			raw, _ := managedboot.SignReady(foreign, managedboot.ReadyRecord{Schema: 1, Kind: managedboot.ReadyKind, Fleet: b.Fleet, Label: b.Label, Op: b.OpID, ReadyAt: b.ReadyAt})
			return raw
		},
		"unsigned 2a object": func(s *Server, b managedBox) []byte {
			raw, _ := json.Marshal(map[string]any{"fleet": b.Fleet, "label": b.Label, "ready_at": b.ReadyAt, "op": b.OpID})
			return raw
		},
		"other kind": func(s *Server, b managedBox) []byte {
			return sign(s.cfg.Key, managedboot.ReadyRecord{Schema: 1, Kind: "channel-pointer", Fleet: b.Fleet, Label: b.Label, Op: b.OpID, ReadyAt: b.ReadyAt}, nil)
		},
		"mismatched op": func(s *Server, b managedBox) []byte {
			return sign(s.cfg.Key, managedboot.ReadyRecord{Schema: 1, Kind: managedboot.ReadyKind, Fleet: b.Fleet, Label: b.Label, Op: "ffffffffffffffffffffffffffffffff", ReadyAt: b.ReadyAt}, nil)
		},
		"scoped grant": func(s *Server, b managedBox) []byte {
			return sign(s.cfg.Key, managedboot.ReadyRecord{Schema: 1, Kind: managedboot.ReadyKind, Fleet: b.Fleet, Label: b.Label, Op: b.OpID, ReadyAt: b.ReadyAt.UTC()}, map[string]any{"grant": map[string]string{"pub": "x"}})
		},
	}
	for name, object := range bad {
		t.Run(name, func(t *testing.T) {
			s, b, now := readyFixture(t)
			st := countReadiness(s)
			st.failPut = true
			b = workerStep(t, s, now)
			st.failPut = false
			if b.State != "publishing" {
				t.Fatal(b.State)
			}
			raw := object(s, b)
			if _, err := st.Store.Put(context.Background(), managedReadyKey(b), raw, ""); err != nil {
				t.Fatal(err)
			}
			puts := st.puts
			b = workerStep(t, s, now.Add(time.Second))
			if b.State != "publishing" || st.puts != puts || st.deletes != 0 {
				t.Fatalf("%s accepted or modified: %+v puts %d", name, b, st.puts-puts)
			}
			b = workerStep(t, s, now.Add(20*time.Minute))
			if b.State != "publishing" || b.LastError != "uncertain" || b.TokenRevoked || !b.TerminateAttemptedAt.IsZero() || st.deletes != 0 || st.puts != puts {
				t.Fatalf("unsafe handling of %s: %+v", name, b)
			}
			if got, _, _ := st.Store.Get(context.Background(), managedReadyKey(b)); !bytes.Equal(got, raw) {
				t.Fatal("the object at the key was replaced")
			}
		})
	}
	t.Run("no signing key", func(t *testing.T) {
		s, b, now := readyFixture(t)
		st := countReadiness(s)
		s.cfg.Key = nil
		b = workerStep(t, s, now)
		b = workerStep(t, s, now.Add(time.Second))
		if b.State != "publishing" || st.puts != 0 {
			t.Fatalf("state %s puts %d", b.State, st.puts)
		}
		if got := b.Checks["recovery"]; got.State != "pending" || got.Reason != managedReadyKeyMissing {
			t.Fatalf("no reason shown: %+v", b.Checks)
		}
	})
}
