package hostenv

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// NamedUnitsPrefix is where a box's named-units declaration lives in SSM
// Parameter Store: one String parameter per instance ID.
const NamedUnitsPrefix = "/carlos/host/named-units/"

// ErrNoParameter is a named-units parameter that does not exist.
var ErrNoParameter = errors.New("hostenv: parameter not found")

// NamedUnitsParameter is the parameter name for a box's instance ID. The ID
// must be a real EC2 instance ID, so no other path can be built from it.
func NamedUnitsParameter(iid string) (string, error) {
	if !bindingIID.MatchString(iid) {
		return "", fmt.Errorf("hostenv: %q is not an instance ID", iid)
	}
	return NamedUnitsPrefix + iid, nil
}

// NamedUnitsStore reads and writes a box's named-units parameter.
type NamedUnitsStore interface {
	// Get returns ErrNoParameter for ParameterNotFound, and an error for
	// a parameter whose Type is not String. The bytes are as stored.
	Get(ctx context.Context, iid string) (raw []byte, version int64, err error)
	// Put writes Type=String, Overwrite=true; returns the new version.
	Put(ctx context.Context, iid string, raw []byte) (version int64, err error)
}

// ssmNamedUnits holds method values, not the client, as ssmParams does.
// region is the AWS region the client resolved, which an operator's
// command prints beside the box's own.
type ssmNamedUnits struct {
	region string
	get    func(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
	put    func(context.Context, *ssm.PutParameterInput, ...func(*ssm.Options)) (*ssm.PutParameterOutput, error)
}

// Region is the AWS region the store reads and writes.
func (s *ssmNamedUnits) Region() string { return s.region }

func (s *ssmNamedUnits) Get(ctx context.Context, iid string) ([]byte, int64, error) {
	name, err := NamedUnitsParameter(iid)
	if err != nil {
		return nil, 0, err
	}
	out, err := s.get(ctx, &ssm.GetParameterInput{Name: aws.String(name), WithDecryption: aws.Bool(false)})
	var nf *ssmtypes.ParameterNotFound
	if errors.As(err, &nf) {
		return nil, 0, ErrNoParameter
	}
	if err != nil {
		return nil, 0, err
	}
	if out == nil || out.Parameter == nil {
		return nil, 0, fmt.Errorf("hostenv: %s: empty response", name)
	}
	if out.Parameter.Type != ssmtypes.ParameterTypeString {
		return nil, 0, fmt.Errorf("hostenv: %s is type %s, want String", name, out.Parameter.Type)
	}
	return []byte(aws.ToString(out.Parameter.Value)), out.Parameter.Version, nil
}

func (s *ssmNamedUnits) Put(ctx context.Context, iid string, raw []byte) (int64, error) {
	name, err := NamedUnitsParameter(iid)
	if err != nil {
		return 0, err
	}
	out, err := s.put(ctx, &ssm.PutParameterInput{
		Name:      aws.String(name),
		Value:     aws.String(string(raw)),
		Type:      ssmtypes.ParameterTypeString,
		Overwrite: aws.Bool(true),
	})
	if err != nil {
		return 0, err
	}
	return out.Version, nil
}
