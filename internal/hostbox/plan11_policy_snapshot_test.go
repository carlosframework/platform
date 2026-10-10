package hostbox

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
)

func TestPlan11PolicyRefusalsCannotMutateLaterChecks(t *testing.T) {
	c := plan11Relocating("probing")
	c.Op.Journal = map[string]string{"owner": "original"}
	refused := errors.New("later refusal")
	policy := Policy{Held: func(context.Context, string) (string, error) { return "", nil }, Relocation: func(context.Context, *hostclaim.Claim, Selection, hostwrite.Identity) error { return nil }}
	policy = policy.WithRefusals(
		func(_ context.Context, copy *hostclaim.Claim, _ Selection, _ hostwrite.Identity) error {
			copy.Op.Exec = "intruder"
			copy.Holder.Session = 99
			copy.Op.Intent["target_box"] = "intruder"
			copy.Op.Journal["owner"] = "changed"
			return nil
		},
		func(_ context.Context, copy *hostclaim.Claim, _ Selection, _ hostwrite.Identity) error {
			if copy.Op.Exec == "target" && copy.Holder.Session == 7 && copy.Op.Intent["target_box"] == "target" && copy.Op.Journal["owner"] == "original" {
				return refused
			}
			return nil
		},
	)
	s := Selection{Host: "x.example", Box: "target", Op: "r1", Action: "probe", Phase: "probing", Session: 7}
	if err := policy.Check(context.Background(), c, s, hostwrite.Identity{}); !errors.Is(err, refused) {
		t.Fatalf("earlier callback removed later refusal: %v", err)
	}
	if c.Op.Exec != "target" || c.Holder.Session != 7 || c.Op.Intent["target_box"] != "target" || c.Op.Journal["owner"] != "original" {
		t.Fatal("policy mutated authority")
	}
}

func TestPlan11RelocationPolicyCannotMutateAuthority(t *testing.T) {
	c := plan11Relocating("probing")
	policy := Policy{Held: func(context.Context, string) (string, error) { return "", nil }, Relocation: func(_ context.Context, copy *hostclaim.Claim, _ Selection, _ hostwrite.Identity) error {
		copy.Op.Exec = "intruder"
		return nil
	}}
	s := Selection{Host: "x.example", Box: "target", Op: "r1", Action: "probe", Phase: "probing", Session: 7}
	if err := policy.Check(context.Background(), c, s, hostwrite.Identity{}); err != nil {
		t.Fatal(err)
	}
	if c.Op.Exec != "target" {
		t.Fatal("relocation policy mutated checked authority")
	}
}
