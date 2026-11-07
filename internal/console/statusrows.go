package console

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/status"
)

// activeStatusRows keeps uncertain rows. A departed member is absent from
// capacity's edges-driven snapshot, so verify its retained identity directly
// with the same verifier and reference binding. Only platform rows belong here;
// fleet labels have their own namespace and cannot prove platform membership.
func (s *Server) activeStatusRows(ctx context.Context, boxes []status.Box) []status.Box {
	o := s.haCapacity.Load()
	if o == nil || o.config == nil {
		return boxes
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	kept := make([]status.Box, 0, len(boxes))
	for _, b := range boxes {
		if !o.retiredGroupStatus(ctx, b.Label) {
			kept = append(kept, b)
		}
	}
	return kept
}

func (o *haObserver) retiredGroupStatus(ctx context.Context, ref string) bool {
	if !edgesfile.IsGroupReference(ref) {
		return false
	}
	if _, fixed := o.config.FixedBoxes[ref]; fixed {
		return false
	}
	raw, err := boxid.Load(ctx, o.store, ref)
	if err != nil {
		return false
	}
	proven := false
	for _, region := range o.config.Regions {
		ev, code := o.enrollIdentity(raw, ref, region.AWSRegion)
		if code == "" && ref == haGroupReference(ev.Cloud.Account, ev.Cloud.InstanceID) {
			proven = true
			break
		}
	}
	if !proven {
		return false
	}
	_, _, err = o.store.Get(ctx, edgesfile.Key(ref))
	missing := errors.Is(err, os.ErrNotExist)
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NotFound", "404":
			missing = true
		}
	}
	return missing && ctx.Err() == nil
}
