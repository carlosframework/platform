package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

var ErrStatelessKind = errors.New("--stateless is available for binary and rootfs releases only")
var ErrStorageDeclarationConflict = errors.New("this version was already shipped with a different storage declaration. ship a new version")

// ValidateStateless accepts the additive declaration only on executable releases.
func ValidateStateless(m *Manifest) error {
	if m.Stateless && m.Kind != "binary" && m.Kind != KindRootfs {
		return ErrStatelessKind
	}
	return nil
}

// ErrJITKind refuses jit on a release that runs nothing: a static site.
//
// COPY: BJ-C3
var ErrJITKind = errors.New("jit belongs to binary and rootfs releases only")

// ValidateJIT accepts the additive jit declaration only on executable
// releases, as ValidateStateless does stateless.
func ValidateJIT(m *Manifest) error {
	if m.JIT && m.Kind != "binary" && m.Kind != KindRootfs {
		return ErrJITKind
	}
	return nil
}

func putImmutableManifest(ctx context.Context, s Store, acct string, m *Manifest, raw []byte) error {
	err := putImmutable(ctx, s, ManifestKey(acct, m.App, m.Version), raw)
	if err == nil {
		return nil
	}
	old, _, readErr := GetManifestRaw(ctx, s, acct, m.App, m.Version)
	if readErr == nil && old.Stateless != m.Stateless {
		return ErrStorageDeclarationConflict
	}
	return err
}

// CanonicalManifestDigest hashes the exact validated canonical manifest bytes.
func CanonicalManifestDigest(ctx context.Context, s Store, acct, app, version string) (string, error) {
	_, raw, err := GetManifestRaw(ctx, s, acct, app, version)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// CanonicalStateless verifies both retained bytes and their canonical artifact
// before returning the storage declaration. Missing evidence is an error.
func CanonicalStateless(ctx context.Context, s Store, acct, app string, id StagedIdentity) (bool, error) {
	stateless, _, err := CanonicalStatelessDigest(ctx, s, acct, app, id)
	return stateless, err
}

// CanonicalStatelessDigest returns the declaration and digest from one
// canonical manifest read. The digest identifies the manifest, not its artifact.
func CanonicalStatelessDigest(ctx context.Context, s Store, acct, app string, id StagedIdentity) (bool, string, error) {
	if err := VerifyStaged(id); err != nil {
		return false, "", err
	}
	m, raw, err := GetManifestRaw(ctx, s, acct, app, id.Version)
	if err != nil {
		return false, "", err
	}
	a, ok := m.BoxArtifact(adoptPlatform)
	if !ok || !strings.EqualFold(a.SHA256, id.Digest) {
		return false, "", ErrStagedDigestMismatch
	}
	sum := sha256.Sum256(raw)
	return m.Stateless, hex.EncodeToString(sum[:]), nil
}
