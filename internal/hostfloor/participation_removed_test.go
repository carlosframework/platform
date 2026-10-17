package hostfloor

import "context"

// CheckParticipation reads only directory entries. Floor-armed boxes require
// the controller directory; legacy region HA boxes may not have one yet.
func CheckParticipation(ctx context.Context, dataDir string, requireDirectory bool) error {
	return (Disk{}).CheckParticipation(ctx, dataDir, requireDirectory)
}
