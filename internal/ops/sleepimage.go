package ops

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Wire codes only. An unknown image comparison is distinct from an
// unverified restore. Never include a path or page contents in the record.
const (
	imageMatches    = "matches"
	imageDiffers    = "differs"
	imageHome       = "home"
	imagePlacement  = "placement"
	imageClass      = "class"
	imageAwake      = "awake"
	imageLease      = "lease"
	imageChanged    = "changed"
	imageUnreadable = "unreadable"
	imageInvalid    = "invalid"
	imageRecent     = "recent"
	imageLimit      = "limit"
)

type imageResult struct {
	state         string
	last          time.Time
	device, inode uint64
	generation    string
	unchanged     func() bool
}

type imageRoute struct {
	provisioned, excluded bool
	incarnation, move     uint64
	class, region         string
}

func localImageRoute(r registry.Route) imageRoute {
	return imageRoute{provisioned: r.Provisioned, incarnation: r.Incarnation, move: r.ServingSeq, class: r.Replication, region: r.Region,
		excluded: (r.Kind != "" && r.Kind != "instance") || r.Backing != "" || r.Pool != "" || r.Assigned != "" || r.Moved || r.Replica || r.HoldOp != "" || r.ImportGate != "" ||
			r.ClaimOwnership != (registry.ClaimOwnership{}) || r.DemoID != "" || r.Addr != "" || r.Addrs != "" || r.Tunnel != ""}
}

// A lock absent at the canonical location only establishes that there
// is no replicator. The route and both provision reads must independently
// identify a fixed, single local write home. Never infer it on group boxes.
func (d Drill) imageExclusion(rt HibernatingRoute, id drillIdentity) string {
	if rt.Sidecar || rt.HA || !rt.Hibernate || rt.image.excluded || d.fixedDir == "" {
		return imagePlacement
	}
	if !registry.ValidReplication(rt.image.class) || rt.image.class == registry.ReplicationDaily {
		return imageClass
	}
	if os.Geteuid() == 0 || !rt.image.provisioned || rt.image.region != d.Region || !id.fixed || !provision.ValidHostShape(rt.Host) ||
		!filepath.IsAbs(d.fixedDir) || (rt.DBPath != provision.NestedDBPath(d.fixedDir, rt.Host) && rt.DBPath != provision.DefaultDBPath(d.fixedDir, rt.Host)) ||
		LayoutJournalPresent(d.fixedDir)(rt.Host) {
		return imageHome
	}
	return ""
}

// inspect runs before the existing sweep, after integrity. This single
// lease read also feeds the usual counter check when the instance is awake.
type imageCheck struct {
	result            imageResult
	checked, heldHere bool
}

func (d Drill) inspectImage(ctx context.Context, rt HibernatingRoute, prefix, path string, start time.Time) imageCheck {
	held, owner, expiry, err := lockState(ctx, d.Cfg.Bucket, prefix, d.Cfg.Region)
	c := imageCheck{checked: true, result: imageResult{state: imageLease}}
	if err != nil {
		return c
	}
	if held {
		o, ok := hafresh.ParseOwner(owner)
		c.heldHere = ok && o.Ref == d.SelfRef
		c.result.state = imageAwake
		return c
	}
	if owner != "" || !expiry.IsZero() {
		return c
	}
	if LayoutJournalPresent(d.fixedDir)(rt.Host) {
		c.result.state = imageHome
		return c
	}
	imageCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	c.result = compareSleeping(imageCtx, rt.DBPath, path, start)
	if imageCtx.Err() != nil {
		c.result = imageResult{state: imageLimit}
	}
	return c
}

// Keep evidence only across stable differences for the same database
// and frozen restore. The token binds metadata, never customer data.
// A fresh write cannot keep postponing the decision across nights.
func (d Drill) imageVerdict(v *dbverify.Verdict, id drillIdentity, result imageResult) string {
	if result.unchanged != nil && !result.unchanged() {
		return imageChanged
	}
	if result.state != imageDiffers {
		return result.state
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q %q %q %d %d %q %q", d.SelfRef, d.Cfg.Bucket, d.Cfg.Region, result.device, result.inode, id.lastMove, result.generation))))
	v.ImageMismatch = key
	v.MismatchSince = v.BracketOpenedAt
	if d.Prior != nil {
		prev := d.Prior.Hosts[v.Identity.Host]
		if (prev.ImageCheck == imageRecent || prev.ImageCheck == imageDiffers) && prev.ImageMismatch == key && prev.Identity == v.Identity && prev.Prefix == v.Prefix &&
			prev.TXID == v.TXID && v.TXID != 0 && prev.WrittenAt.Equal(v.WrittenAt) && prev.RestoredBytes == v.RestoredBytes &&
			!prev.MismatchSince.IsZero() && !prev.MismatchSince.After(prev.BracketOpenedAt) && prev.BracketOpenedAt.Before(v.BracketOpenedAt) {
			v.MismatchSince = prev.MismatchSince
		}
	}
	// Do not count a same-night retry as another observation.
	repeated := v.BracketOpenedAt.UTC().Truncate(24*time.Hour).After(v.MismatchSince.UTC().Truncate(24*time.Hour)) && v.BracketOpenedAt.Sub(v.MismatchSince) >= 12*time.Hour
	if v.BracketOpenedAt.Sub(result.last) > staleGrace || repeated {
		return imageDiffers
	}
	return imageRecent
}

// The wire record carries a bounded reason code. Only known codes
// from this run contribute a journal line and summary count.
func imageSkipReason(code string) string {
	switch code {
	case imageHome:
		return "local home not established"
	case imagePlacement:
		return "shared or movable instance"
	case imageClass:
		return "replication schedule unknown"
	case imageAwake:
		return "instance awake or lease held"
	case imageLease:
		return "lease state unclear"
	case imageChanged:
		return "database changed during the check"
	case imageUnreadable:
		return "database or sidecar unreadable"
	case imageInvalid:
		return "no consistent committed image"
	case imageRecent:
		return "recent local write"
	case imageLimit:
		return "comparison limit reached"
	}
	return ""
}
