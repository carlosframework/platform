package ops

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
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

// A clean final upload precedes lease release. Observe absence BEFORE
// resolving or listing the generation, so even a last-moment release
// cannot make the previous transaction look like the sleeping copy.
type imageCheck struct {
	result     imageResult
	checked    bool
	localOwner string
}

// Only LockState's explicit absence qualifies at either boundary.
func imageLeaseAbsent(held bool, owner string, expiry time.Time, err error) bool {
	return err == nil && !held && owner == "" && expiry.IsZero()
}

func (d Drill) beginImage(ctx context.Context, rt HibernatingRoute, id drillIdentity, prefix string) imageCheck {
	if why := d.imageExclusion(rt, id); why != "" {
		return imageCheck{result: imageResult{state: why}}
	}
	held, owner, expiry, err := lockState(ctx, d.Cfg.Bucket, prefix, d.Cfg.Region)
	c := imageCheck{checked: true, result: imageResult{state: imageLease}}
	if err != nil {
		return c
	}
	if held {
		if o, ok := hafresh.ParseOwner(owner); ok && o.Ref == d.SelfRef {
			c.localOwner = owner
		}
		c.result.state = imageAwake
		return c
	}
	if !imageLeaseAbsent(held, owner, expiry, err) {
		return c
	}
	// The opening record precedes this one slot read. A conflict or
	// uncertain observation cannot authorise an image comparison. Leave
	// the ordinary restore and both closing checks in place.
	slot, _, err := provision.ReadHostIncarnation(ctx, d.Store, rt.Host)
	if err != nil || id.instance == nil || id.instance.MoveSeq > math.MaxInt64 || id.instance.Incarnation > math.MaxInt64 ||
		provision.LifetimeOf(id.instance, id.record.ETag, slot) != provision.LifetimeValid {
		c.result.state = imageHome
		return c
	}
	c.result.state = ""
	return c
}

func (d Drill) inspectImage(ctx context.Context, rt HibernatingRoute, path string, start time.Time) imageResult {
	if LayoutJournalPresent(d.fixedDir)(rt.Host) {
		return imageResult{state: imageHome}
	}
	imageCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	result := compareSleeping(imageCtx, rt.DBPath, path, start)
	if imageCtx.Err() != nil {
		return imageResult{state: imageLimit}
	}
	return result
}

// Keep evidence only across stable differences for the same database
// and frozen restore. The token binds metadata, never customer data.
// A fresh write cannot keep postponing the decision across nights.
func (d Drill) imageVerdict(v *dbverify.Verdict, id drillIdentity, result imageResult) string {
	if result.unchanged != nil && !result.unchanged() {
		result.state = imageChanged
	}
	var since time.Time
	if id.instance != nil {
		since = provision.CopySince(*id.instance)
	}
	if !v.BracketOpenedAt.After(since) {
		return imageHome
	}
	// The first half binds the copy even if a timeout lost the local
	// observation. The second half also requires the same file.
	binding := fmt.Sprintf("%q %q %q %q %q %q %d %d %d %d", d.SelfRef, d.Cfg.Bucket, d.Cfg.Region, id.lastMove,
		result.generation, v.Prefix, v.TXID, v.WrittenAt.UnixNano(), v.RestoredBytes, since.UnixNano())
	target := sha256.Sum256([]byte(binding))
	prefix := fmt.Sprintf("%x", target[:16])
	var prev dbverify.Verdict
	if d.Prior != nil {
		prev = d.Prior.Hosts[v.Identity.Host]
	}
	valid := prev.Identity == v.Identity && v.TXID != 0 && strings.HasPrefix(prev.ImageMismatch, prefix) &&
		prev.MismatchSince.After(since) && prev.MismatchSince.Before(v.BracketOpenedAt)
	if result.state != imageDiffers {
		if valid && result.state != imageMatches {
			v.ImageMismatch, v.MismatchSince = prev.ImageMismatch, prev.MismatchSince
		}
		return result.state
	}
	if d.imageSlots != nil {
		if !d.imageSlots[v.Identity.Host] && len(d.imageSlots) >= dbverify.MaxImageEvidence {
			return imageLimit
		}
		d.imageSlots[v.Identity.Host] = true
	}
	file := sha256.Sum256([]byte(fmt.Sprintf("%d %d", result.device, result.inode)))
	v.ImageMismatch = prefix + fmt.Sprintf("%x", file[:16])
	v.MismatchSince = v.BracketOpenedAt
	if valid && prev.ImageMismatch == v.ImageMismatch {
		v.MismatchSince = prev.MismatchSince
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
