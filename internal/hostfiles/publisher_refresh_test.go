package hostfiles

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

type refreshCASStore struct {
	release.Store
	armed bool
}

func (s *refreshCASStore) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	if s.armed && key == ManifestKey(pfx) {
		return "", release.ErrCASConflict
	}
	return s.Store.Put(ctx, key, body, match)
}

func TestUncertainCommitFencesEveryStageUntilRefresh(t *testing.T) {
	for _, outcome := range []string{"applied", "unapplied", "cas-read-failed"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			cas := &refreshCASStore{Store: release.NewDirStore(t.TempDir())}
			lost := &lostResponseStore{Store: cas}
			counted := &countingStore{Store: lost}
			p := open(t, counted)
			seal := newSealer(t, newKey(t), shopBinding, sealHost)
			stage(t, p, "x", "original")
			switch outcome {
			case "applied":
				lost.armed = true
			case "unapplied":
				lost.putFail = true
			case "cas-read-failed":
				cas.armed, lost.getFail = true, true
			}
			_, err := p.Commit(ctx)
			var stale *RefreshRequiredError
			if !errors.As(err, &stale) {
				t.Fatalf("commit = %v, want refresh required", err)
			}
			if outcome == "cas-read-failed" {
				var recovery *CommitRecoveryReadError
				if !errors.As(err, &recovery) {
					t.Fatalf("lost recovery error type: %v", err)
				}
			}
			puts, gets := counted.puts, counted.gets
			checks := []struct {
				name string
				call func() error
			}{
				{"Stage", func() error { return p.Stage(ctx, "y", []byte("changed"), 0o600, false) }},
				{"StageSkipped", func() error { return p.StageSkipped("y", "skip") }},
				{"StageDelete", func() error { return p.StageDelete("x") }},
				{"StagePlatform", func() error { return p.StagePlatform(ctx, "item", []byte("changed")) }},
				{"StagePlatformDelete", func() error { return p.StagePlatformDelete("item") }},
				{"StageSealed", func() error { return p.StageSealed(ctx, envRel(t), []byte("secret"), seal) }},
				{"DropRawSecrets", func() error { return p.DropRawSecrets([]string{"x"}) }},
				{"Commit", func() error { _, err := p.Commit(ctx); return err }},
			}
			for _, check := range checks {
				if err := check.call(); !errors.As(err, &stale) {
					t.Errorf("%s = %v, want refresh required", check.name, err)
				}
			}
			if counted.puts != puts || counted.gets != gets {
				t.Fatal("stale operations reached storage")
			}
			lost.getFail = true
			if err := p.Refresh(ctx); err == nil {
				t.Fatal("refresh should fail")
			}
			if err := p.RefreshRequired(); !errors.As(err, &stale) {
				t.Fatalf("failed refresh removed fence: %v", err)
			}
			cas.armed = false
			if err := p.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			if p.RefreshRequired() != nil || p.Dirty() {
				t.Fatal("refresh kept stale or staged state")
			}
			if p.Baseline().Found != (outcome == "applied") {
				t.Fatal("refresh did not read the applied outcome")
			}
			stage(t, p, "y", "fresh")
			commit(t, p)
			m := loadM(t, counted)
			if _, ok := m.Entries["x"]; ok != (outcome == "applied") {
				t.Fatal("unapplied stages survived refresh")
			}
		})
	}
}
