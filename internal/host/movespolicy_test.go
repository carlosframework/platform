package host

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	mpHost   = "shop.example"
	mpOp     = "mv_policy"
	mpInc    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	mpTarget = "uk-box"
	mpSource = "ie-box"
)

// mpClaim is the claim after the flip: landing for mpOp at phase, the
// target executing, the holder at stamp 7.
func mpClaim(kind, phase string) *hostclaim.Claim {
	return &hostclaim.Claim{V: 1, Host: mpHost, Gen: 9,
		Holder: &hostclaim.Holder{Family: "instance", Account: "bab", App: "titogo", Incarnation: mpInc, Stamp: 7, Generation: "g-src", Session: 3, Location: "instances/" + mpHost + "/" + mpInc},
		Op: hostclaim.Op{Kind: kind, ID: mpOp, Phase: phase, Exec: mpTarget, Participants: []string{mpSource, mpTarget},
			Intent: map[string]string{"to": "uk", "source": mpSource, "target": mpTarget, "source_enrollment": "enr-ie"}}}
}

// mpSelection is the selection hostbox.WorkSource would capture for that
// claim on the target.
func mpSelection(c *hostclaim.Claim, action string) hostbox.Selection {
	return hostbox.Selection{Host: mpHost, Action: action, Box: mpTarget, Region: "uk",
		Captured: hostguard.Captured{Incarnation: c.Holder.Incarnation, Stamp: c.Holder.Stamp},
		Kind:     c.Op.Kind, Op: c.Op.ID, Phase: c.Op.Phase, Generation: c.Holder.Generation, Session: c.Holder.Session}
}

// mpPins are the inputs the move pinned at readiness.
func mpPins() *provision.MoveInputs {
	return &provision.MoveInputs{BundleETags: map[string]string{"default": "e-default", "environment": "e-env"}, OverlayETag: "e-overlay", Release: "v1.2.3"}
}

// mpRecord is the landing record the reader answers: this move, this
// incarnation, landing, with the pins.
func mpRecord() *provision.Record {
	return &provision.Record{Host: mpHost, Account: "bab", App: "titogo", Region: "uk",
		Move: &provision.MoveState{ID: mpOp, Incarnation: mpInc, From: "ie", To: "uk", State: provision.MoveLanding, LandingPhase: provision.LandConfigured, Inputs: mpPins()}}
}

// mpReader counts its reads and answers rec, or err.
type mpReader struct {
	reads int
	rec   *provision.Record
	err   error
	args  []string
}

func (r *mpReader) read(_ context.Context, acct, app, host string) (*provision.Record, error) {
	r.reads++
	r.args = []string{acct, app, host}
	if r.err != nil {
		return nil, r.err
	}
	return r.rec, nil
}

// mpPolicy is the policy over a reader answering the landing record.
func mpPolicy() (func(context.Context, *hostclaim.Claim, hostbox.Selection, hostwrite.Identity) error, *mpReader) {
	r := &mpReader{rec: mpRecord()}
	return MovesClaimPolicy(r.read), r
}

// mpIdentity is the identity that fits the action: the pinned config and
// release for the held writes, nothing for the rest.
func mpIdentity(action string) hostwrite.Identity {
	switch action {
	case "held-config":
		return HeldConfigIdentity(mpPins().BundleETags, mpPins().OverlayETag)
	case "held-release":
		return hostwrite.Identity{Release: "v1.2.3"}
	}
	return hostwrite.Identity{}
}

var mpActions = []string{"held-config", "held-release", "held-timers", "restore", "spawn", "seed", "writer", "install"}

