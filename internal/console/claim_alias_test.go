package console

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/release"
)

type aliasWriteSpy struct {
	release.Store
	writes int
}

func (s *aliasWriteSpy) Put(context.Context, string, []byte, string) (string, error) {
	s.writes++
	return "changed", nil
}
func (s *aliasWriteSpy) Delete(context.Context, string) error { s.writes++; return nil }
func TestAliasOwnershipCannotRebaseOrBareDelete(t *testing.T) {
	base := &aliasWriteSpy{}
	guarded := claimAliasStore{data: base, key: "domains/alias.example.com.json", etag: "original"}
	for _, etag := range []string{"", "successor"} {
		if _, err := guarded.Put(context.Background(), guarded.key, []byte(`{}`), etag); !errors.Is(err, hostops.ErrPending) {
			t.Fatalf("rebase %q: %v", etag, err)
		}
	}
	if _, err := guarded.Put(context.Background(), "domains/other.example.com.json", []byte(`{}`), "original"); !errors.Is(err, hostops.ErrPending) {
		t.Fatal(err)
	}
	if err := guarded.Delete(context.Background(), guarded.key); !errors.Is(err, hostops.ErrContract) {
		t.Fatal(err)
	}
	if base.writes != 0 {
		t.Fatalf("unauthorized writes: %d", base.writes)
	}
}

func (s *aliasWriteSpy) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", os.ErrNotExist
}
func TestAliasMarkerPutCannotStartAfterPurgeDrain(t *testing.T) {
	ctx := context.Background()
	base := &aliasWriteSpy{}
	raw := release.NewDirStore(t.TempDir())
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	w, err := hostops.NewControlWriter(raw, pub, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	open := hostops.AppAdmission{V: 1, AppID: "app-id", Revision: 1, Epoch: 1, State: "open", Registrations: map[string]hostops.Registration{}, Effects: map[string]hostops.Effect{}}
	putAdmission := func(a hostops.AppAdmission) {
		body, _ := json.Marshal(a)
		_, tag, _ := raw.Get(ctx, "apps/bab/site/admission.json")
		if _, err := raw.Put(ctx, "apps/bab/site/admission.json", body, tag); err != nil {
			t.Fatal(err)
		}
	}
	putAdmission(open)
	owner := hostops.RegistrationOwner{Console: "console", Enrollment: "enrolled", Controller: "controller"}
	h, err := w.RegisterStart(ctx, "bab", "site", "app-id", "old-registration", hostops.Registration{Kind: "create", Host: "alias.bab.example.com", Claim: hostops.SavedClaim{Absent: true}, Owner: owner, AppID: "app-id", Epoch: 1, CreatedAt: now}, now)
	if err != nil {
		t.Fatal(err)
	}
	// The purge drained the registration and closed the gate.
	drained := open
	drained.State, drained.Revision = "closed", 2
	drained.Op = &hostops.AppOperation{ID: "purge", Kind: hostops.OpPurging, AppID: "app-id"}
	putAdmission(drained)
	guarded := claimAliasStore{data: base, key: "domains/alias.example.com.json", etag: "original", account: "bab", app: "site", acquisition: "acq", incarnation: "inc", effects: claimStoreEffects{OperationID: "old-registration", Runner: h.Runner(time.Now)}}
	_, err = guarded.Put(ctx, guarded.key, []byte(`{"account":"bab","app":"site"}`), "original")
	if !errors.Is(err, hostops.ErrPending) {
		t.Fatalf("drained registration issued effect: %v", err)
	}
	if base.writes != 0 {
		t.Fatalf("writes after drain: %d", base.writes)
	}
}

func TestFlaggedDomainCapabilitiesRefuseBeforeBucketRead(t *testing.T) {
	s := &Server{cfg: Config{HostClaim: true}}
	w := httptest.NewRecorder()
	yes := true
	if s.setDomainCapabilities(w, httptest.NewRequest("POST", "/", nil), context.Background(), namespaceView{}, nil, "site", Principal{}, "alias.example.com", &yes, nil) {
		t.Fatal("capability mutation admitted")
	}
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d", w.Code)
	}
}

// TestHostClaimAttachOnARegionalClaim: the host-claim attach decodes the
// claim itself, so it answers a regional claim (#447) as AttachClaimProven
// does: a bound host is a no-op, any other route is ErrRegionalClaim, and
// the claim is never rewritten.
func TestHostClaimAttachOnARegionalClaim(t *testing.T) {
	ctx := context.Background()
	cx := newClaimCase(t)
	cx.claimedRoute(t)
	acct, err := cx.st.AccountBySqid("bab")
	if err != nil {
		t.Fatal(err)
	}
	put := func(host, bound string) []byte {
		t.Helper()
		c := domains.Claim{Host: host, Account: "bab", App: "titogo", Route: bound, CreatedAt: "t",
			Placements: []domains.Placement{{Region: "", Host: bound}}}
		if _, err := domains.SetClaimPlacements(ctx, cx.rel, c, nil, ""); err != nil {
			t.Fatal(err)
		}
		raw, _, err := cx.rel.Get(ctx, domains.ClaimKey(host))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	attach := func(host string) error {
		t.Helper()
		created, changed, pending, err := cx.srv.attachDomainClaim(ctx, acct, "titogo",
			domains.Claim{Host: host, Account: "bab", App: "titogo", Route: claimAliasRoute}, time.Now(), nil)
		if created || changed || pending {
			t.Fatalf("attach %s: created=%v changed=%v pending=%v", host, created, changed, pending)
		}
		return err
	}
	for host, bound := range map[string]string{"shop.example.com": claimAliasRoute, "shop-two.example.com": "shop-uk.example.net"} {
		before := put(host, bound)
		err := attach(host)
		switch {
		case bound == claimAliasRoute && err != nil:
			t.Fatalf("attach naming a bound host: %v, want a no-op", err)
		case bound != claimAliasRoute && !errors.Is(err, domains.ErrRegionalClaim):
			t.Fatalf("attach naming another route: %v, want ErrRegionalClaim", err)
		}
		after, _, err := cx.rel.Get(ctx, domains.ClaimKey(host))
		if err != nil || string(after) != string(before) {
			t.Fatalf("claim %s rewritten:\n%s\n%s (%v)", host, before, after, err)
		}
	}
}
