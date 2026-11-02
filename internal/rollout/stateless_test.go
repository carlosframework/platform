package rollout

import (
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
)

func TestStatelessDeployIDSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: "bab", App: "shop", Host: "example.com", Incarnation: "lifetime-1"}
	target := replicas.Build{Version: "v1", Digest: "canonical-1"}
	first, err := b.ReplicaDeployID(id, target, nil)
	if err != nil || first == "" {
		t.Fatalf("first selection = %q, %v", first, err)
	}
	again, err := OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	same, err := again.ReplicaDeployID(id, target, nil)
	if err != nil || same != first {
		t.Fatalf("restart = %q, %v; want %q", same, err, first)
	}
	for _, phase := range []string{"pending", "releasing", "released", "failed", "unknown"} {
		old := &replicas.Deploy{ID: first, Incarnation: id.Incarnation, Target: target, Phase: phase}
		got, err := again.ReplicaDeployID(id, target, old)
		if err != nil || got != first {
			t.Fatalf("%s automatically changed attempt: %q, %v", phase, got, err)
		}
	}
	target = replicas.Build{Version: "v2", Digest: "canonical-2"}
	next, err := again.ReplicaDeployID(id, target, nil)
	if err != nil || next == first || next == "" {
		t.Fatalf("new build = %q, %v", next, err)
	}
	target.Digest = "canonical-2-replaced"
	changed, err := again.ReplicaDeployID(id, target, nil)
	if err != nil || changed == next || changed == "" {
		t.Fatalf("changed canonical bytes = %q, %v", changed, err)
	}
	id.Incarnation = "lifetime-2"
	fresh, err := again.ReplicaDeployID(id, target, nil)
	if err != nil || fresh == changed || fresh == "" {
		t.Fatalf("new lifetime = %q, %v", fresh, err)
	}
}

func TestStatelessDeployIDRecoversRecordEvidence(t *testing.T) {
	b, err := OpenFailureBook(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: "bab", App: "shop", Host: "example.com", Incarnation: "lifetime"}
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	old := &replicas.Deploy{ID: "durable-record-id", Incarnation: id.Incarnation, Target: target, Phase: "released"}
	got, err := b.ReplicaDeployID(id, target, old)
	if err != nil || got != old.ID {
		t.Fatalf("record recovery = %q, %v", got, err)
	}
}

func TestStatelessDeployIDExplicitRetry(t *testing.T) {
	for _, retry := range []string{"host", "pointer"} {
		t.Run(retry, func(t *testing.T) {
			dir := t.TempDir()
			b, err := OpenFailureBook(dir)
			if err != nil {
				t.Fatal(err)
			}
			id := replicas.Identity{Account: "bab", App: "shop", Host: "example.com", Incarnation: "lifetime"}
			target := replicas.Build{Version: "v1", Digest: "canonical"}
			first, err := b.ReplicaDeployID(id, target, nil)
			if err != nil {
				t.Fatal(err)
			}
			old := &replicas.Deploy{ID: first, Incarnation: id.Incarnation, Target: target, Phase: "failed"}
			_, err = b.Record(FailureRecord{Account: id.Account, App: id.App, Host: id.Host, Build: target.Version, At: t0, PromotedAt: t0})
			if err != nil {
				t.Fatal(err)
			}
			if retry == "host" {
				epoch := b.PublishedEpoch(id.Account, id.App, target.Version, id.Host)
				cleared, _, _, err := b.RetryHostAt(id.Account, id.App, target.Version, id.Host, b.ID(), epoch)
				if err != nil || !cleared {
					t.Fatalf("host retry = %v, %v", cleared, err)
				}
			} else {
				cleared, err := b.ClearOnPointer(id.Account, id.App, target.Version, t0.Add(time.Second))
				if err != nil || !cleared {
					t.Fatalf("pointer retry = %v, %v", cleared, err)
				}
			}
			b, err = OpenFailureBook(dir)
			if err != nil {
				t.Fatal(err)
			}
			next, err := b.ReplicaDeployID(id, target, old)
			if err != nil || next == first || next == "" {
				t.Fatalf("retry after restart = %q, %v", next, err)
			}
			same, err := b.ReplicaDeployID(id, target, old)
			if err != nil || same != next {
				t.Fatalf("retry repeated = %q, %v", same, err)
			}
		})
	}
}

func TestStatelessDeployIDRequiresDurableSave(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: "bab", App: "shop", Host: "example.com", Incarnation: "lifetime"}
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	b.write = func([]byte) error { return errors.New("save refused") }
	got, err := b.ReplicaDeployID(id, target, nil)
	if err == nil || got != "" {
		t.Fatalf("unpersisted selection escaped = %q, %v", got, err)
	}
	b.write = nil
	got, err = b.ReplicaDeployID(id, target, nil)
	if err != nil || got == "" {
		t.Fatalf("save recovery = %q, %v", got, err)
	}
	b, err = OpenFailureBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	same, err := b.ReplicaDeployID(id, target, nil)
	if err != nil || same != got {
		t.Fatalf("saved selection = %q, %v", same, err)
	}
}

func TestStatelessDeployIDRefusesIncompleteIdentity(t *testing.T) {
	id := replicas.Identity{Account: "bab", App: "shop", Host: "example.com", Incarnation: "lifetime"}
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	for _, field := range []string{"account", "app", "host", "incarnation", "version", "digest"} {
		t.Run(field, func(t *testing.T) {
			identity, build := id, target
			switch field {
			case "account":
				identity.Account = ""
			case "app":
				identity.App = ""
			case "host":
				identity.Host = ""
			case "incarnation":
				identity.Incarnation = ""
			case "version":
				build.Version = ""
			case "digest":
				build.Digest = ""
			}
			b, err := OpenFailureBook(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			got, err := b.ReplicaDeployID(identity, build, nil)
			if !errors.Is(err, replicas.ErrFenced) || got != "" {
				t.Fatalf("incomplete selection escaped = %q, %v", got, err)
			}
		})
	}
}

func TestStatelessDeployIDRejectedRetryKeepsID(t *testing.T) {
	b, err := OpenFailureBook(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: "bab", App: "shop", Host: "example.com", Incarnation: "lifetime"}
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	first, err := b.ReplicaDeployID(id, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Record(FailureRecord{Account: id.Account, App: id.App, Host: id.Host, Build: target.Version, At: t0, PromotedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	cleared, _, _, err := b.RetryHostAt(id.Account, id.App, target.Version, id.Host, "wrong-book", b.PublishedEpoch(id.Account, id.App, target.Version, id.Host))
	if err != nil || cleared {
		t.Fatalf("invalid retry = %v, %v", cleared, err)
	}
	cleared, err = b.ClearOnPointer(id.Account, id.App, target.Version, t0)
	if err != nil || cleared {
		t.Fatalf("old pointer = %v, %v", cleared, err)
	}
	same, err := b.ReplicaDeployID(id, target, nil)
	if err != nil || same != first {
		t.Fatalf("rejected retry changed ID = %q, %v", same, err)
	}
}