// Every action against every landing phase, including the probe's and the
// commit's: granted exactly where the table says, refused with the typed
// error everywhere else. The same cells through hostbox.Policy.Check with
// the registry hold the landing has.
func TestMovesClaimPolicyGrantsByPhase(t *testing.T) {
	granted := map[string]map[string]bool{
		provision.LandLocal:      {"held-timers": true},
		provision.LandConfigured: {"held-config": true, "held-release": true},
		provision.LandRestored:   {"restore": true, "install": true},
	}
	phases := append(provision.LandingOrder(), "committed")
	moves, reader := mpPolicy()
	policy := hostbox.Policy{Moves: moves, Held: func(context.Context, string) (string, error) { return mpOp, nil }}
	grants := 0
	for _, phase := range phases {
		for _, action := range mpActions {
			c := mpClaim(hostclaim.KindLanding, phase)
			s := mpSelection(c, action)
			err := moves(t.Context(), c, s, mpIdentity(action))
			want := granted[phase][action]
			if (err == nil) != want {
				t.Errorf("%s/%s: err %v, want granted %v", phase, action, err, want)
				continue
			}
			if err != nil {
				var r *MovesPolicyRefusal
				if !errors.As(err, &r) || !errors.Is(err, ErrMovesRefused) || r.Action != action || r.Phase != phase || r.Kind != hostclaim.KindLanding || r.Reason == "" {
					t.Errorf("%s/%s: not the typed refusal: %#v", phase, action, err)
				}
			}
			if chk := policy.Check(t.Context(), c, s, mpIdentity(action)); (chk == nil) != want {
				t.Errorf("%s/%s through Policy.Check: %v, want granted %v", phase, action, chk, want)
			}
			if want {
				grants++
			}
		}
	}
	if grants != 5 {
		t.Fatalf("%d cells granted, want 5", grants)
	}
	// The record is read for the held config and release only: twice per
	// pass over the table (the direct call and Policy.Check), at configured.
	if reader.reads != 4 || !reflect.DeepEqual(reader.args, []string{"bab", "titogo", mpHost}) {
		t.Fatalf("record reads: %d %v", reader.reads, reader.args)
	}
}

