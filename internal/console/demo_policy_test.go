package console

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoPolicyRoundTrip(t *testing.T) {
	st, _ := demoTestStore(t)
	cfg := demoTestConfig(t)
	in := demoTestAdmission(t, cfg)
	row, err := st.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	life, err := st.AppLife(row.AccountID, row.App)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	store := release.NewDirStore(t.TempDir())
	s := &Server{store: st, cfg: Config{Demo: cfg, Key: key, Releases: store}}
	for rev := uint64(1); rev <= 2; rev++ {
		if err := s.writeDemoPolicy(t.Context(), row, *life); err != nil {
			t.Fatal(err)
		}
		p, _, err := apppolicy.Get(t.Context(), store, pub, row.AccountSqid, row.App, time.Now())
		if err != nil || p.Demo == nil || p.Demo.ID != row.ID || p.Demo.Lifetime != life.Lifetime || p.Revision != rev || p.DefaultSize != "small" || p.EgressMode != "deny-all" {
			t.Fatalf("policy %+v %v", p, err)
		}
		saved, err := st.AppPolicyRecordContext(t.Context(), row.AccountID, row.App)
		if err != nil || saved.Revision != rev {
			t.Fatalf("revision not recorded: %+v %v", saved, err)
		}
	}
	life.Lifetime = "wrong"
	if err := s.writeDemoPolicy(t.Context(), row, *life); err == nil {
		t.Fatal("stale lifecycle accepted")
	}
}
