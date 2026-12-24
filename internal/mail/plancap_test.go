package mail

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

var capNow = time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)

// conflictOnce makes the first conditional write lose to edit, which runs
// just before it.
type conflictOnce struct {
	release.Store
	edit func()
}

func (c *conflictOnce) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	if e := c.edit; e != nil {
		c.edit = nil
		e()
	}
	return c.Store.Put(ctx, key, b, etag)
}

func capSender(t *testing.T, s release.Store, g *GrantBlock) {
	t.Helper()
	sn := &Sender{Schema: Schema, ID: SenderAppID, Scope: ScopeApp, Source: SourceDomain, Grant: g,
		Declared:    &Declared{EnvPrefix: "SHOP_SMTP", From: "noreply@x.com"},
		Provisioned: &Provisioned{IAMUser: "u", KeyID: "AKIA1", Active: true, At: capNow}}
	if _, err := PutSender(context.Background(), s, "bag", "shop", sn, ""); err != nil {
		t.Fatal(err)
	}
}

func capGrant(t *testing.T, s release.Store) *GrantBlock {
	t.Helper()
	sn, _, err := GetSender(context.Background(), s, "bag", "shop", SenderAppID)
	if err != nil || sn == nil {
		t.Fatalf("sender: %v", err)
	}
	return sn.Grant
}

func TestSetPlanCapWritesOnlyAChange(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	capSender(t, s, &GrantBlock{Domains: []string{"x.com"}, DailyCap: 50, Source: "tier:free"})
	if wrote, err := SetPlanCap(ctx, s, "bag", "shop", SenderAppID, 2000, capNow); err != nil || !wrote {
		t.Fatalf("first = %v, %v, want a write", wrote, err)
	}
	if wrote, err := SetPlanCap(ctx, s, "bag", "shop", SenderAppID, 2000, capNow.Add(time.Hour)); err != nil || wrote {
		t.Fatalf("second = %v, %v, want no write", wrote, err)
	}
	if wrote, err := SetPlanCap(ctx, s, "bag", "nosuch", SenderAppID, 2000, capNow); err != nil || wrote {
		t.Fatalf("no sender = %v, %v, want nothing", wrote, err)
	}
}

// An operator's cap that lands between the read and the write wins.
func TestSetPlanCapLosesToAnOperatorMeanwhile(t *testing.T) {
	mem := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	capSender(t, mem, &GrantBlock{Domains: []string{"x.com"}, DailyCap: 50, Source: "tier:free"})
	// Below the app lock SetPlanCap holds, as a writer in another process is.
	s := &conflictOnce{Store: mem, edit: func() {
		if _, _, err := claimUnserializedApplyGrant(ctx, mem, "bag", "shop", []string{"x.com"}, 7000, "operator", "ops", capNow); err != nil {
			t.Error(err)
		}
	}}
	if wrote, err := SetPlanCap(ctx, s, "bag", "shop", SenderAppID, 2000, capNow); err != nil || wrote {
		t.Fatalf("= %v, %v, want the operator's cap left", wrote, err)
	}
	if s.edit != nil {
		t.Fatal("the operator's write never ran")
	}
	if g := capGrant(t, mem); g.DailyCap != 7000 || g.Source != "operator" {
		t.Fatalf("grant = %+v", g)
	}
}

// The first write of a sender still on its legacy record keeps every
// credential the record names.
func TestSetPlanCapKeepsALegacyRecordsEnvironments(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	b, err := json.Marshal(&Record{Schema: Schema, App: "shop",
		Declared:     &Declared{EnvPrefix: "SHOP_SMTP", From: "noreply@x.com"},
		Grant:        &GrantBlock{Domains: []string{"x.com"}, DailyCap: 50, Source: "tier:free"},
		Environments: map[string]*Provisioned{"staging": {IAMUser: "u-staging", KeyID: "AKIA2", Active: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, LegacyKey("bag", "shop"), b, ""); err != nil {
		t.Fatal(err)
	}
	if wrote, err := SetPlanCap(ctx, s, "bag", "shop", SenderAppID, 2000, capNow); err != nil || !wrote {
		t.Fatalf("= %v, %v, want a write", wrote, err)
	}
	sn, _, err := GetSender(ctx, s, "bag", "shop", SenderAppID)
	if err != nil || sn.Environments["staging"] == nil || sn.Environments["staging"].KeyID != "AKIA2" {
		t.Fatalf("environments = %+v, %v, want staging kept", sn.Environments, err)
	}
}

// gatedProvisioner stops the first key activation until released.
type gatedProvisioner struct {
	*MemProvisioner
	reached, release chan struct{}
}

func (g *gatedProvisioner) SetKeyActive(ctx context.Context, user, key string, active bool) error {
	if active {
		close(g.reached)
		<-g.release
	}
	return g.MemProvisioner.SetKeyActive(ctx, user, key, active)
}

// An automatic resume and a manual pause of one app never interleave: the
// key ends as the record says.
func TestAutomaticResumeNeverReopensAManuallyPausedKey(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	mem := NewMemProvisioner("1")
	if _, err := mem.EnsureUser(ctx, "u", UserPath, []string{"arn:aws:ses:eu-west-1:1:identity/x.com"}, nil, []string{"x.com"}); err != nil {
		t.Fatal(err)
	}
	key, _, err := mem.MintKey(ctx, "u")
	if err != nil {
		t.Fatal(err)
	}
	capSender(t, s, &GrantBlock{Domains: []string{"x.com"}, DailyCap: 2000, Source: GrantSourcePlan})
	sn, etag, _ := GetSender(ctx, s, "bag", "shop", SenderAppID)
	sn.Provisioned.KeyID = key
	if _, err := PutSender(ctx, s, "bag", "shop", sn, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSenderPaused(ctx, s, mem, "bag", "shop", SenderAppID, true, PauseKindCap, capNow); err != nil {
		t.Fatal(err)
	}
	g := &gatedProvisioner{MemProvisioner: mem, reached: make(chan struct{}), release: make(chan struct{})}
	resumed := make(chan error, 1)
	go func() {
		_, err := SetSenderPausedIf(ctx, s, g, "bag", "shop", SenderAppID, false, "", capNow, func(cur *Sender) bool {
			pz := EffectivePause(cur)
			return pz != nil && pz.Kind == PauseKindCap
		})
		resumed <- err
	}()
	<-g.reached
	// The manual pause has to reach the lock while the resume holds it.
	atLock := make(chan struct{}, 1)
	lockAttemptHook = func(string) { atLock <- struct{}{} }
	pausedBy := make(chan error, 1)
	go func() {
		_, err := SetAppPause(ctx, s, mem, "bag", "shop", true, capNow)
		pausedBy <- err
	}()
	<-atLock
	lockAttemptHook = nil
	// The resume is inside the key change: it must be holding the lock.
	if held, _ := mailAppLocks.Load("bag/shop"); held == nil || held.(*sync.Mutex).TryLock() {
		t.Fatal("the resume changes the key without holding the app lock")
	}
	close(g.release)
	if err := <-resumed; err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := <-pausedBy; err != nil {
		t.Fatalf("pause: %v", err)
	}
	sn, _, _ = GetSender(ctx, s, "bag", "shop", SenderAppID)
	if pz := EffectivePause(sn); pz == nil || pz.Kind != "" {
		t.Fatalf("pause = %+v, want the manual one", pz)
	}
	if mem.Users["u"].Keys[key].Active {
		t.Fatal("the record is paused and its key is active")
	}
}
