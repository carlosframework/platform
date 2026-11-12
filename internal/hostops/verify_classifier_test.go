package hostops

import (
	"context"
	"errors"
	"testing"
)

// TestClassifyVerifyRecords: each box's restore-drill record,
// control/verify/<ref>.json (member backups slice 2a), is a reviewed
// non-app family, put only. The single deployment-wide record it replaces,
// control/restore-verify.json, is no longer written and no longer admitted.
func TestClassifyVerifyRecords(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		target MutationTarget
	}{
		{"first put", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/verify/box-a.json", After: []byte(`{}`)}},
		{"replacing put", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/verify/box-b.json", ETag: "x", Before: []byte(`{}`), After: []byte(`{}`)}},
	} {
		got, err := ClassifyMutation(ctx, nil, nil, c.target)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Family != "non-app" || got.NonApp == "" || len(got.Scopes) != 0 || got.MailGate {
			t.Errorf("%s: classified %+v, want the non-app family with no scopes", c.name, got)
		}
	}
	for _, c := range []struct {
		name   string
		target MutationTarget
	}{
		{"a delete", MutationTarget{Surface: "bucket", Method: "Delete", Key: "control/verify/box-a.json"}},
		{"the retired record", MutationTarget{Surface: "bucket", Method: "Put", Key: "control/restore-verify.json", After: []byte(`{}`)}},
	} {
		if got, err := ClassifyMutation(ctx, nil, nil, c.target); !errors.Is(err, ErrUnclassified) {
			t.Errorf("%s: classified %+v, err %v; want ErrUnclassified", c.name, got, err)
		}
	}
}
