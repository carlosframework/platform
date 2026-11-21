package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// registryPasswordEnv holds the registry password; the user is always AWS,
// as ECR's get-login-password expects.
const registryPasswordEnv = "CARLOS_REGISTRY_PASSWORD"

var (
	// errBadPush is a push refused before it reaches the registry.
	errBadPush = errors.New("push refused")
	// errTagReused is a release tag that already names another image.
	errTagReused = errors.New("tag already holds another image")
	// errDigestMismatch is a registry holding other bytes than were pushed.
	errDigestMismatch = errors.New("the registry holds a different image")
)

var (
	tagPattern  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	repoPattern = regexp.MustCompile(`^([a-zA-Z0-9.-]+(?::[0-9]+)?)/([a-z0-9._/-]+)$`)
)

// pushOptions are the push command's flags and the registry password.
type pushOptions struct {
	Layout, Repo, Tag, Password string
}

// pushImage copies a layout into a repository under a release tag and
// returns the manifest digest, after reading back what the registry holds.
// The repository's tags are immutable, so a tag is written once: the same
// image under the same tag is a finished push, another image is refused.
func pushImage(ctx context.Context, o pushOptions) (string, error) {
	reg, err := pushRegistry(o)
	if err != nil {
		return "", err
	}
	manifest, digest, blobs, err := readLayoutForPush(o.Layout)
	if err != nil {
		return "", err
	}
	held, err := fetchManifest(ctx, reg, o.Tag)
	if err != nil {
		return "", err
	}
	if held != nil {
		if got := digestBytes(held); got != digest {
			return "", fmt.Errorf("%w: %s is %s, this image is %s", errTagReused, o.Tag, got, digest)
		}
	} else {
		for _, blob := range blobs {
			err := withRetry(ctx, func() error { return uploadBlob(ctx, reg, o.Layout, blob) })
			if err != nil {
				return "", fmt.Errorf("blob %s: %w", blob.Digest, err)
			}
		}
		if err := putManifest(ctx, reg, o.Tag, manifest); err != nil {
			return "", err
		}
	}
	if err := verifyPushed(ctx, reg, o.Tag, digest); err != nil {
		return "", err
	}
	return digest, nil
}

// verifyPushed reads the image back by digest and by tag. A first push and
// a repeat of a finished one both end here.
func verifyPushed(ctx context.Context, reg *registry, tag, digest string) error {
	for _, ref := range []string{digest, tag} {
		held, err := fetchManifest(ctx, reg, ref)
		if err != nil {
			return err
		}
		if held == nil || digestBytes(held) != digest {
			return fmt.Errorf("%w: %s after the push, want %s", errDigestMismatch, ref, digest)
		}
	}
	return nil
}

// pushRegistry validates the options before anything reaches the network.
func pushRegistry(o pushOptions) (*registry, error) {
	if o.Password == "" {
		return nil, fmt.Errorf("%w: %s is not set", errBadPush, registryPasswordEnv)
	}
	if !tagPattern.MatchString(o.Tag) {
		return nil, fmt.Errorf("%w: --tag must be a release tag", errBadPush)
	}
	m := repoPattern.FindStringSubmatch(o.Repo)
	if m == nil {
		return nil, fmt.Errorf("%w: --repo must be <registry>/<repo>", errBadPush)
	}
	auth := base64.StdEncoding.EncodeToString([]byte("AWS:" + o.Password))
	return &registry{base: registryBase(m[1]), repo: m[2], basic: "Basic " + auth}, nil
}

func digestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// readLayoutForPush reads the layout's one manifest and verifies every
// blob, so a damaged layout sends nothing.
func readLayoutForPush(layout string) (manifest []byte, digest string, blobs []ociDescriptor, err error) {
	data, err := os.ReadFile(filepath.Join(layout, "index.json"))
	if err != nil {
		return nil, "", nil, err
	}
	var index ociIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, "", nil, fmt.Errorf("index.json: %w", err)
	}
	if len(index.Manifests) != 1 {
		return nil, "", nil, fmt.Errorf("%w: the layout holds %d manifests", errBadPush, len(index.Manifests))
	}
	digest = index.Manifests[0].Digest
	store := blobStore{dir: filepath.Join(layout, "blobs", "sha256")}
	if err := store.verify(digest); err != nil {
		return nil, "", nil, err
	}
	if manifest, err = os.ReadFile(store.path(digest)); err != nil {
		return nil, "", nil, err
	}
	var m ociManifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, "", nil, fmt.Errorf("manifest: %w", err)
	}
	blobs = append([]ociDescriptor{m.Config}, m.Layers...)
	for _, blob := range blobs {
		if err := store.verify(blob.Digest); err != nil {
			return nil, "", nil, err
		}
	}
	return manifest, digest, blobs, nil
}

// send makes one registry call under the request deadline and hands the
// response to read, which is given no body to close.
func send(ctx context.Context, reg *registry, method, target, contentType string, body io.Reader, size int64, read func(*http.Response) error) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", strings.Join([]string{mediaTypeOCIManifest, mediaTypeDockerManifest}, ", "))
	if body != nil {
		req.ContentLength = size
	}
	resp, err := reg.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return read(resp)
}

