package host

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/release"
)

var _ interface {
	Proven(context.Context, hostclaim.Observed, hostclaim.Admission, []string) (map[string]bool, error)
} = ClaimOriginProof{}

// The moves session will adopt the batch signature after Plan 15 lands.
// This test-only bridge checks compatibility with its current singleton API.
type plan15SingleOriginAdapter struct{ ClaimOriginProof }

var _ movesOriginProof = plan15SingleOriginAdapter{}

func (p plan15SingleOriginAdapter) Proven(ctx context.Context, o hostclaim.Observed, in hostclaim.Admission, generation string) (bool, error) {
	proven, err := p.ClaimOriginProof.Proven(ctx, o, in, []string{generation})
	return proven[generation], err
}

func TestPlan15MovesProof(t *testing.T) {
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	t.Setenv("CARLOS_HOST_CLAIM_ORIGINS", "1")
	s := release.NewDirStore(t.TempDir())
	host := "test.example"
	o, err := hostclaim.Read(t.Context(), s, host)
	if err != nil {
		t.Fatal(err)
	}
	n := hostclaim.NewHolder{Family: "instance", Key: "apps/bab/app/instances/test.example.json", Account: "bab", App: "app", Host: host, Region: "ie", CreatedAt: time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)}
	o, err = hostclaim.Update(t.Context(), s, o, hostclaim.BeginCreate(n, []byte(`{"host":"test.example","account":"bab","app":"app","created_at":"2026-10-12T00:00:00Z"}`), "create", "console", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	o, err = hostclaim.Update(t.Context(), s, o, hostclaim.CompleteCreate("create", "box"))
	if err != nil {
		t.Fatal(err)
	}
	o, err = hostclaim.Update(t.Context(), s, o, hostclaim.AdmitWriter(hostclaim.Admission{Box: "box", Mode: "cold", Region: "ie", NewGeneration: "admitted"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		home, region, generation string
		want                     bool
	}{
		{"", "ie", "admitted", true}, {"ie", "@home", "admitted", true}, {"", "@home", "admitted", false},
		{"ie", "uk", "admitted", false}, {"", "ie", "prepared", false},
	} {
		p := ClaimOriginProof{Claims: s, HomeRegion: tc.home, Region: tc.region}
		got, err := p.Proven(t.Context(), o, hostclaim.Admission{NewGeneration: tc.generation}, []string{tc.generation})
		if got[tc.generation] != tc.want || err != nil {
			t.Fatalf("%+v: %v %v", tc, got, err)
		}
		var adapter movesOriginProof = plan15SingleOriginAdapter{p}
		one, err := adapter.Proven(t.Context(), o, hostclaim.Admission{NewGeneration: tc.generation}, tc.generation)
		if one != tc.want || err != nil {
			t.Fatalf("singleton adapter %+v: %v %v", tc, one, err)
		}
	}
}
