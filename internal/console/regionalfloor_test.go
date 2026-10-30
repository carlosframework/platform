package console

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// The regional floor (#447 W7, spec §10.2) mirrors the rootfs floor's
// tests line for line (rootfsfloor_test.go), with a regional claim in the
// deployment. Every channel here is above the rootfs floor, so only the
// regional judge can refuse.

const rdFloorClaimHost = "shop.example.com"

// rdFloorWant is RD-30 for stable at from, moving to target.
func rdFloorWant(from, target string) string {
	return "stable runs " + from + ". this deployment has a regional domain, so it must run v0.31.0 or later. " + target + " is not one. to move the channel there anyway, pass --allow-below-regional-floor"
}

// claimListCounter counts the claim listings a promotion makes (spec §11:
// an update that does not cross the floor reads no claims). fail makes
// every claim listing an error.
type claimListCounter struct {
	release.Store
	lists int
	fail  bool
}

func (s *claimListCounter) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, domains.ClaimsPrefix) {
		s.lists++
		if s.fail {
			return nil, errors.New("claims listing unavailable")
		}
	}
	return s.Store.List(ctx, prefix)
}

func (s *claimListCounter) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	if strings.HasPrefix(prefix, domains.ClaimsPrefix) {
		s.lists++
		if s.fail {
			return nil, errors.New("claims listing unavailable")
		}
	}
	return s.Store.(release.ModLister).ListMod(ctx, prefix)
}

// [W7] A channel at the regional floor is never promoted or rolled back
// below it, or to a release whose version does not parse, while a regional
// claim exists, without the override; the refusal comes before any
// activation reservation exists. The rootfs override does not stand in for
// it.
func TestRegionalFloorRefusesBeforeReservation(t *testing.T) {
	s, d, target := activationFixtureAt(t, "v0.31.0", "v0.30.2", "v0.28.0")
	putRegionalClaim(t, d.Store, rdFloorClaimHost, "acct", "shop", rdHomeHost, false, false)
	want := rdFloorWant("v0.31.0", "v0.30.2")
	if _, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{}); !errors.Is(err, errRegionalFloorPromotion) || err.Error() != want {
		t.Fatalf("promote below the floor = %v\nwant %q", err, want)
	}
	noActivations(t, d)
	if _, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowRootfsFloor: true}); !errors.Is(err, errRegionalFloorPromotion) || err.Error() != want {
		t.Fatalf("promote below the floor with the rootfs override = %v\nwant %q", err, want)
	}
	noActivations(t, d)
	if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false); !errors.Is(err, errRegionalFloorPromotion) || err.Error() != want {
		t.Fatalf("rollback below the floor = %v\nwant %q", err, want)
	}
	if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", true, false, false); !errors.Is(err, errRegionalFloorPromotion) || err.Error() != want {
		t.Fatalf("rollback below the floor with the rootfs override = %v\nwant %q", err, want)
	}
	noActivations(t, d)
	if v := currentVersion(t, s, d); v != "v0.31.0" {
		t.Fatalf("the pointer moved to %s", v)
	}
	// An unparseable target meets the rootfs floor first; with its override
	// the regional floor refuses it too.
	for target, refused := range map[string]bool{"4f3c2a1": true, "": true, "v0.30.99": true, "v0.31.0": false, "v0.32.1": false} {
		_, err := s.systemFloorGate(t.Context(), "router", "stable", target, true, false, false)
		if errors.Is(err, errRegionalFloorPromotion) != refused {
			t.Errorf("systemFloorGate(%q) = %v, refused want %v", target, err, refused)
		}
	}
	// A channel with no pointer yet has nothing to protect.
	if _, err := s.systemFloorGate(t.Context(), "router", "canary", "v0.30.2", false, false, false); err != nil {
		t.Errorf("a channel with no pointer = %v", err)
	}

	// With the override the promotion reserves and publishes, and the
	// pointer records it (and not the rootfs one).
	p, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowRegionalFloor: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Current.Version != "v0.30.2" || !p.AllowBelowRegionalFloor || p.AllowBelowRootfsFloor {
		t.Fatalf("the override's promotion = %+v", p)
	}
}

