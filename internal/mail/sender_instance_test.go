package mail

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

func TestCanSendInstanceSender(t *testing.T) {
	now := time.Now()
	if !CanSend(&Sender{ID: "a.x.example", Scope: ScopeInstance}) {
		t.Error("a live instance sender cannot send")
	}
	if CanSend(&Sender{ID: "a.x.example", Scope: ScopeInstance, Removing: &now}) {
		t.Error("a removing instance sender can send")
	}
	if CanSend(&Sender{ID: SenderAppID, Scope: ScopeApp}) {
		t.Error("an app sender with no credential and no switch can send")
	}
	if !CanSend(&Sender{ID: SenderAppID, Scope: ScopeApp, Provisioned: &Provisioned{}}) {
		t.Error("a provisioned app sender cannot send")
	}
	if CanSend(nil) {
		t.Error("nil can send")
	}
}

func TestSenderOfCallerDecodesInstanceTag(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	const mailer = "carlos-mailer-eu-west-1"
	tags := map[string]string{mailwire.TagAccount: "bab", mailwire.TagApp: "shop", mailwire.TagSender: mailwire.SenderTag("a.x.example")}
	acct, app, sender, ok := SenderOfCaller(ctx, s, mailer, tags)
	if !ok || acct != "bab" || app != "shop" || sender != "a.x.example" {
		t.Fatalf("SenderOfCaller = %q %q %q %v", acct, app, sender, ok)
	}
	raw := map[string]string{mailwire.TagAccount: "bab", mailwire.TagApp: "shop", mailwire.TagSender: "a.x.example"}
	if _, _, _, ok := SenderOfCaller(ctx, s, mailer, raw); ok {
		t.Error("an undecoded sender tag was believed")
	}
	appTags := map[string]string{mailwire.TagAccount: "bab", mailwire.TagApp: "shop", mailwire.TagSender: "app"}
	if _, _, sender, ok := SenderOfCaller(ctx, s, mailer, appTags); !ok || sender != SenderAppID {
		t.Errorf("app tag: %q %v", sender, ok)
	}
	// A non-mailer caller's tags are never read: today's parse result.
	acct, app, sender, ok = SenderOfCaller(ctx, s, UserName("bab", "other"), tags)
	if !ok || acct != "bab" || app != "other" || sender != SenderAppID {
		t.Errorf("non-mailer caller = %q %q %q %v", acct, app, sender, ok)
	}
}

// failGetStore fails Get for one key.
type failGetStore struct {
	release.Store
	key string
}

func (f failGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.key {
		return nil, "", errors.New("injected read failure")
	}
	return f.Store.Get(ctx, key)
}

func putSenderJSON(t *testing.T, s release.Store, acct, app string, sn *Sender) {
	t.Helper()
	if _, err := claimUnserializedPutSender(context.Background(), s, acct, app, sn, ""); err != nil {
		t.Fatal(err)
	}
}

func TestListSendersStrictFailsOnUnreadable(t *testing.T) {
	ctx := context.Background()
	base := release.NewDirStore(t.TempDir())
	putSenderJSON(t, base, "bab", "shop", &Sender{ID: SenderAppID, Scope: ScopeApp, Source: SourceDomain})
	putSenderJSON(t, base, "bab", "shop", &Sender{ID: "b.x.example", Scope: ScopeInstance, Host: "b.x.example"})
	putSenderJSON(t, base, "bab", "shop", &Sender{ID: "a.x.example", Scope: ScopeInstance, Host: "a.x.example"})

	all, err := ListSendersStrict(ctx, base, "bab", "shop")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, sn := range all {
		ids = append(ids, sn.ID)
	}
	if strings.Join(ids, ",") != "app,a.x.example,b.x.example" {
		t.Fatalf("order %v", ids)
	}
	if got := InstanceSenders(all); len(got) != 2 || got[0].ID != "a.x.example" {
		t.Fatalf("InstanceSenders = %v", got)
	}

	bad := failGetStore{Store: base, key: SenderKey("bab", "shop", "b.x.example")}
	if _, err := ListSendersStrict(ctx, bad, "bab", "shop"); !errors.Is(err, ErrSenderInventory) {
		t.Fatalf("unreadable: %v, want ErrSenderInventory", err)
	}
	if _, err := base.Put(ctx, SenderKey("bab", "shop", "c.x.example"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ListSendersStrict(ctx, base, "bab", "shop"); !errors.Is(err, ErrSenderInventory) {
		t.Fatalf("malformed: %v, want ErrSenderInventory", err)
	}
	if err := base.Delete(ctx, SenderKey("bab", "shop", "c.x.example")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// The mailer reads instance senders through mailwire.SenderView: every
// field the view names survives the round trip, and the copied rules equal
// this package's.
func TestSenderViewDecodesInstanceSender(t *testing.T) {
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	sn := &Sender{
		Schema: 1, ID: "a.x.example", Scope: ScopeInstance, Host: "a.x.example", Source: SourceDomain,
		Grant:          &GrantBlock{Domains: []string{}, DailyCap: 40, Addresses: []string{"paul@x.example"}},
		Pause:          &mailwire.Pause{Kind: mailwire.PauseKindCap, At: at},
		Reserving:      []string{"r@x.example"},
		Releasing:      []string{"q@x.example"},
		Removing:       &at,
		InstancesPause: &mailwire.Pause{Kind: mailwire.PauseKindPlan, At: at},
	}
	body, err := json.Marshal(sn)
	if err != nil {
		t.Fatal(err)
	}
	var v mailwire.SenderView
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	if v.Scope != ScopeInstance || v.Host != "a.x.example" || v.Removing == nil || !v.Removing.Equal(at) ||
		v.InstancesPause == nil || v.InstancesPause.Kind != mailwire.PauseKindPlan ||
		v.Grant == nil || len(v.Grant.Addresses) != 1 || v.Grant.Addresses[0] != "paul@x.example" || v.Grant.DailyCap != 40 {
		t.Fatalf("view %+v grant %+v", v, v.Grant)
	}
	if ScopeInstance != mailwire.ScopeInstance {
		t.Error("ScopeInstance differs from mailwire's")
	}
	if domainRe.String() != mailwire.AddressDomainPattern() {
		t.Error("mailwire's address domain rule differs from domainRe")
	}
	if senderIDRe.String() != mailwire.SenderIDPattern() {
		t.Error("mailwire's sender id rule differs from senderIDRe")
	}
}
