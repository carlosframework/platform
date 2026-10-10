package activator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/registry"
)

// ClaimLaunchSnapshot is read-only launch selection. The actual launch still
// opens and hashes the executable under the captured work immediately before exec.
type ClaimLaunchSnapshot struct {
	Identity                    hostwrite.Identity
	Executable, SHA256, Version string
	Args, Env                   []string
	Roles                       []string
	Limit                       cgroup.Limit
}

// claimLaunchRoute is the route shape the claim launch path serves.
func claimLaunchRoute(rt registry.Route) bool {
	return rt.Host != "" && rt.Socket != "" && filepath.IsAbs(rt.DBPath) && !rt.IsSidecar() && rt.Unit == "" && rt.Backing == "" && rt.Tunnel == ""
}

// EnsureClaimAdminToken is the claim path's half of what startChild and
// seedChild do before reading the env: a first wake has no
// CARLOS_ADMIN_TOKEN until something mints it, and the claim path never
// runs the legacy launch preparation. A token already present is left
// exactly as it is and authorize is not called, so a retry never rotates
// it. Only a missing token is minted, and only inside authorize, which must
// run the write under the claim's current serving authority and refuse
// otherwise. SnapshotClaimLaunch stays read-only.
func (b *ExecBackend) EnsureClaimAdminToken(ctx context.Context, rt registry.Route, authorize func(context.Context, func() error) error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !claimLaunchRoute(rt) {
		return hostwrite.ErrUnavailable
	}
	if err := b.claimLaunchShape(rt); err != nil {
		return err
	}
	vars, err := b.instanceEnv(rt)
	if err != nil {
		return err
	}
	if vars["CARLOS_ADMIN_TOKEN"] != "" {
		return nil
	}
	if authorize == nil {
		return hostwrite.ErrUnavailable
	}
	paths := b.pathsFor(rt)
	return authorize(ctx, func() error {
		if paths.layout == LayoutNested {
			return EnsureAdminTokenBeneath(paths.dataDir, rt.Host+".env")
		}
		return EnsureAdminToken(paths.envFile)
	})
}

func (b *ExecBackend) SnapshotClaimLaunch(ctx context.Context, rt registry.Route) (ClaimLaunchSnapshot, error) {
	var out ClaimLaunchSnapshot
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if !claimLaunchRoute(rt) {
		return out, hostwrite.ErrUnavailable
	}
	if err := b.claimLaunchShape(rt); err != nil {
		return out, err
	}
	vars, err := b.instanceEnv(rt)
	if err != nil {
		return out, err
	}
	if vars["CARLOS_ADMIN_TOKEN"] == "" {
		return out, hostwrite.ErrUnavailable
	}
	out.Executable = b.liveLink(rt.Host)
	f, err := os.Open(out.Executable)
	if err != nil {
		return out, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return out, hostwrite.ErrUnavailable
	}
	digest := sha256.New()
	_, err = io.Copy(digest, f)
	closeErr := f.Close()
	if err != nil {
		return out, err
	}
	if closeErr != nil {
		return out, closeErr
	}
	out.SHA256 = hex.EncodeToString(digest.Sum(nil))
	out.Version, err = b.LiveVersion(rt.Host)
	if err != nil || out.Version == "" {
		return out, hostwrite.ErrUnavailable
	}
	out.Roles, err = b.ClaimLaunchRoles(rt)
	if err != nil {
		return out, err
	}
	out.Args = []string{"--socket", rt.Socket, "--db", rt.DBPath}
	out.Env = childEnv(b.agentOwnedVars(rt, "", vars, false))
	raw, err := json.Marshal(out.Env)
	if err != nil {
		return out, err
	}
	config := sha256.Sum256(raw)
	out.Identity = hostwrite.Identity{Config: hex.EncodeToString(config[:]), Release: out.SHA256}
	out.Limit = b.tier(rt)
	return out, nil
}
