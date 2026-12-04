package mail

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// countingStore counts writes (Put, Delete, DeleteIfMatch).
type countingStore struct {
	release.Store
	mu     sync.Mutex
	writes int
}

func (c *countingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.mu.Lock()
	c.writes++
	c.mu.Unlock()
	return c.Store.Put(ctx, key, body, ifMatch)
}
func (c *countingStore) Delete(ctx context.Context, key string) error {
	c.mu.Lock()
	c.writes++
	c.mu.Unlock()
	return c.Store.Delete(ctx, key)
}
func (c *countingStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	c.mu.Lock()
	c.writes++
	c.mu.Unlock()
	return release.DeleteIfMatch(ctx, c.Store, key, etag)
}
func (c *countingStore) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.writes }

const (
	tAcct = "bab"
	tApp  = "shop"
	tDom  = "x.example"
)

// addrFixture: app "shop" switched, its app sender granted x.example, whose
// record lists only shop; instance senders a and b.
func addrFixture(t *testing.T, s release.Store) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	putSenderJSON(t, s, tAcct, tApp, &Sender{ID: SenderAppID, Scope: ScopeApp, Source: SourceDomain,
		Grant: &GrantBlock{Domains: []string{tDom, "shared.example"}}, Submission: &mailwire.Submission{On: true, At: now}})
	for _, d := range []struct {
		name string
		apps []string
	}{{tDom, []string{tApp}}, {"shared.example", []string{tApp, "other"}}} {
		if _, err := claimUnserializedPutDomain(ctx, s, tAcct, &DomainRecord{Domain: d.name, Kind: KindCustom, Apps: d.apps,
			Regions: map[string]*RegionState{"eu-west-1": {IdentityARN: "arn:aws:ses:eu-west-1:111111111111:identity/" + d.name, Status: StatusVerified}}, CreatedAt: now}, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a.shop.example", "b.shop.example"} {
		putSenderJSON(t, s, tAcct, tApp, &Sender{ID: id, Scope: ScopeInstance, Host: id, Source: SourceDomain})
	}
}

func senderOf(t *testing.T, s release.Store, id string) *Sender {
	t.Helper()
	sn, _, err := GetSender(context.Background(), s, tAcct, tApp, id)
	if err != nil || sn == nil {
		t.Fatalf("sender %s: %v %v", id, sn, err)
	}
	return sn
}

func keyHolder(t *testing.T, s release.Store, c string) (string, bool) {
	t.Helper()
	h, _, ok, err := readAddressClaim(context.Background(), s, AddressKey(tAcct, tApp, c))
	if err != nil {
		t.Fatal(err)
	}
	return h, ok
}