// The claim's role and the selection's shape: a non-move op, the other move
// kinds, a mismatched op, box or region, the source after the flip, a lost
// box, a stale capture, a mismatched kind or phase and a wrong identity are
// all refused, and nothing but the exact landing cell passes.
func TestMovesClaimPolicyRefusesOtherRoles(t *testing.T) {
	base := func() (*hostclaim.Claim, hostbox.Selection) {
		c := mpClaim(hostclaim.KindLanding, provision.LandLocal)
		return c, mpSelection(c, "held-timers")
	}
	cases := map[string]func(c *hostclaim.Claim, s *hostbox.Selection, id *hostwrite.Identity){
		"serving op": func(c *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op = hostclaim.Op{Kind: hostclaim.KindServing, Exec: mpTarget}
			s.Kind, s.Op, s.Phase = c.Op.Kind, "", ""
		},
		"creating op": func(c *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Kind = hostclaim.KindCreating
			s.Kind = c.Op.Kind
		},
		"moving, the source executing": func(c *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Kind, c.Op.Phase, c.Op.Exec = hostclaim.KindMoving, hostclaim.PhaseSealed, mpSource
			s.Kind, s.Phase, s.Box, s.Region = c.Op.Kind, c.Op.Phase, mpSource, "ie"
		},
		"moving, the target asking": func(c *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Kind, c.Op.Phase = hostclaim.KindMoving, provision.LandLocal
			s.Kind = c.Op.Kind
		},
		"reverting": func(c *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Kind = hostclaim.KindReverting
			s.Kind = c.Op.Kind
		},
		"restoring": func(c *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Kind = hostclaim.KindRestoring
			s.Kind = c.Op.Kind
		},
		"another op selected": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) { s.Op = "mv_other" },
		"the claim under another op": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.ID = "mv_other"
		},
		"another host's claim": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) { c.Host = "other.example" },
		"the source box after the flip": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			s.Box, s.Region = mpSource, "ie"
		},
		"the source named executor": func(c *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Exec = mpSource
			s.Box, s.Region = mpSource, "ie"
		},
		"exec none": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) { c.Op.Exec = "" },
		"a third box executing": func(c *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Exec = "de-box"
			s.Box = "de-box"
		},
		"the target not the second participant": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Participants = []string{mpTarget, mpSource}
		},
		"the intent names another target": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Intent["target"] = "de-box"
		},
		"the intent names this box as source too": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Intent["source"] = mpTarget
		},
		"another region": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) { s.Region = "ie" },
		"no region":      func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) { s.Region = "" },
		"the box is lost": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) {
			c.Lost = []string{mpTarget}
		},
		"a stale capture": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) { s.Captured.Stamp = 6 },
		"an empty capture": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			s.Captured = hostguard.Captured{}
		},
		"another incarnation captured": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			s.Captured.Incarnation = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
		},
		"the claim moved on since the selection": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) {
			c.Op.Phase = provision.LandConfigured
		},
		"the selection's kind is not the claim's": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			s.Kind = hostclaim.KindServing
		},
		"no holder": func(c *hostclaim.Claim, _ *hostbox.Selection, _ *hostwrite.Identity) { c.Holder = nil },
		"no action": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) { s.Action = "" },
		"an ordinary action": func(_ *hostclaim.Claim, s *hostbox.Selection, _ *hostwrite.Identity) {
			s.Action = "timer-delivery"
		},
		"a config identity on the timers": func(_ *hostclaim.Claim, _ *hostbox.Selection, id *hostwrite.Identity) {
			id.Config = "sha256:abc"
		},
		"a release identity on the timers": func(_ *hostclaim.Claim, _ *hostbox.Selection, id *hostwrite.Identity) {
			id.Release = "v1"
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c, s := base()
			id := hostwrite.Identity{}
			mutate(c, &s, &id)
			moves, _ := mpPolicy()
			err := moves(t.Context(), c, s, id)
			if err == nil {
				t.Fatal("granted")
			}
			if !errors.Is(err, ErrMovesRefused) {
				t.Fatalf("not the typed refusal: %v", err)
			}
		})
	}
	t.Run("the base cell is granted", func(t *testing.T) {
		c, s := base()
		moves, _ := mpPolicy()
		if err := moves(t.Context(), c, s, hostwrite.Identity{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("held-config needs the pinned config identity and no release", func(t *testing.T) {
		c := mpClaim(hostclaim.KindLanding, provision.LandConfigured)
		s := mpSelection(c, "held-config")
		moves, _ := mpPolicy()
		pinned := mpIdentity("held-config").Config
		for _, id := range []hostwrite.Identity{{}, {Release: "v1.2.3"}, {Config: pinned, Release: "v1.2.3"}} {
			if err := moves(t.Context(), c, s, id); !errors.Is(err, ErrMovesRefused) {
				t.Fatalf("%+v: %v", id, err)
			}
		}
		if err := moves(t.Context(), c, s, hostwrite.Identity{Config: pinned}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("held-release needs the pinned release and no config", func(t *testing.T) {
		c := mpClaim(hostclaim.KindLanding, provision.LandConfigured)
		s := mpSelection(c, "held-release")
		moves, _ := mpPolicy()
		pinned := mpIdentity("held-config").Config
		for _, id := range []hostwrite.Identity{{}, {Config: pinned}, {Config: pinned, Release: "v1.2.3"}} {
			if err := moves(t.Context(), c, s, id); !errors.Is(err, ErrMovesRefused) {
				t.Fatalf("%+v: %v", id, err)
			}
		}
		if err := moves(t.Context(), c, s, hostwrite.Identity{Release: "v1.2.3"}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a nil claim or a dead context", func(t *testing.T) {
		c, s := base()
		moves, _ := mpPolicy()
		if err := moves(t.Context(), nil, s, hostwrite.Identity{}); !errors.Is(err, ErrMovesRefused) {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := moves(ctx, c, s, hostwrite.Identity{}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		//lint:ignore SA1012 the nil context is the case under test
		if err := moves(nil, c, s, hostwrite.Identity{}); !errors.Is(err, ErrMovesRefused) { //nolint:staticcheck
			t.Fatal(err)
		}
	})
	t.Run("the refusal says what and why", func(t *testing.T) {
		c, s := base()
		s.Region = "ie"
		moves, _ := mpPolicy()
		err := moves(t.Context(), c, s, hostwrite.Identity{})
		var r *MovesPolicyRefusal
		if !errors.As(err, &r) || r.Host != mpHost || r.Op != mpOp || r.Action != "held-timers" || r.Box != mpTarget || r.Kind != hostclaim.KindLanding || r.Phase != provision.LandLocal || r.Reason == "" || err.Error() == "" {
			t.Fatalf("%#v", err)
		}
	})
}

// The held config and release are the move's pinned inputs (spec §9.1,
// §9.2): at configured the policy reads the record and grants a held-release
// identity equal to Inputs.Release and a held-config identity equal to the
// pinned etags' canonical form, and nothing else. Missing pins, a record
// that is not this landing, a read error or no reader refuse. The record is
// not read for any other action.
func TestMovesClaimPolicyBindsHeldInputsToThePins(t *testing.T) {
	at := func(action string) (*hostclaim.Claim, hostbox.Selection) {
		c := mpClaim(hostclaim.KindLanding, provision.LandConfigured)
		return c, mpSelection(c, action)
	}
	refused := func(t *testing.T, err error, reason string) {
		t.Helper()
		var r *MovesPolicyRefusal
		if err == nil || !errors.As(err, &r) || !errors.Is(err, ErrMovesRefused) {
			t.Fatalf("not the typed refusal: %v", err)
		}
		if reason != "" && r.Reason != reason {
			t.Fatalf("reason %q, want %q", r.Reason, reason)
		}
	}
	t.Run("the pinned identities are granted", func(t *testing.T) {
		moves, reader := mpPolicy()
		c, s := at("held-release")
		if err := moves(t.Context(), c, s, hostwrite.Identity{Release: "v1.2.3"}); err != nil {
			t.Fatal(err)
		}
		c, s = at("held-config")
		if err := moves(t.Context(), c, s, HeldConfigIdentity(map[string]string{"default": "e-default", "environment": "e-env"}, "e-overlay")); err != nil {
			t.Fatal(err)
		}
		if reader.reads != 2 {
			t.Fatalf("%d reads", reader.reads)
		}
	})
	t.Run("a mismatched release", func(t *testing.T) {
		moves, _ := mpPolicy()
		c, s := at("held-release")
		for _, v := range []string{"v1.2.4", "v1.2.3 ", "V1.2.3", "sha256:v1.2.3"} {
			refused(t, moves(t.Context(), c, s, hostwrite.Identity{Release: v}), "the release is not the pinned one")
		}
	})
	t.Run("a mismatched config", func(t *testing.T) {
		moves, _ := mpPolicy()
		c, s := at("held-config")
		for _, id := range []hostwrite.Identity{
			HeldConfigIdentity(map[string]string{"default": "e-other", "environment": "e-env"}, "e-overlay"),
			HeldConfigIdentity(map[string]string{"default": "e-default"}, "e-overlay"),
			HeldConfigIdentity(map[string]string{"default": "e-default", "environment": "e-env", "extra": "e"}, "e-overlay"),
			HeldConfigIdentity(map[string]string{"default": "e-default", "environment": "e-env"}, "e-other"),
			HeldConfigIdentity(map[string]string{"default": "e-default", "environment": "e-env"}, ""),
			{Config: "sha256:abc;default=true;environment=true;instance=true"},
			{Config: "etags:"},
		} {
			refused(t, moves(t.Context(), c, s, id), "the config is not the pinned one")
		}
	})
	t.Run("missing pins", func(t *testing.T) {
		for name, mutate := range map[string]func(*provision.Record){
			"no inputs":         func(r *provision.Record) { r.Move.Inputs = nil },
			"no release pinned": func(r *provision.Record) { r.Move.Inputs.Release = "" },
		} {
			t.Run(name, func(t *testing.T) {
				rec := mpRecord()
				mutate(rec)
				moves := MovesClaimPolicy((&mpReader{rec: rec}).read)
				c, s := at("held-release")
				errRelease := moves(t.Context(), c, s, hostwrite.Identity{Release: "v1.2.3"})
				c, s = at("held-config")
				errConfig := moves(t.Context(), c, s, mpIdentity("held-config"))
				switch name {
				case "no release pinned":
					refused(t, errRelease, "no pinned release")
					if errConfig != nil {
						t.Fatalf("the config pins are intact: %v", errConfig)
					}
				default:
					refused(t, errRelease, "no pinned inputs")
					refused(t, errConfig, "no pinned inputs")
				}
			})
		}
	})
	// An app without a default bundle or an overlay pins empty etags at
	// readiness (movesheldenv.go): that is a configuration, with its own
	// identity, granted when the render names the same empty set. Missing
	// Move.Inputs is still refused.
	t.Run("an explicitly pinned empty configuration is granted", func(t *testing.T) {
		for name, pins := range map[string]*provision.MoveInputs{
			"nil etags":       {Release: "v1.2.3"},
			"empty map":       {BundleETags: map[string]string{}, Release: "v1.2.3"},
			"all-empty etags": {BundleETags: map[string]string{"default": "", "environment": ""}, OverlayETag: "", Release: "v1.2.3"},
		} {
			t.Run(name, func(t *testing.T) {
				rec := mpRecord()
				rec.Move.Inputs = pins
				moves := MovesClaimPolicy((&mpReader{rec: rec}).read)
				c, s := at("held-config")
				empty := HeldConfigIdentity(nil, "")
				if empty.Config == "" {
					t.Fatal("the empty configuration has no identity")
				}
				if err := moves(t.Context(), c, s, empty); err != nil {
					t.Fatal(err)
				}
				if err := moves(t.Context(), c, s, HeldConfigIdentity(map[string]string{"default": "", "environment": ""}, "")); err != nil {
					t.Fatalf("all-empty etags are the empty configuration: %v", err)
				}
				refused(t, moves(t.Context(), c, s, HeldConfigIdentity(map[string]string{"default": "e-default"}, "")), "the config is not the pinned one")
				refused(t, moves(t.Context(), c, s, HeldConfigIdentity(nil, "e-overlay")), "the config is not the pinned one")
				refused(t, moves(t.Context(), c, s, hostwrite.Identity{}), "the identity does not fit the action")
				c, s = at("held-release")
				if err := moves(t.Context(), c, s, hostwrite.Identity{Release: "v1.2.3"}); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
	// The encoding is structural: a value that contains the delimiters of
	// a flat encoding cannot collide with another set of etags.
	t.Run("delimiters in an etag do not collide", func(t *testing.T) {
		collisions := [][2]struct {
			etags   map[string]string
			overlay string
		}{
			{{map[string]string{"default": "a;environment=b"}, ""}, {map[string]string{"default": "a", "environment": "b"}, ""}},
			{{map[string]string{"default": "a"}, "x;environment=b"}, {map[string]string{"default": "a", "environment": "b"}, "x"}},
			{{map[string]string{"default": "a;overlay=o"}, ""}, {map[string]string{"default": "a"}, "o"}},
			{{map[string]string{"default=x": "a"}, ""}, {map[string]string{"default": "x=a"}, ""}},
			{{map[string]string{"default": `a","environment":"b`}, ""}, {map[string]string{"default": "a", "environment": "b"}, ""}},
		}
		for i, pair := range collisions {
			a := HeldConfigIdentity(pair[0].etags, pair[0].overlay)
			b := HeldConfigIdentity(pair[1].etags, pair[1].overlay)
			if a == b {
				t.Fatalf("pair %d collides: %q", i, a.Config)
			}
			rec := mpRecord()
			rec.Move.Inputs.BundleETags, rec.Move.Inputs.OverlayETag = pair[1].etags, pair[1].overlay
			moves := MovesClaimPolicy((&mpReader{rec: rec}).read)
			c, s := at("held-config")
			refused(t, moves(t.Context(), c, s, a), "the config is not the pinned one")
			if err := moves(t.Context(), c, s, b); err != nil {
				t.Fatalf("pair %d: the pinned set refused: %v", i, err)
			}
		}
	})
	t.Run("a record read error", func(t *testing.T) {
		cause := errors.New("the store is down")
		moves := MovesClaimPolicy((&mpReader{err: cause}).read)
		for _, action := range []string{"held-release", "held-config"} {
			c, s := at(action)
			err := moves(t.Context(), c, s, mpIdentity(action))
			refused(t, err, "")
			if !errors.Is(err, cause) {
				t.Fatalf("the cause is not carried: %v", err)
			}
		}
	})
	t.Run("a record that is not this landing", func(t *testing.T) {
		for name, mutate := range map[string]func(*provision.Record) *provision.Record{
			"absent":              func(*provision.Record) *provision.Record { return nil },
			"no move":             func(r *provision.Record) *provision.Record { r.Move = nil; return r },
			"another move":        func(r *provision.Record) *provision.Record { r.Move.ID = "mv_other"; return r },
			"another incarnation": func(r *provision.Record) *provision.Record { r.Move.Incarnation = "0"; return r },
			"not landing":         func(r *provision.Record) *provision.Record { r.Move.State = provision.MoveRollingBack; return r },
			"another host":        func(r *provision.Record) *provision.Record { r.Host = "other.example"; return r },
		} {
			t.Run(name, func(t *testing.T) {
				moves := MovesClaimPolicy((&mpReader{rec: mutate(mpRecord())}).read)
				for _, action := range []string{"held-release", "held-config"} {
					c, s := at(action)
					refused(t, moves(t.Context(), c, s, mpIdentity(action)), "the record is not this landing")
				}
			})
		}
	})
	t.Run("a holder without account or app", func(t *testing.T) {
		moves, reader := mpPolicy()
		for _, action := range []string{"held-release", "held-config"} {
			c, s := at(action)
			c.Holder.App = ""
			refused(t, moves(t.Context(), c, s, mpIdentity(action)), "the holder names no account or app")
			c, s = at(action)
			c.Holder.Account = ""
			refused(t, moves(t.Context(), c, s, mpIdentity(action)), "the holder names no account or app")
		}
		if reader.reads != 0 {
			t.Fatalf("%d reads", reader.reads)
		}
	})
	t.Run("no reader", func(t *testing.T) {
		moves := MovesClaimPolicy(nil)
		for _, action := range []string{"held-release", "held-config"} {
			c, s := at(action)
			refused(t, moves(t.Context(), c, s, mpIdentity(action)), "no record reader")
		}
		// The other grants need no record.
		c := mpClaim(hostclaim.KindLanding, provision.LandLocal)
		if err := moves(t.Context(), c, mpSelection(c, "held-timers"), hostwrite.Identity{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the record is read for the held config and release only", func(t *testing.T) {
		moves, reader := mpPolicy()
		for phase, action := range map[string]string{provision.LandLocal: "held-timers", provision.LandRestored: "restore", provision.LandChecking: "spawn"} {
			c := mpClaim(hostclaim.KindLanding, phase)
			moves(t.Context(), c, mpSelection(c, action), hostwrite.Identity{})
		}
		if reader.reads != 0 {
			t.Fatalf("%d reads", reader.reads)
		}
	})
	t.Run("the canonical config identity", func(t *testing.T) {
		a := HeldConfigIdentity(map[string]string{"environment": "e-env", "default": "e-default", "instance": ""}, "e-overlay")
		b := HeldConfigIdentity(map[string]string{"default": "e-default", "environment": "e-env"}, "e-overlay")
		if a != b || a.Release != "" || a.Config == "" {
			t.Fatalf("%+v vs %+v", a, b)
		}
		// The empty configuration has one identity, whichever way it is spelt.
		e1, e2, e3 := HeldConfigIdentity(nil, ""), HeldConfigIdentity(map[string]string{}, ""), HeldConfigIdentity(map[string]string{"default": ""}, "")
		if e1.Config == "" || e1 != e2 || e2 != e3 || e1 == b {
			t.Fatalf("%+v %+v %+v", e1, e2, e3)
		}
		if HeldConfigIdentity(nil, "o") == e1 || HeldConfigIdentity(map[string]string{"default": "d"}, "") == e1 {
			t.Fatal("an overlay or an etag alone is the empty configuration")
		}
	})
}

// The held-timers import with CARLOS_HOST_CLAIM off is the registry's own
// ReplaceTimers: the rows land exactly as before, bookkeeping included,
// another host's rows untouched. With the flag on, the write runs inside the
// selected Work, or not at all.
func TestHeldTimersReplacerPassesThroughWithTheFlagOff(t *testing.T) {
	open := func(t *testing.T) *registry.Registry {
		t.Helper()
		reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reg.Close() })
		for _, tm := range []registry.Timer{
			{Host: mpHost, Name: "old", Kind: "schedule", Spec: "@every 1m", Path: "/t", NextAt: 100, CreatedAt: 1},
			{Host: "other.example", Name: "other", Kind: "schedule", Spec: "@every 1m", Path: "/t", NextAt: 100, CreatedAt: 1},
		} {
			if err := reg.UpsertTimer(tm); err != nil {
				t.Fatal(err)
			}
		}
		return reg
	}
	rows := []registry.Timer{
		{Host: mpHost, Name: "nightly", Kind: "schedule", Spec: "0 3 * * *", Path: "/n", NextAt: 5000, LastAt: 4000, LastStatus: "ok", LastMs: 12, Attempts: 2, CreatedAt: 10, DueAt: 4900, Registration: "reg-nightly"},
		{Host: mpHost, Name: "once-1", Kind: "once", Spec: "2026-10-06T00:00:00Z", Path: "/o", NextAt: 6000, CreatedAt: 11, DueAt: 6000, Registration: "reg-once"},
	}
	unchanged := func(t *testing.T, reg *registry.Registry) {
		t.Helper()
		got, _ := reg.TimersFor(mpHost)
		if len(got) != 1 || got[0].Name != "old" {
			t.Fatalf("the rows changed: %+v", got)
		}
	}
	t.Run("flag off: the registry's replacement, exactly", func(t *testing.T) {
		reg, want := open(t), open(t)
		if err := heldTimersReplacer(hostwrite.Config{}, reg)(t.Context(), mpHost, rows); err != nil {
			t.Fatal(err)
		}
		if err := want.ReplaceTimers(mpHost, rows); err != nil {
			t.Fatal(err)
		}
		got, _ := reg.TimersFor(mpHost)
		ref, _ := want.TimersFor(mpHost)
		if len(got) != 2 || !reflect.DeepEqual(got, ref) {
			t.Fatalf("through the replacer:\n%+v\nthrough the registry:\n%+v", got, ref)
		}
		if other, _ := reg.TimersFor("other.example"); len(other) != 1 {
			t.Fatalf("another host's rows: %+v", other)
		}
	})
	t.Run("flag off: a row for another host writes nothing", func(t *testing.T) {
		reg := open(t)
		bad := append([]registry.Timer{{Host: "other.example", Name: "x", Kind: "schedule", Spec: "@every 1m", Path: "/t", NextAt: 1, CreatedAt: 1}}, rows...)
		if err := heldTimersReplacer(hostwrite.Config{}, reg)(t.Context(), mpHost, bad); err == nil {
			t.Fatal("accepted")
		}
		unchanged(t, reg)
	})
	t.Run("flag on, no selector: refused, nothing written", func(t *testing.T) {
		reg := open(t)
		if err := heldTimersReplacer(hostwrite.Config{Enabled: true}, reg)(t.Context(), mpHost, rows); !errors.Is(err, hostwrite.ErrUnavailable) {
			t.Fatal(err)
		}
		unchanged(t, reg)
	})
	t.Run("flag on: the write runs inside the selected held-timers Work", func(t *testing.T) {
		reg := open(t)
		sel := &mpSelector{}
		if err := heldTimersReplacer(hostwrite.Config{Enabled: true, Selector: sel}, reg)(t.Context(), mpHost, rows); err != nil {
			t.Fatal(err)
		}
		if sel.host != mpHost || sel.action != "held-timers" || sel.with != 1 || sel.identity != (hostwrite.Identity{}) {
			t.Fatalf("selection: %+v", sel)
		}
		if got, _ := reg.TimersFor(mpHost); len(got) != 2 {
			t.Fatalf("rows: %+v", got)
		}
	})
	t.Run("flag on: a refused selection writes nothing", func(t *testing.T) {
		reg := open(t)
		sel := &mpSelector{deny: errors.New("refused")}
		if err := heldTimersReplacer(hostwrite.Config{Enabled: true, Selector: sel}, reg)(t.Context(), mpHost, rows); err == nil || !errors.Is(err, sel.deny) {
			t.Fatal(err)
		}
		unchanged(t, reg)
	})
	t.Run("no registry: refused", func(t *testing.T) {
		if err := heldTimersReplacer(hostwrite.Config{}, nil)(t.Context(), mpHost, rows); !errors.Is(err, hostwrite.ErrUnavailable) {
			t.Fatal(err)
		}
	})
}

// mpSelector records the selection the replacer asks for and runs, or
// refuses, the write.
type mpSelector struct {
	host, action string
	with         int
	identity     hostwrite.Identity
	deny         error
}

func (s *mpSelector) Select(_ context.Context, host, action string) (hostwrite.Work, error) {
	s.host, s.action = host, action
	return s, nil
}
func (s *mpSelector) With(_ context.Context, id hostwrite.Identity, fn func() error) error {
	s.with++
	s.identity = id
	if s.deny != nil {
		return s.deny
	}
	return fn()
}

// armPhase1 wires the landing's timers import through the replacer: with
// the flag off it is the registry's replacement, as before.
func TestArmPhase1WiresTheHeldTimersImport(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	var cfg moveCfg
	hib := activator.Config{Bucket: "data-uk", Region: "eu-west-2", Prefix: "instances"}
	armPhase1(&cfg, &movesWorker{mirrors: map[string]lease.MirrorStore{}}, hib, t.TempDir(), reg, nil, nil, hostwrite.Config{}, func(string) string { return "" })
	if cfg.ReplaceTimers == nil {
		t.Fatal("no timers import")
	}
	rows := []registry.Timer{{Host: mpHost, Name: "nightly", Kind: "schedule", Spec: "0 3 * * *", Path: "/n", NextAt: 5000, CreatedAt: 10, DueAt: 4900, Registration: "reg-nightly"}}
	if err := cfg.ReplaceTimers(t.Context(), mpHost, rows); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.TimersFor(mpHost); len(got) != 1 || got[0].Name != "nightly" || got[0].Registration != "reg-nightly" {
		t.Fatalf("rows: %+v", got)
	}
	// The flag on without a selector: the import refuses rather than
	// writing outside the claim.
	var on moveCfg
	armPhase1(&on, &movesWorker{mirrors: map[string]lease.MirrorStore{}}, hib, t.TempDir(), reg, nil, nil, hostwrite.Config{Enabled: true}, func(string) string { return "" })
	if err := on.ReplaceTimers(t.Context(), mpHost, nil); !errors.Is(err, hostwrite.ErrUnavailable) {
		t.Fatal(err)
	}
	if got, _ := reg.TimersFor(mpHost); len(got) != 1 {
		t.Fatalf("a refused import wrote: %+v", got)
	}
}
