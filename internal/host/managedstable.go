package host

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/release"
)

var mbSHA256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// mbArtifactLimit is the update path's artifact bound; a test lowers it.
var mbArtifactLimit = systemArtifactLimit

// installManagedStable installs the stable channel's linux-arm64 router
// release at root+/opt/carlos/carlos, root 0755. The pointer must verify
// under pub, the deployment's root key (GetSystemPointer refuses a scoped
// grant), and the artifact is fetched through s into the root-only boot
// directory against the signed digest, then renamed into place and hashed
// again there. It reuses the verification primitives only: install-channel's
// group and floor checks assume a deployment-bucket identity a managed box
// does not have.
func installManagedStable(ctx context.Context, s release.Store, pub ed25519.PublicKey, root string) (version string, err error) {
	version, _, err = installManagedStableAs(ctx, s, pub, root, 0, 0)
	return version, err
}

// installManagedStableAs is installManagedStable with root's uid and gid
// given, and the signed digest returned for the check before first exec.
func installManagedStableAs(ctx context.Context, s release.Store, pub ed25519.PublicKey, root string, uid, gid int) (string, string, error) {
	p, _, err := release.GetSystemPointer(ctx, s, pub, release.SystemComponentRouter, "stable")
	if err != nil {
		return "", "", fmt.Errorf("managed boot: the stable channel does not verify: %w", err)
	}
	platform := managedboot.SeedArtifactPlatform
	art, ok := p.Current.Artifacts[platform]
	if !ok {
		return "", "", fmt.Errorf("managed boot: stable %s has no %s artifact", p.Current.Version, platform)
	}
	if art.Key != release.SystemArtifactKey(p.Current.Version, platform) || !mbSHA256RE.MatchString(art.SHA256) {
		return "", "", fmt.Errorf("managed boot: stable %s names an artifact outside its own release", p.Current.Version)
	}
	part := filepath.Join(root, mbStablePart)
	_ = os.Remove(part)
	if err = release.FetchToFile(ctx, s, art.Key, part, mbArtifactLimit, art.SHA256); err != nil {
		return "", "", fmt.Errorf("managed boot: stable %s: %w", p.Current.Version, err)
	}
	// The mode is part of what the complete marker vouches for: synced
	// after the chmod, before the rename (whose directories mbMove syncs).
	if err = os.Chmod(part, 0o755); err == nil {
		err = mbFsyncFile(part)
	}
	if err != nil {
		_ = os.Remove(part)
		return "", "", err
	}
	if err = mbEnsureDir(root, "/opt/carlos", 0o755, uid); err != nil {
		_ = os.Remove(part)
		return "", "", err
	}
	if err = mbMove(root, mbStablePart, mbStableBinary); err != nil {
		_ = os.Remove(part)
		return "", "", err
	}
	got, err := mbHashExec(filepath.Join(root, mbStableBinary), uid, gid)
	if err != nil || got != art.SHA256 {
		_ = os.Remove(filepath.Join(root, mbStableBinary))
		return "", "", errors.Join(fmt.Errorf("managed boot: stable %s changed after its fetch", p.Current.Version), err)
	}
	return p.Current.Version, art.SHA256, nil
}

// mbStoreReads notes the first read the store failed, so a caller can tell a
// store that did not answer from an answer it refused, and whether the
// install had got as far as the artifact.
type mbStoreReads struct {
	release.Store
	err      error
	artifact bool
}

func (r *mbStoreReads) note(err error) {
	if err != nil && r.err == nil {
		r.err = err
	}
}

func (r *mbStoreReads) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := r.Store.Get(ctx, key)
	r.note(err)
	return body, etag, err
}

// Open keeps the store's own streaming, and notes a body cut off part way.
func (r *mbStoreReads) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	r.artifact = true
	body, etag, err := release.OpenObject(ctx, r.Store, key)
	r.note(err)
	if err != nil {
		return nil, "", err
	}
	return &mbStoreBody{ReadCloser: body, reads: r}, etag, nil
}

type mbStoreBody struct {
	io.ReadCloser
	reads *mbStoreReads
}

func (b *mbStoreBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if !errors.Is(err, io.EOF) {
		b.reads.note(err)
	}
	return n, err
}
