package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/release"
)

// The manifest PUT reaches storage, but its successful reply never reaches
// the publisher. The next attempt must judge the bytes that actually landed.
type escrowLostReply struct {
	release.Store
	manifest string
	lose     bool
}

func (s *escrowLostReply) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, match)
	if err == nil && key == s.manifest && s.lose {
		s.lose = false
		return "", errors.New("applied PUT response lost")
	}
	return etag, err
}

func TestEscrowLostReplyRechecksWriteOnce(t *testing.T) {
	for _, item := range []string{"instance.key", "report.token", hostfiles.SealedEnvItem} {
		t.Run(item, func(t *testing.T) {
			b, rt := escrowBackend(t, escrowHost)
			writeEnv(t, b, rt, envA)
			writeFiles(t, b, rt, map[string]string{})
			trio := filepath.Join(b.pathsFor(rt).dataDir, rt.Host, item)
			if item != hostfiles.SealedEnvItem {
				if err := os.WriteFile(trio, []byte("first-value"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			store := &escrowLostReply{Store: b.FilesStore, manifest: hostfiles.ManifestKey(b.filesPrefix(rt.Host)), lose: true}
			b.FilesStore = store
			if _, err := b.publishEscrow(context.Background(), rt, nil); err == nil || !strings.Contains(err.Error(), "response lost") {
				t.Fatalf("first PUT: %v", err)
			}
			if item == hostfiles.SealedEnvItem {
				writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=changed\nCARLOS_INSTANCE_KEY=changed\n")
			} else if err := os.WriteFile(trio, []byte("changed"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := b.launchEnvForTest(rt)
			if err == nil || !strings.Contains(err.Error(), "ALERT: ") || !exists(escrowConflictPath(b.DataDir, rt.Host)) {
				t.Errorf("retry must refuse with alert and marker: %v", err)
			}
			want := "first-value"
			if item == hostfiles.SealedEnvItem {
				want = envA
			}
			sealedName := item
			if item != hostfiles.SealedEnvItem {
				sealedName += ".sealed"
			}
			if got := sealedItem(t, b, rt, sealedName); got != want {
				t.Errorf("escrow = %q, want first value %q", got, want)
			}
		})
	}
}

// A CAS conflict makes the publisher read the winner. A failed read is
// never an ordinary write failure eligible for the later-launch fallback.
type escrowRecoveryReadFailure struct {
	release.Store
	manifest        string
	armed, recovery bool
}

func (s *escrowRecoveryReadFailure) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	if s.armed && key == s.manifest {
		s.recovery = true
		return "", release.ErrCASConflict
	}
	return s.Store.Put(ctx, key, body, match)
}

func (s *escrowRecoveryReadFailure) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.recovery && key == s.manifest {
		return nil, "", errors.New("recovery GET failed")
	}
	return s.Store.Get(ctx, key)
}

func TestEscrowCASRecoveryReadFailureRefusesLaunch(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	store := &escrowRecoveryReadFailure{Store: b.FilesStore, manifest: hostfiles.ManifestKey(b.filesPrefix(rt.Host))}
	b.FilesStore = store
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	writeEnv(t, b, rt, envB)
	store.armed = true
	if _, err := b.launchEnvForTest(rt); !errors.Is(err, errEscrowUnreadable) {
		t.Fatalf("CAS then failed GET must refuse launch as errEscrowUnreadable: %v", err)
	}
	if !store.recovery {
		t.Fatal("never reached CAS recovery GET")
	}
}
