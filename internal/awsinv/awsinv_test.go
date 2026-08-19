package awsinv

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	rgtypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
	"github.com/carlosframework/platform/internal/infraview"
)

type fakeTagging struct {
	out *resourcegroupstaggingapi.GetResourcesOutput
	err error
}

func (f *fakeTagging) GetResources(context.Context, *resourcegroupstaggingapi.GetResourcesInput, ...func(*resourcegroupstaggingapi.Options)) (*resourcegroupstaggingapi.GetResourcesOutput, error) {
	return f.out, f.err
}

// A resource the typed mappings already produced must NOT appear twice
// because the catch-all also saw it; anything the catch-all alone knows
// about must appear as "other" rather than vanishing.
func TestCatchAllDedupesAgainstTypedResources(t *testing.T) {
	factory := func(region string) Clients {
		return Clients{
			EC2: &fakeEC2{instances: &ec2.DescribeInstancesOutput{
				Reservations: []ec2types.Reservation{{Instances: []ec2types.Instance{{
					InstanceId: aws.String("i-123"),
				}}}},
			}},
			Tagging: &fakeTagging{out: &resourcegroupstaggingapi.GetResourcesOutput{
				ResourceTagMappingList: []rgtypes.ResourceTagMapping{
					{ResourceARN: aws.String("arn:aws:ec2:eu-west-1:1234:instance/i-123")},
					{ResourceARN: aws.String("arn:aws:sqs:eu-west-1:1234:some-queue")},
				},
			}},
		}
	}
	p := newWithFactory(factory, "eu-west-1", []string{"eu-west-1"}, "1234")

	inv, err := p.Inventory(context.Background())
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	machines := inv.ByKind(infraview.KindMachine)
	if len(machines) != 1 {
		t.Fatalf("machines = %d, want 1 (the catch-all must not duplicate a typed resource)", len(machines))
	}
	others := inv.ByKind(infraview.KindOther)
	if len(others) != 1 || others[0].NativeType != "sqs" {
		t.Fatalf("others = %+v, want one sqs resource", others)
	}
	if inv.Provider != "aws" || inv.Account != "1234" || inv.TakenAt.IsZero() {
		t.Fatalf("header not stamped: %+v", inv)
	}
}

// Auth-shaped failure with nothing discovered is the one case that must
// reach the caller as an error — it is what latches the console's pass off
// so an ungranted deployment says "not granted" instead of erroring hourly.
func TestAuthShapedWithNoResourcesIsAnError(t *testing.T) {
	authErr := &fakeAPIErr{code: "AccessDenied"}
	factory := func(region string) Clients {
		return Clients{
			EC2:     &fakeEC2Failing{err: authErr},
			Tagging: &fakeTagging{err: authErr},
		}
	}
	p := newWithFactory(factory, "eu-west-1", []string{"eu-west-1"}, "")
	if _, err := p.Inventory(context.Background()); err == nil {
		t.Fatal("want an error when every read is denied and nothing was discovered")
	}
}

// The same denial, but something WAS discovered: the inventory is returned
// with the failures named in Partial, never thrown away.
func TestPartialSurvivesWhenSomethingWasDiscovered(t *testing.T) {
	factory := func(region string) Clients {
		return Clients{
			EC2: &fakeEC2{
				instances: &ec2.DescribeInstancesOutput{
					Reservations: []ec2types.Reservation{{Instances: []ec2types.Instance{{
						InstanceId: aws.String("i-123"),
					}}}},
				},
				errVols: errors.New("AccessDenied: not authorized"),
			},
			Tagging: &fakeTagging{err: errors.New("AccessDenied: not authorized")},
		}
	}
	p := newWithFactory(factory, "eu-west-1", []string{"eu-west-1"}, "")
	inv, err := p.Inventory(context.Background())
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	if len(inv.Partial) == 0 {
		t.Fatal("failures must be named in Partial")
	}
}