// The floor applies only while a regional claim exists: with none, or with
// only single-mode claims, a channel at the floor moves below it as before,
// and the pointer carries no override.
func TestRegionalFloorLeavesAChannelAloneWithoutRegionalClaims(t *testing.T) {
	for _, single := range []bool{false, true} {
		for _, mode := range []string{"promote", "rollback"} {
			name := mode + "/no-claims"
			if single {
				name = mode + "/single-mode-claim"
			}
			t.Run(name, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, "v0.31.0", "v0.30.2", "v0.28.0")
				if single {
					seedSingleClaim(t, d.Store)
				}
				var p *release.SystemPointer
				var err error
				if mode == "rollback" {
					p, err = s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
				} else {
					p, err = s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{})
				}
				if err != nil || p.Current.Version != "v0.30.2" || p.AllowBelowRegionalFloor {
					t.Fatalf("single-mode claim %v: %s below the floor = %+v, %v", single, mode, p, err)
				}
			})
		}
	}
}

// seedSingleClaim stores a single-mode claim through the real writer.
func seedSingleClaim(t *testing.T, st release.Store) {
	t.Helper()
	if _, _, err := domains.AttachClaim(t.Context(), st, domains.Claim{Host: "shop.example.net", Account: "acct", App: "shop", Route: rdHomeHost, CreatedAt: "2026-10-29T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
}

// A channel below the floor moves as before, with or without the override,
// regional claim or not.
func TestRegionalFloorLeavesAChannelBelowItAlone(t *testing.T) {
	s, d, target := activationFixtureAt(t, "v0.30.0", "v0.30.2", "v0.28.0")
	putRegionalClaim(t, d.Store, rdFloorClaimHost, "acct", "shop", rdHomeHost, false, false)
	if p, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{}); err != nil || p.Current.Version != "v0.30.2" {
		t.Fatalf("promote below the floor from below it = %+v, %v", p, err)
	}
}

// [W7] The override is part of the reservation's request: a retry whose
// override differs from a pending reservation is refused, never handed its
// signed pointer. Both transitions, for a promote and a rollback, each
// after a failed publication and a console restart. The channel is below
// the floor, so only the request identity tells the two requests apart.
func TestRegionalFloorOverrideIsPartOfTheRequest(t *testing.T) {
	for _, first := range []bool{true, false} {
		for _, mode := range []string{"promote", "rollback"} {
			t.Run(mode, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, "v0.30.0", "v0.30.2", "v0.28.0")
				putRegionalClaim(t, d.Store, rdFloorClaimHost, "acct", "shop", rdHomeHost, false, false)
				move := func(s *Server, allow bool) (*release.SystemPointer, error) {
					if mode == "rollback" {
						return s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, allow, false)
					}
					return s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowRegionalFloor: allow})
				}
				// The first request reserves, and its publication fails.
				s.cfg.Releases = &activationFaultStore{Store: d.Store, fail: true}
				if _, err := move(s, first); err == nil {
					t.Fatal("the failed publication succeeded")
				}
				o, err := d.Read(t.Context())
				if err != nil || len(o.Roster.Activations) != 1 {
					t.Fatalf("after the failed publication: %v, %v", o.Roster.Activations, err)
				}
				// A restarted console, the other override: refused.
				restarted := &Server{cfg: s.cfg}
				restarted.cfg.Releases = d.Store
				var held activationHeldError
				if _, err := move(restarted, !first); !errors.As(err, &held) {
					t.Fatalf("allow %v after a held allow %v = %v, want the held reservation's refusal", !first, first, err)
				}
				if v := currentVersion(t, restarted, d); v != "v0.30.0" {
					t.Fatalf("the refused retry published: the pointer is at %s", v)
				}
				// The same override publishes the held reservation, as signed.
				p, err := move(restarted, first)
				if err != nil {
					t.Fatal(err)
				}
				if p.Current.Version != "v0.30.2" || p.AllowBelowRegionalFloor != first {
					t.Fatalf("the held reservation published %+v, want v0.30.2 with override %v", p, first)
				}
			})
		}
	}
}

