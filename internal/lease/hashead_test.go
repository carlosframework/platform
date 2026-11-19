package lease_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/lease"
)

// HasHead is the moves' question (spec §6.3): does this location have
// head.json? One GET, over the production store (CARLOS_S3_ENDPOINT); an
// answer it cannot read is an error, never "no".
func TestHasHeadOneGetAndNeverAbsentOnAnError(t *testing.T) {
	ctx := t.Context()
	fx := newRVFixture(t)
	key := rvLoc + "/head.json"
	wantReqs := []string{"GET " + key}

	has, err := lease.HasHead(ctx, rvBucket, rvLoc, rvRegion)
	if err != nil || has {
		t.Fatalf("HasHead(absent) = %v, %v; want false, nil", has, err)
	}
	if got := fx.requests(); !reflect.DeepEqual(got, wantReqs) {
		t.Fatalf("absent: requests %v, want %v", got, wantReqs)
	}

	body, err := json.Marshal(sampleHead())
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Put(rvBucket, key, body)
	fx.mu.Lock()
	fx.reqs = nil
	fx.mu.Unlock()
	has, err = lease.HasHead(ctx, rvBucket, rvLoc, rvRegion)
	if err != nil || !has {
		t.Fatalf("HasHead(present) = %v, %v; want true, nil", has, err)
	}
	if got := fx.requests(); !reflect.DeepEqual(got, wantReqs) {
		t.Fatalf("present: requests %v, want %v", got, wantReqs)
	}

	// A head.json that does not decode is not absent.
	fx.m.Put(rvBucket, key, []byte(`{"v":1,`))
	if has, err := lease.HasHead(ctx, rvBucket, rvLoc, rvRegion); err == nil || has {
		t.Fatalf("HasHead(undecodable) = %v, %v; want an error", has, err)
	}

	// A failed read is not absent either.
	boom := errors.New("injected read failure")
	fx.m.FailOn = func(op, k string) error {
		if op == "get" && k == key {
			return boom
		}
		return nil
	}
	if has, err := lease.HasHead(ctx, rvBucket, rvLoc, rvRegion); err == nil || has {
		t.Fatalf("HasHead(read failure) = %v, %v; want an error", has, err)
	}
}

func TestErrGenerationsMoveText(t *testing.T) {
	const want = "moves of a storage-generations host are not supported yet (region HA storage generations, spec §6.3)"
	if got := lease.ErrGenerationsMove.Error(); got != want {
		t.Fatalf("ErrGenerationsMove = %q, want %q", got, want)
	}
}
