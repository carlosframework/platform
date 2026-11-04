package console

import (
	"context"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestDomainPurchaseHACapacityRetries(t *testing.T) {
	for _, evidence := range []string{"zero", "unknown"} {
		t.Run(evidence, func(t *testing.T) {
			f := newPurchaseFixture(t)
			pages := pagesTo(t)
			purchasePages := 0
			previousPage := pageDomainPurchase
			pageDomainPurchase = func(context.Context, string, string, string) error {
				purchasePages++
				return nil
			}
			t.Cleanup(func() { pageDomainPurchase = previousPage })
			ctx := context.Background()
			p := f.start(t)
			f.authorise(t, p)
			p = f.until(t, p.ID, PurchaseCaptured)
			f.srv.cfg.Registry = f.regPath
			f.srv.cfg.HomeRegion = "ie"
			f.srv.cfg.HARegions = []string{"ie"}
			m := release.Manifest{Schema: 1, App: p.App, Version: "v1", Kind: "binary", BuiltAt: "2026-07-03T10:00:00Z", Artifacts: map[string]release.Artifact{"linux-amd64": {File: p.App}}}
			if err := release.Ship(ctx, f.rel, f.acct.Sqid, m, map[string][]byte{"linux-amd64": []byte("binary v1")}); err != nil {
				t.Fatal(err)
			}
			if err := release.Promote(ctx, f.rel, f.priv, f.acct.Sqid, p.App, "edge", "v1"); err != nil {
				t.Fatal(err)
			}
			createCapacityEvidence(t, f.srv, evidence, nil)
			control := &haCreateStore{Store: f.srv.cfg.Releases}
			f.srv.cfg.Releases = control
			local := capacityLocalWrites(t, f.consoleFixture)
			before := bucketState(t, f.rel)
			wantReason := capacityUnknownIE
			if evidence == "zero" {
				wantReason = noCapacityRefusal("ie")
			}
			for _, attempts := range []int{0, 9, 10} {
				if err := f.srv.movePurchase(ctx, p, p.State, func(p *DomainPurchase) { p.Attempts = attempts }); err != nil {
					t.Fatal(err)
				}
				for pass := 0; pass < 3; pass++ {
					if err := f.srv.domainPurchasePass(ctx); err != nil {
						t.Fatal(err)
					}
					p = f.read(t, p.ID)
					if p.State != PurchaseCaptured || p.Reason != wantReason || p.Attempts != attempts || purchasePages != 0 {
						t.Errorf("attempts=%d pass=%d: state=%s reason=%q attempts=%d purchase pages=%d", attempts, pass, p.State, p.Reason, p.Attempts, purchasePages)
					}
					if writes, _ := control.counts(); writes != 0 {
						t.Fatalf("capacity refusal attempted %d bucket writes", writes)
					}
					local()
					if after := bucketState(t, f.rel); !reflect.DeepEqual(before, after) {
						t.Fatal("capacity refusal changed records or claims")
					}
				}
			}
			if evidence == "zero" {
				expectPages(t, pages, noRoomSubject("ie"))
			} else {
				expectPages(t, pages)
			}
			createCapacityEvidence(t, f.srv, "allow", nil)
			if err := f.srv.domainPurchasePass(ctx); err != nil {
				t.Fatal(err)
			}
			p = f.read(t, p.ID)
			if p.State != PurchaseDone || p.Reason != "" || p.Attempts != 11 || purchasePages != 0 {
				t.Fatalf("positive evidence: %+v purchase pages=%d", p, purchasePages)
			}
			for _, host := range []string{p.Domain, "www." + p.Domain} {
				claim, err := domains.GetClaim(ctx, f.rel, host)
				if err != nil || claim.Account != f.acct.Sqid || claim.App != p.App {
					t.Fatalf("claim %s: %+v %v", host, claim, err)
				}
				record, err := provision.GetRecord(ctx, f.rel, f.acct.Sqid, p.App, host)
				if err != nil || record.Kind != "static" {
					t.Fatalf("record %s: %+v %v", host, record, err)
				}
			}
		})
	}
}