// [W7] Both judges decide on the one pointer read, and the publication is
// bound to its ETag. A below-floor request checks against v0.30.0 with a
// regional claim present and passes; another console then moves the
// channel to v0.31.0; the request resumes and must not publish over it.
// Were the regional judge to read the pointer again, it would see v0.31.0
// and refuse with the floor instead of the CAS conflict this asserts.
func TestRegionalFloorBindsTheJudgedPointer(t *testing.T) {
	for _, mode := range []string{"promote", "rollback"} {
		for _, reserved := range []bool{true, false} {
			name := mode + "/unreserved"
			if reserved {
				name = mode + "/reserved"
			}
			t.Run(name, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, "v0.30.0", "v0.30.2", "v0.28.0")
				putRegionalClaim(t, d.Store, rdFloorClaimHost, "acct", "shop", rdHomeHost, false, false)
				if !reserved {
					unreserved(t, d)
				}
				floor := target
				floor.Version, floor.ReleaseTag, floor.Source = "v0.31.0", "v0.31.0", "release:v0.31.0"
				floor.Artifacts = map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey("v0.31.0", "linux-amd64"), SHA256: target.Artifacts["linux-amd64"].SHA256}}
				promoted := false
				s.cfg.Releases = &interleavingStore{Store: d.Store, between: func() {
					if _, err := release.PromoteSystem(context.Background(), d.Store, release.RootSigner(s.cfg.Key), "router", "stable", floor, release.SystemPromoteOptions{}); err != nil {
						t.Errorf("the other console's promotion: %v", err)
					}
					promoted = true
				}}
				var err error
				if mode == "rollback" {
					_, err = s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
				} else {
					_, err = s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{})
				}
				if !promoted {
					t.Fatal("the interleaving never ran: the request read the pointer once")
				}
				if !errors.Is(err, release.ErrCASConflict) {
					t.Fatalf("the resumed request = %v, want a CAS conflict", err)
				}
				if v := currentVersion(t, s, d); v != "v0.31.0" {
					t.Fatalf("the resumed request published over v0.31.0: the pointer is at %s", v)
				}
				noActivations(t, d)
			})
		}
	}
}

// [W7] An unreserved rollback carries the operator's regional override
// onto the signed pointer, as the reserved one does.
func TestRegionalFloorUnreservedRollbackKeepsTheOverride(t *testing.T) {
	s, d, _ := activationFixtureAt(t, "v0.31.0", "v0.30.2", "v0.28.0")
	putRegionalClaim(t, d.Store, rdFloorClaimHost, "acct", "shop", rdHomeHost, false, false)
	unreserved(t, d)
	p, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Current.Version != "v0.30.2" || !p.AllowBelowRegionalFloor {
		t.Fatalf("the unreserved rollback published %+v, want v0.30.2 with the override", p)
	}
	signed, _, err := release.GetSystemPointer(t.Context(), d.Store, d.PublicKey, "router", "stable")
	if err != nil || !signed.AllowBelowRegionalFloor {
		t.Fatalf("the signed pointer lost the override: %+v, %v", signed, err)
	}
}

// [W7] A claim the listing shows but nobody could read counts as regional:
// it might be one. A claims listing that fails refuses outright, override
// or not, and reserves nothing.
func TestRegionalFloorCountsAnUnreadClaim(t *testing.T) {
	s, d, target := activationFixtureAt(t, "v0.31.0", "v0.30.2", "v0.28.0")
	if _, err := d.Store.Put(t.Context(), domains.ClaimKey(rdFloorClaimHost), []byte("{not a claim"), ""); err != nil {
		t.Fatal(err)
	}
	want := rdFloorWant("v0.31.0", "v0.30.2")
	if _, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{}); !errors.Is(err, errRegionalFloorPromotion) || err.Error() != want {
		t.Fatalf("promote with an unread claim = %v\nwant %q", err, want)
	}
	if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false); !errors.Is(err, errRegionalFloorPromotion) || err.Error() != want {
		t.Fatalf("rollback with an unread claim = %v\nwant %q", err, want)
	}
	noActivations(t, d)

	s.cfg.Releases = &claimListCounter{Store: d.Store, fail: true}
	for _, allow := range []bool{false, true} {
		if _, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowRegionalFloor: allow}); err == nil || errors.Is(err, errRegionalFloorPromotion) {
			t.Fatalf("promote (override %v) over a failed claims listing = %v, want the listing's error", allow, err)
		}
		if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, allow, false); err == nil || errors.Is(err, errRegionalFloorPromotion) {
			t.Fatalf("rollback (override %v) over a failed claims listing = %v, want the listing's error", allow, err)
		}
	}
	noActivations(t, d)
	if v := currentVersion(t, s, d); v != "v0.31.0" {
		t.Fatalf("the pointer moved to %s", v)
	}
}