func TestGrantCanonical(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	sn, err := GrantAddress(context.Background(), s, tAcct, tApp, "a.shop.example", "Paul@X.Example", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(sn.Grant.Addresses) != 1 || sn.Grant.Addresses[0] != "paul@x.example" || len(sn.Reserving) != 0 {
		t.Fatalf("sender %+v grant %+v", sn, sn.Grant)
	}
	raw, _, err := s.Get(context.Background(), AddressKey(tAcct, tApp, "paul@x.example"))
	if err != nil {
		t.Fatal(err)
	}
	var c addressClaim
	if json.Unmarshal(raw, &c) != nil || c.Sender != "a.shop.example" {
		t.Fatalf("key body %s", raw)
	}
	// Idempotent: granting again writes nothing.
	cs := &countingStore{Store: s}
	if _, err := GrantAddress(context.Background(), cs, tAcct, tApp, "a.shop.example", "paul@x.example", time.Now()); err != nil || cs.count() != 0 {
		t.Fatalf("re-grant: %v, %d writes", err, cs.count())
	}
}

func TestGrantTakenRefusedBeforeWrite(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	if _, err := GrantAddress(context.Background(), s, tAcct, tApp, "a.shop.example", "paul@x.example", time.Now()); err != nil {
		t.Fatal(err)
	}
	cs := &countingStore{Store: s}
	for _, addr := range []string{"paul@x.example", "PAUL@x.example"} {
		if _, err := GrantAddress(context.Background(), cs, tAcct, tApp, "b.shop.example", addr, time.Now()); !errors.Is(err, ErrAddressTaken) {
			t.Fatalf("%s: %v, want ErrAddressTaken", addr, err)
		}
	}
	if cs.count() != 0 {
		t.Fatalf("refused grants wrote %d times", cs.count())
	}
	if h, _ := keyHolder(t, s, "paul@x.example"); h != "a.shop.example" {
		t.Fatalf("key holder %q", h)
	}
}

func TestGrantRefusalsBeforeWrite(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	cs := &countingStore{Store: s}
	ctx := context.Background()
	if _, err := GrantAddress(ctx, cs, tAcct, tApp, "a.shop.example", "p@shared.example", time.Now()); !errors.Is(err, ErrAddressDomainShared) {
		t.Errorf("shared: %v", err)
	}
	if _, err := GrantAddress(ctx, cs, tAcct, tApp, "a.shop.example", "p@nope.example", time.Now()); !errors.Is(err, ErrAddressDomainNotApp) {
		t.Errorf("not the app's: %v", err)
	}
	if _, err := GrantAddress(ctx, cs, tAcct, tApp, "a.shop.example", "pål@x.example", time.Now()); !errors.Is(err, mailwire.ErrAddressNotASCII) {
		t.Errorf("not ascii: %v", err)
	}
	if _, err := GrantAddress(ctx, cs, tAcct, tApp, "nobody.shop.example", "p@x.example", time.Now()); !errors.Is(err, ErrNoSuchSender) {
		t.Errorf("no sender: %v", err)
	}
	if cs.count() != 0 {
		t.Fatalf("refusals wrote %d times", cs.count())
	}
	// The limit counts the batch with what is held.
	for i := 0; i < MaxSenderAddresses; i++ {
		if _, err := GrantAddress(ctx, s, tAcct, tApp, "a.shop.example", string(rune('a'+i%26))+string(rune('a'+i/26))+"@x.example", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	cs = &countingStore{Store: s}
	if _, err := GrantAddress(ctx, cs, tAcct, tApp, "a.shop.example", "one-more@x.example", time.Now()); !errors.Is(err, ErrTooManyAddresses) || cs.count() != 0 {
		t.Errorf("limit: %v, %d writes", err, cs.count())
	}
	now := time.Now()
	if _, err := mutateSender(ctx, s, tAcct, tApp, "b.shop.example", func(sn *Sender) bool { sn.Removing = &now; return true }); err != nil {
		t.Fatal(err)
	}
	if _, err := GrantAddress(ctx, cs, tAcct, tApp, "b.shop.example", "b@x.example", time.Now()); !errors.Is(err, ErrSenderRemoving) || cs.count() != 0 {
		t.Errorf("removing: %v, %d writes", err, cs.count())
	}
}

// Through the production ClaimMailStore wrapper: a refused grant releases
// the gate, so the next gated mutation succeeds.
func TestGateReleasedAfterRefusal(t *testing.T) {
	ctx := t.Context()
	gate, admitter := &fixGate{}, &fixAdmitter{}
	base := release.NewDirStore(t.TempDir())
	addrFixture(t, base)
	s, err := NewClaimMailStore(base, gate, admitter, ClaimMailOwner{Console: "c", Enrollment: "e", Controller: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GrantAddress(ctx, s, tAcct, tApp, "a.shop.example", "paul@x.example", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := GrantAddress(ctx, s, tAcct, tApp, "b.shop.example", "paul@x.example", time.Now()); !errors.Is(err, ErrAddressTaken) {
		t.Fatalf("refusal: %v", err)
	}
	if gate.held {
		t.Fatal("the gate is held after an expected refusal")
	}
	if _, err := GrantAddress(ctx, s, tAcct, tApp, "b.shop.example", "dana@x.example", time.Now()); err != nil {
		t.Fatalf("next gated mutation: %v", err)
	}
}

func TestRevokeDeletesOnlyOwnKey(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	ctx := context.Background()
	if _, err := GrantAddress(ctx, s, tAcct, tApp, "a.shop.example", "paul@x.example", time.Now()); err != nil {
		t.Fatal(err)
	}
	sn, err := RevokeAddress(ctx, s, tAcct, tApp, "a.shop.example", "Paul@x.example", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(sn.Grant.Addresses) != 0 || len(sn.Releasing) != 0 {
		t.Fatalf("after revoke %+v", sn)
	}
	if _, ok := keyHolder(t, s, "paul@x.example"); ok {
		t.Fatal("key survived the revoke")
	}
	// A key naming another sender is never deleted by this sender's revoke
	// or recovery.
	body, _ := json.Marshal(addressClaim{Sender: "b.shop.example"})
	if _, err := s.Put(ctx, AddressKey(tAcct, tApp, "dana@x.example"), body, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := mutateSender(ctx, s, tAcct, tApp, "a.shop.example", func(sn *Sender) bool {
		sn.Releasing = append(sn.Releasing, "dana@x.example")
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverAddresses(ctx, s, tAcct, tApp, "a.shop.example"); err != nil {
		t.Fatal(err)
	}
	if h, ok := keyHolder(t, s, "dana@x.example"); !ok || h != "b.shop.example" {
		t.Fatalf("another sender's key: %q %v", h, ok)
	}
}

func TestDomainChangesRefusedWhileAddressesUse(t *testing.T) {
	ctx := context.Background()
	for _, state := range []string{"granted", "reserving", "releasing"} {
		s := release.NewDirStore(t.TempDir())
		addrFixture(t, s)
		if _, err := mutateSender(ctx, s, tAcct, tApp, "a.shop.example", func(sn *Sender) bool {
			switch state {
			case "granted":
				sn.Grant = &GrantBlock{Addresses: []string{"paul@x.example"}}
			case "reserving":
				sn.Reserving = []string{"paul@x.example"}
			case "releasing":
				sn.Releasing = []string{"paul@x.example"}
			}
			return true
		}); err != nil {
			t.Fatal(err)
		}
		cs := &countingStore{Store: s}
		var inUse *AddressesInUseError
		if err := refuseDomainShareWhileAddressesUse(ctx, cs, tAcct, "other", tDom); !errors.As(err, &inUse) || inUse.Count != 1 || !errors.Is(err, ErrAddressesInUse) {
			t.Errorf("%s: share: %v", state, err)
		}
		if err := refuseDomainRemoveWhileAddressesUse(ctx, cs, tAcct, tApp, tDom); !errors.Is(err, ErrAddressesInUse) {
			t.Errorf("%s: remove: %v", state, err)
		}
		if err := refuseDomainShareWhileAddressesUse(ctx, cs, tAcct, tApp, tDom); err != nil {
			t.Errorf("%s: the holding app re-ensuring its own domain: %v", state, err)
		}
		if cs.count() != 0 {
			t.Errorf("%s: refusals wrote %d times", state, cs.count())
		}
	}
	// Through the real walks: EnsureDomain by another app and RemoveDomain
	// by the holder both refuse before anything is written.
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	if _, err := GrantAddress(ctx, s, tAcct, tApp, "a.shop.example", "paul@x.example", time.Now()); err != nil {
		t.Fatal(err)
	}
	cs := &countingStore{Store: s}
	if _, _, err := EnsureDomain(ctx, cs, nil, nil, Deployment{Region: "eu-west-1"}, tAcct, "other", tDom, time.Now()); !errors.Is(err, ErrAddressesInUse) {
		t.Errorf("EnsureDomain: %v", err)
	}
	if _, err := RemoveDomain(ctx, cs, nil, nil, Deployment{Region: "eu-west-1"}, tAcct, tApp, tDom); !errors.Is(err, ErrAddressesInUse) {
		t.Errorf("RemoveDomain: %v", err)
	}
	if cs.count() != 0 {
		t.Errorf("walk refusals wrote %d times", cs.count())
	}
}