// Every status this file accepts is the one the OCI Distribution
// Specification v1.1.0 (spec.md, "Endpoints" table, end-2 to end-7) gives
// for that step, and nothing wider:
//
//   - end-3, GET a manifest ("Pulling manifests"): 200, or 404 when absent;
//   - end-2, HEAD a blob ("Checking if content exists in the registry"):
//     200, or 404 when absent;
//   - end-4a, POST to open an upload ("Pushing a blob monolithically", "POST
//     then PUT"): 202 with a Location;
//   - end-5, PATCH the bytes ("Pushing a blob in chunks"): 202 with a
//     Location, and 201 as well, because Amazon ECR answers 201 there (see
//     uploadBlob);
//   - end-6, PUT to close the upload with the digest: 201;
//   - end-7, PUT a manifest ("Pushing Manifests"): 201.
//
// Any other answer is an error, so a registry that did something else is
// never taken for one that stored the image.

// fetchManifest returns the manifest a reference names, nil when absent.
// OCI distribution spec v1.1.0, end-3 ("Pulling manifests"): 200 or 404.
func fetchManifest(ctx context.Context, reg *registry, ref string) ([]byte, error) {
	var data []byte
	err := send(ctx, reg, http.MethodGet, reg.url("manifests/"+ref), "", nil, 0, func(resp *http.Response) error {
		switch resp.StatusCode {
		case http.StatusOK:
			var err error
			data, err = io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes))
			return err
		case http.StatusNotFound:
			return nil
		}
		return &statusError{Op: "read manifest " + ref, Code: resp.StatusCode}
	})
	return data, err
}

// expect turns any status but the ones wanted into an error.
func expect(op string, want ...int) func(*http.Response) error {
	return func(resp *http.Response) error {
		if !slices.Contains(want, resp.StatusCode) {
			return &statusError{Op: op, Code: resp.StatusCode}
		}
		return nil
	}
}

// uploadBlob sends one blob the registry does not hold yet: open a session,
// send the bytes in one PATCH, close it with the digest. The statuses are
// the OCI distribution spec v1.1.0's for each step (see above fetchManifest).
func uploadBlob(ctx context.Context, reg *registry, layout string, blob ociDescriptor) error {
	present := false
	// end-2, "Checking if content exists in the registry": 200 or 404.
	err := send(ctx, reg, http.MethodHead, reg.url("blobs/"+blob.Digest), "", nil, 0, func(resp *http.Response) error {
		switch resp.StatusCode {
		case http.StatusOK:
			present = true
			return nil
		case http.StatusNotFound:
			return nil
		}
		return &statusError{Op: "check blob", Code: resp.StatusCode}
	})
	if err != nil || present {
		return err
	}

	next := func(current string, resp *http.Response) (string, error) {
		base, err := url.Parse(current)
		if err != nil {
			return "", err
		}
		header := resp.Header.Get("Location")
		if header == "" {
			return "", fmt.Errorf("%w: an upload answer has no Location", errUnsafeLocation)
		}
		loc, err := base.Parse(header)
		if err != nil {
			return "", fmt.Errorf("%w: an upload Location does not parse", errUnsafeLocation)
		}
		return loc.String(), nil
	}
	// end-4a, "POST then PUT": opening a session MUST answer 202 Accepted
	// with a Location. 201 is only for a POST that carries the digest
	// (end-4b) or a mount (end-11), and this POST is neither.
	start := reg.url("blobs/uploads/")
	location := ""
	err = send(ctx, reg, http.MethodPost, start, "", nil, 0, func(resp *http.Response) error {
		if err := expect("start upload", http.StatusAccepted)(resp); err != nil {
			return err
		}
		var err error
		location, err = next(start, resp)
		return err
	})
	if err != nil {
		return err
	}

	f, err := os.Open(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(blob.Digest, "sha256:")))
	if err != nil {
		return err
	}
	defer f.Close()
	// end-5, "Pushing a blob in chunks": the spec says a PATCH MUST answer
	// 202 Accepted with a Location. Amazon ECR answers 201 Created, with a
	// Location and a Range (the media spike reproduced it with curl on
	// 2026-11-20), and a push that refused it could never reach ECR. Other
	// registry clients accept 201 here for the same reason. Either answer
	// leaves the session open, so both go on to the closing PUT.
	current := location
	err = send(ctx, reg, http.MethodPatch, current, "application/octet-stream", f, blob.Size, func(resp *http.Response) error {
		if err := expect("upload", http.StatusAccepted, http.StatusCreated)(resp); err != nil {
			return err
		}
		var err error
		location, err = next(current, resp)
		return err
	})
	if err != nil {
		return err
	}

	final, err := url.Parse(location)
	if err != nil {
		return err
	}
	q := final.Query()
	q.Set("digest", blob.Digest)
	final.RawQuery = q.Encode()
	// end-6, "POST then PUT": closing the session with the digest MUST
	// answer 201 Created.
	return send(ctx, reg, http.MethodPut, final.String(), "application/octet-stream", nil, 0, expect("finish upload", http.StatusCreated))
}

// putManifest writes the manifest under the tag. OCI distribution spec
// v1.1.0, end-7 ("Pushing Manifests"): 201 Created.
func putManifest(ctx context.Context, reg *registry, tag string, manifest []byte) error {
	return send(ctx, reg, http.MethodPut, reg.url("manifests/"+tag), mediaTypeOCIManifest, bytes.NewReader(manifest), int64(len(manifest)), expect("write manifest", http.StatusCreated))
}