// [W7, spec §11] Claims are read only when the move crosses the floor: a
// channel moving at or above it, or one already below it, makes no claims
// listing on promote or rollback. One that crosses with the override makes
// exactly one. (T10 R1) One that crosses without it and finds no regional
// claim makes two: the early judgment, and the binding one under
// regionalMu just before the pointer write (spec §11 rev 5.3).
func TestRegionalFloorReadsNoClaimsWhenNotCrossing(t *testing.T) {
	for _, c := range []struct {
		name, from, to string
		regional       bool
		lists          int
	}{
		{"above", "v0.31.0", "v0.32.0", true, 0},
		{"below", "v0.30.0", "v0.30.2", true, 0},
		{"crossing", "v0.31.0", "v0.30.2", true, 1},
		{"crossing-without-a-regional-claim", "v0.31.0", "v0.30.2", false, 2},
	} {
		for _, mode := range []string{"promote", "rollback"} {
			t.Run(c.name+"/"+mode, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, c.from, c.to, "v0.28.0")
				if c.regional {
					putRegionalClaim(t, d.Store, rdFloorClaimHost, "acct", "shop", rdHomeHost, false, false)
				}
				counter := &claimListCounter{Store: d.Store}
				s.cfg.Releases = counter
				// With a regional claim the override lets the crossing case
				// publish, so each case runs the whole promotion; without
				// one none is needed.
				allow := c.regional
				var err error
				if mode == "rollback" {
					_, err = s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, allow, false)
				} else {
					_, err = s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowRegionalFloor: allow})
				}
				if err != nil {
					t.Fatal(err)
				}
				if counter.lists != c.lists {
					t.Fatalf("%s %s -> %s listed the claims %d times, want %d", mode, c.from, c.to, counter.lists, c.lists)
				}
				if v := currentVersion(t, s, d); v != c.to {
					t.Fatalf("the pointer is at %s, want %s", v, c.to)
				}
			})
		}
	}
}

// [T10 R1 P1, test (a)] The judgment that no regional claim exists holds
// through the pointer write. A regional claim written after the early
// judgment (and, reserved, after the reservation) and before the
// publication refuses the downgrade: the regional floor is judged again
// under regionalMu with the write. Promote and rollback, reserved and
// unreserved.
func TestRegionalFloorJudgesAgainAtPublication(t *testing.T) {
	for _, mode := range []string{"promote", "rollback"} {
		for _, reserved := range []bool{true, false} {
			name := mode + "/unreserved"
			if reserved {
				name = mode + "/reserved"
			}
			t.Run(name, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, "v0.31.0", "v0.30.2", "v0.28.0")
				if !reserved {
					unreserved(t, d)
				}
				ran := false
				s.regionalFloorHooks.beforeLock = func() {
					ran = true
					putRegionalClaim(t, d.Store, rdFloorClaimHost, "acct", "shop", rdHomeHost, false, false)
				}
				var err error
				if mode == "rollback" {
					_, err = s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
				} else {
					_, err = s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{})
				}
				if !ran {
					t.Fatal("the hook never ran: nothing sat between the judgment and the publication")
				}
				if want := rdFloorWant("v0.31.0", "v0.30.2"); !errors.Is(err, errRegionalFloorPromotion) || err.Error() != want {
					t.Fatalf("%s with a claim written before the publication = %v\nwant %q", mode, err, want)
				}
				if v := currentVersion(t, s, d); v != "v0.31.0" {
					t.Fatalf("the downgrade published: the pointer is at %s", v)
				}
			})
		}
	}
}

