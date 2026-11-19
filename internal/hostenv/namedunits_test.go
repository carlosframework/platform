package hostenv

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

func TestNamedUnitsGetMapsParameterNotFound(t *testing.T) {
	s := &ssmNamedUnits{get: func(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
		return nil, &types.ParameterNotFound{}
	}}
	_, _, err := s.Get(context.Background(), "i-0123456789abcdef0")
	if !errors.Is(err, ErrNoParameter) {
		t.Fatalf("err = %v, want ErrNoParameter", err)
	}
}

func TestNamedUnitsGetRefusesSecureString(t *testing.T) {
	s := &ssmNamedUnits{get: func(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
		return &ssm.GetParameterOutput{Parameter: &types.Parameter{Type: types.ParameterTypeSecureString, Value: aws.String("x")}}, nil
	}}
	_, _, err := s.Get(context.Background(), "i-0123456789abcdef0")
	if err == nil || errors.Is(err, ErrNoParameter) {
		t.Fatalf("err = %v, want a non-ErrNoParameter error", err)
	}
}

func TestNamedUnitsGetReturnsRawAndVersion(t *testing.T) {
	var in *ssm.GetParameterInput
	s := &ssmNamedUnits{get: func(_ context.Context, i *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
		in = i
		return &ssm.GetParameterOutput{Parameter: &types.Parameter{Type: types.ParameterTypeString, Value: aws.String(`{"a":1}`), Version: 7}}, nil
	}}
	raw, v, err := s.Get(context.Background(), "i-0123456789abcdef0")
	if err != nil || string(raw) != `{"a":1}` || v != 7 {
		t.Fatalf("got %q %d %v", raw, v, err)
	}
	if aws.ToString(in.Name) != NamedUnitsPrefix+"i-0123456789abcdef0" || aws.ToBool(in.WithDecryption) {
		t.Fatalf("bad input %+v", in)
	}
}

func TestNamedUnitsPutSendsStringOverwrite(t *testing.T) {
	var in *ssm.PutParameterInput
	s := &ssmNamedUnits{put: func(_ context.Context, i *ssm.PutParameterInput, _ ...func(*ssm.Options)) (*ssm.PutParameterOutput, error) {
		in = i
		return &ssm.PutParameterOutput{Version: 3}, nil
	}}
	v, err := s.Put(context.Background(), "i-0123456789abcdef0", []byte("raw"))
	if err != nil || v != 3 {
		t.Fatalf("v=%d err=%v", v, err)
	}
	if aws.ToString(in.Name) != "/carlos/host/named-units/i-0123456789abcdef0" ||
		in.Type != types.ParameterTypeString || !aws.ToBool(in.Overwrite) || aws.ToString(in.Value) != "raw" {
		t.Fatalf("bad input %+v", in)
	}
}

func TestNamedUnitsParameterRefusesBadInstanceID(t *testing.T) {
	for _, iid := range []string{"i-xyz", "../x", "", "i-0123456789abcdef0/x"} {
		if _, err := NamedUnitsParameter(iid); err == nil {
			t.Errorf("%q accepted", iid)
		}
	}
	if n, err := NamedUnitsParameter("i-0123abcd"); err != nil || n != NamedUnitsPrefix+"i-0123abcd" {
		t.Fatalf("%q %v", n, err)
	}
}
