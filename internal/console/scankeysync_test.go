package console

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

type callbackConfigRaceStore struct {
	release.Store
	key       string
	before    func()
	loseReply bool
	raced     atomic.Bool
	armed     atomic.Bool
	replyLost atomic.Bool
}

var errCallbackReplyLost = errors.New("callback config response lost")

func (s *callbackConfigRaceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key && s.raced.CompareAndSwap(false, true) {
		s.before()
		s.armed.Store(true)
	}
	return s.Store.Get(ctx, key)
}

func (s *callbackConfigRaceStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	got, err := s.Store.Put(ctx, key, body, etag)
	if key == s.key && err == nil && s.loseReply && s.armed.Load() && s.replyLost.CompareAndSwap(false, true) {
		return "", errCallbackReplyLost
	}
	return got, err
}

func TestCallbackKeyConvergesAcrossConcurrentRotationsWithoutClaims(t *testing.T) {
	for _, loseReply := range []bool{false, true} {
		name := "completed writes"
		if loseReply {
			name = "interrupted delivery resumes despite current key ID"
		}
		t.Run(name, func(t *testing.T) {
			fx, _, private := rotationRaceFixture(t, "key-sync-race")
			if fx.srv.cfg.HostClaim {
				t.Fatal("this regression must exercise independent writers without claims")
			}
			fx.srv.cfg.CallbackSigner = callbackTestSigner(t, "new-sync-master", testWebhookMaster)
			store := &callbackConfigRaceStore{Store: fx.rel, key: appconfig.Key(fx.sqid, "titogo"), loseReply: loseReply}
			// The concurrent app rotation is the door's body, as a writer
			// that does not share this console's account lock runs it: the
			// door itself now waits on the lock the pass holds per app (fleet
			// secrets key spec §5.2.1), so in-process it can no longer land
			// inside the pass.
			store.before = func() {
				gen, err := randomWebhookGeneration()
				if err != nil {
					t.Fatal(err)
				}
				ctx := context.Background()
				if _, err := fx.srv.writeScanRecord(ctx, &Account{Sqid: fx.sqid}, "titogo", func(rec *objstore.Record) error {
					rec.Scanning.WebhookGen = gen
					rec.Scanning.WebhookKeyID = ""
					rec.Scanning.WebhookConfigHash = ""
					return nil
				}); err != nil {
					t.Fatalf("concurrent app rotation: %v", err)
				}
				if _, _, err := fx.srv.convergeCallbackKey(ctx, &Account{Sqid: fx.sqid}, "titogo"); err != nil {
					t.Fatalf("concurrent app rotation: %v", err)
				}
			}
			fx.srv.cfg.Releases = store
			remaining, _, err := fx.srv.rotateWebhookBudget(context.Background())
			if loseReply {
				if !errors.Is(err, errCallbackReplyLost) || !store.replyLost.Load() {
					t.Fatalf("interrupted delivery = %v, want lost-response error", err)
				}
				remaining, _, err = fx.srv.rotateWebhookBudget(context.Background())
			}
			if err != nil || remaining != 0 || !store.raced.Load() {
				t.Fatalf("rotation remaining=%d err=%v raced=%v", remaining, err, store.raced.Load())
			}
			rec := storedRecord(t, fx, "titogo")
			want := string(fx.srv.cfg.CallbackSigner.DerivedKey(fx.sqid, "titogo", rec.Scanning.WebhookGen))
			if got := callbackSecret(t, fx, private, "titogo"); got != want {
				t.Fatal("completed rotation left a secret for a different generation")
			}
		})
	}
}

func TestCallbackKeyConvergenceHonorsRevokeDuringDelivery(t *testing.T) {
	fx, _, _ := rotationRaceFixture(t, "key-sync-revoke")
	fx.srv.cfg.CallbackSigner = callbackTestSigner(t, "new-sync-master", testWebhookMaster)
	store := &callbackConfigRaceStore{Store: fx.rel, key: appconfig.Key(fx.sqid, "titogo")}
	// The concurrent revoke is behind the door, as a writer that does not
	// share this console's account lock makes it: the door itself now waits
	// on the lock the pass holds per app (fleet secrets key spec §5.2.1).
	store.before = func() {
		revokeBehindTheDoor(t, fx)
	}
	fx.srv.cfg.Releases = store
	remaining, changed, err := fx.srv.rotateWebhookBudget(context.Background())
	if err != nil || remaining != 0 || changed != 0 || !store.raced.Load() {
		t.Fatalf("rotation after revoke remaining=%d changed=%d err=%v", remaining, changed, err)
	}
	if storedRecord(t, fx, "titogo").Scanning.Enabled != nil {
		t.Fatal("rotation recreated scanning consent")
	}
	if _, ok := appVars(t, fx, "titogo")[objstore.DefaultEnvPrefix+"_SCAN_CALLBACK_SECRET"]; ok {
		t.Fatal("rotation left a callback secret after revoke")
	}
}

func TestScanGrantReplacesAnExistingCallbackKeyAfterMasterRotation(t *testing.T) {
	fx, token, private := rotationRaceFixture(t, "key-sync-grant")
	old := callbackSecret(t, fx, private, "titogo")
	fx.srv.cfg.CallbackSigner = callbackTestSigner(t, "new-sync-master", testWebhookMaster)
	status, body := postJSON(t, scanURL(fx, "titogo")+"/grant", map[string]any{}, token)
	if status != http.StatusOK {
		t.Fatalf("repeat grant = %d %v", status, body)
	}
	rec := storedRecord(t, fx, "titogo")
	want := string(fx.srv.cfg.CallbackSigner.DerivedKey(fx.sqid, "titogo", rec.Scanning.WebhookGen))
	if got := callbackSecret(t, fx, private, "titogo"); got == old || got != want {
		t.Fatal("grant stamped the new master while keeping the old delivered secret")
	}
}