// [T10 R1 P1, test (b)] A rollback reserved without either override whose
// pointer write failed is judged again when it is retried: a regional
// claim created in between refuses it, on a restarted console too. A
// publication that had already landed keeps its idempotent answer. The
// promote's retry meets the early judgment on the same pointer.
func TestRegionalFloorJudgesAHeldRollbackAgain(t *testing.T) {
	for _, mode := range []string{"rollback", "promote"} {
		for _, landed := range []bool{false, true} {
			name := mode + "/unpublished"
			if landed {
				name = mode + "/landed"
			}
			t.Run(name, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, "v0.31.0", "v0.30.2", "v0.28.0")
				move := func(s *Server) (*release.SystemPointer, error) {
					if mode == "rollback" {
						return s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
					}
					return s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{})
				}
				// The first attempt reserves and its write fails, or lands
				// with its answer lost.
				s.cfg.Releases = &activationFaultStore{Store: d.Store, fail: true, commit: landed, hide: landed}
				if _, err := move(s); err == nil {
					t.Fatal("the failed publication succeeded")
				}
				o, err := d.Read(t.Context())
				if err != nil || len(o.Roster.Activations) != 1 {
					t.Fatalf("after the failed publication: %v, %v", o.Roster.Activations, err)
				}
				putRegionalClaim(t, d.Store, rdFloorClaimHost, "acct", "shop", rdHomeHost, false, false)
				restarted := &Server{cfg: s.cfg}
				restarted.cfg.Releases = d.Store
				p, err := move(restarted)
				if landed {
					if err != nil || p.Current.Version != "v0.30.2" {
						t.Fatalf("the retry of a landed %s = %+v, %v; want its idempotent answer", mode, p, err)
					}
					return
				}
				if want := rdFloorWant("v0.31.0", "v0.30.2"); !errors.Is(err, errRegionalFloorPromotion) || err.Error() != want {
					t.Fatalf("the retry of a held %s after a claim = %v\nwant %q", mode, err, want)
				}
				if v := currentVersion(t, restarted, d); v != "v0.31.0" {
					t.Fatalf("the held %s published: the pointer is at %s", mode, v)
				}
			})
		}
	}
}

// regionalWorldOnStable is the placements world with the stable system
// channel published at v0.31.0 over v0.30.2 (the unreserved mode: no host
// floor), which every world box follows (its heartbeat names no channel).
func regionalWorldOnStable(t *testing.T, code string) *regionalWorld {
	t.Helper()
	w := newRegionalWorld(t, code)
	sg := release.RootSigner(w.fx.priv)
	for _, v := range []string{"v0.30.2", rdFloor()} {
		rel := release.SystemRelease{Version: v, Source: "release:" + v, ReleaseTag: v, Artifacts: map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey(v, "linux-amd64"), SHA256: strings.Repeat("a", 64)}}}
		if _, err := release.PromoteSystem(t.Context(), w.fx.rel, sg, "router", "stable", rel, release.SystemPromoteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// [T10 R1 P1, test (a), the mutex] A placements PUT that arrives while a
// downgrade is between its judgment and its pointer write waits for the
// write and then meets the downgraded pointer at its barrier: refused, no
// claim. The hook holds the publication inside its critical section for up
// to a second while the PUT runs; under regionalMu the PUT cannot finish
// in that time, so the answer does not depend on timing. Without the
// mutex the PUT would create the claim and the downgrade would publish
// over it.
func TestRegionalFloorPublicationHoldsRegionalMu(t *testing.T) {
	w := regionalWorldOnStable(t, "code-rdfloor-mutex")
	var put <-chan rdAnswer
	w.fx.srv.regionalFloorHooks.locked = func() {
		// [T10 R2 P2-2] Deterministic: the hook runs inside the critical
		// section, so regionalMu must be held here whatever the scheduling.
		if w.fx.srv.regionalMu.TryLock() {
			w.fx.srv.regionalMu.Unlock()
			t.Error("the publication hook ran without regionalMu held")
		}
		put = w.putAsync(rdHost)
		select {
		case r := <-put:
			done := make(chan rdAnswer, 1)
			done <- r
			put = done
		case <-time.After(time.Second):
		}
	}
	p, err := w.fx.srv.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
	if err != nil || p.Current.Version != "v0.30.2" {
		t.Fatalf("the rollback = %+v, %v; want v0.30.2 (no regional claim when it was judged)", p, err)
	}
	if put == nil {
		t.Fatal("the hook never ran")
	}
	r := <-put
	if r.err != nil {
		t.Fatal(r.err)
	}
	requireRefusal(t, "a PUT racing the downgrade", r.code, r.out, http.StatusConflict, placementsChannelBelowFloorMsg("stable", "v0.30.2", rdFloor()))
	w.requireNoClaim(t, rdHost, "a PUT racing the downgrade")
}
