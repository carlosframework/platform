package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/edge"
)

const (
	// deployNamedByContent is what deploy says when git has no commit to
	// name the build after.
	deployNamedByContent = "no git commit to name this build after, so it is named after its contents: %s"
	// deployGitRefused is the refusal when there is a repository and git
	// will not read it.
	deployGitRefused = "git could not say which commit this is (%s). fix that, or pass --version"
)

// errDeployBuildChanged is the refusal when a rebuild lands between naming a
// build after its contents and sending it.
var errDeployBuildChanged = errors.New("the build changed while it was being deployed, so nothing was shipped. run the deploy again")

// deployVersion is the version a deploy ships under: the one typed, else
// the working directory's short commit. It is "" when git has no commit to
// give, and prepareDeploy then names the build after its contents. typed
// says the --version flag was given, which is what the dirty-tree guard
// asks (deployPreflight).
func deployVersion(version string, typed bool) (string, error) {
	if version == "" {
		var err error
		if version, err = gitCommit(); version == "" {
			return "", err
		}
	}
	return version, deployPreflight(".", typed)
}

// gitCommit is the working directory's short commit. It is "" with no error
// when there is none: no git, no repository, or a branch nothing has been
// committed to. A repository git will not read (another user's, a broken
// worktree, a damaged branch) is an error, never "none": it may well hold
// the commit and the uncommitted changes deploy must not ship past.
func gitCommit() (string, error) {
	sha, err := gitAnswer("rev-parse", "--short", "HEAD")
	if err == nil || errors.Is(err, exec.ErrNotFound) {
		return sha, nil
	}
	// With HEAD not answering, git still names the branch it points to when
	// that branch is merely not there yet, and fails when it cannot be read.
	if _, err = gitAnswer("symbolic-ref", "HEAD"); err == nil ||
		(strings.HasPrefix(err.Error(), "not a git repository (or any") && !insideCheckout()) {
		return "", nil
	}
	return "", fmt.Errorf(deployGitRefused, err)
}

// insideCheckout reports whether the working directory or one above it has a
// .git with something in it. Git says the same of a checkout too damaged to
// recognise as of an ordinary folder; this is what tells them apart.
func insideCheckout() bool {
	dir, err := os.Getwd()
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir) // Getwd may give the path that led here
	}
	for ; err == nil; dir = filepath.Dir(dir) {
		at := filepath.Join(dir, ".git")
		if entries, err := os.ReadDir(at); len(entries) > 0 || errors.Is(err, os.ErrPermission) {
			return true
		}
		if info, err := os.Stat(at); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
	return true // where this is cannot be said, so neither can what it holds
}

// gitAnswer is one git command's output, or git's reason for refusing (its
// "fatal:" line, among any traces and warnings), in English whatever the
// machine's language.
func gitAnswer(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANGUAGE=")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		for line := range strings.Lines(stderr.String()) {
			if reason, ok := strings.CutPrefix(strings.TrimSpace(line), "fatal: "); ok {
				return "", errors.New(reason)
			}
		}
	}
	return strings.TrimSpace(string(out)), err
}

// deployBuild is everything one version can never change once it is shipped:
// the artifacts' bytes and the declarations that go into the release with
// them. Labels and notes are left out, because a release may be re-shipped
// with different ones.
type deployBuild struct {
	Kind         string                     `json:"kind"`
	Files        map[string]shippedArtifact `json:"files"` // by the name each ships under
	Capabilities *caps.Set                  `json:"capabilities,omitempty"`
	Assets       []string                   `json:"assets,omitempty"`
	ImageSizes   []int                      `json:"image_sizes,omitempty"`
	Swap         string                     `json:"swap,omitempty"`
	Mail         string                     `json:"mail,omitempty"`
}

// prepareDeploy checks what is about to ship and, when version is "", names
// it after its contents (amadan #1937), for a deploy from a folder git has
// no commit for: a first app, often made by an agent, often with no
// repository at all. The same build always gets the same name, so repeating
// a deploy is the no-op it is for a commit, and any change gets a new name.
//
// The ship reads the files again, so it checks them against what the name
// was made from (shipPart): the name never stands for other bytes.
func (s *apiSession) prepareDeploy(version string, build deployBuild, paths []string, target string) (string, error) {
	if err := deployArtifactPreflight(paths, build.Kind, target); err != nil || version != "" {
		return version, err
	}
	version, err := build.name(paths, target)
	if err != nil {
		return "", err
	}
	s.shipNamed = build.Files
	mutedf(stdout, deployNamedByContent+"\n", version)
	return version, nil
}

// name fills in b.Files from paths, named as runShipAPI names them, and
// returns the version they and b's declarations make. The build- prefix
// keeps it from being read as a commit.
func (b *deployBuild) name(paths []string, target string) (string, error) {
	b.Files = map[string]shippedArtifact{}
	for _, path := range paths {
		name := filepath.Base(path)
		switch {
		case b.Kind == "static":
			name = "site.tar.gz"
		case len(paths) == 1:
			name = target
		}
		artifact, err := digestArtifact(b.Kind, path)
		if err != nil {
			return "", err
		}
		b.Files[name] = artifact
	}
	// The order of the folders and of the image sizes declares nothing (the
	// console's shipAssetsMatch and shipImageSizesMatch).
	b.Assets = slices.Sorted(slices.Values(b.Assets))
	b.ImageSizes = slices.Sorted(slices.Values(b.ImageSizes))
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "build-" + hex.EncodeToString(sum[:6]), nil
}

// digestArtifact is the digest and size of what path ships as: a site's
// packed files (PackDir is deterministic), or a binary itself.
func digestArtifact(kind, path string) (shippedArtifact, error) {
	if kind == "static" {
		data, err := edge.PackDir(path)
		if err != nil {
			return shippedArtifact{}, err
		}
		sum := sha256.Sum256(data)
		return shippedArtifact{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return shippedArtifact{}, err
	}
	defer f.Close()
	sum := sha256.New()
	size, err := io.Copy(sum, f)
	return shippedArtifact{SHA256: hex.EncodeToString(sum.Sum(nil)), Size: size}, err
}

// shipPart writes one artifact of a ship. When the version was made from the
// build's bytes (prepareDeploy), it fails if these are not they, and the
// upload is cut short with no end to it: the console, of whatever age, has
// no release to store.
func (s *apiSession) shipPart(mw *multipart.Writer, name, path string) error {
	if s.shipNamed == nil {
		return writeFilePart(mw, name, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	part, err := mw.CreateFormFile(name, filepath.Base(path))
	if err != nil {
		return err
	}
	sum := sha256.New()
	size, err := io.Copy(io.MultiWriter(part, sum), f)
	if err != nil {
		return err
	}
	if s.shipNamed[name] != (shippedArtifact{SHA256: hex.EncodeToString(sum.Sum(nil)), Size: size}) {
		return errDeployBuildChanged
	}
	return nil
}
