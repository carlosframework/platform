package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	mediaTypeOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mediaTypeOCIIndex       = "application/vnd.oci.image.index.v1+json"
	mediaTypeOCIConfig      = "application/vnd.oci.image.config.v1+json"
	mediaTypeOCILayer       = "application/vnd.oci.image.layer.v1.tar+gzip"
	mediaTypeDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	mediaTypeDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaTypeDockerLayer    = "application/vnd.docker.image.rootfs.diff.tar.gzip"

	// maxManifestBytes bounds a manifest, an index or an image config.
	maxManifestBytes = 4 << 20
	// requestTimeout bounds one registry or archive call, a whole layer's
	// transfer included.
	requestTimeout = 30 * time.Minute
	retryAttempts  = 5
	maxRedirects   = 10
)

var (
	// errBadHash is content whose sha256 is not the pinned one.
	errBadHash = errors.New("sha256 mismatch")
	// errBadBase is a base image this tool cannot use.
	errBadBase = errors.New("bad base image")
	// errUnsafeLocation is a registry sending credentials somewhere else.
	errUnsafeLocation = errors.New("the registry pointed outside itself")
)

type ociPlatform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant,omitempty"`
}

type ociDescriptor struct {
	MediaType string       `json:"mediaType"`
	Digest    string       `json:"digest"`
	Size      int64        `json:"size"`
	Platform  *ociPlatform `json:"platform,omitempty"`
}

type ociManifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Config        ociDescriptor   `json:"config"`
	Layers        []ociDescriptor `json:"layers"`
}

type ociIndex struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Manifests     []ociDescriptor `json:"manifests"`
}

type ociImageConfig struct {
	User       string              `json:"User,omitempty"`
	Env        []string            `json:"Env,omitempty"`
	Entrypoint []string            `json:"Entrypoint,omitempty"`
	Cmd        []string            `json:"Cmd,omitempty"`
	Volumes    map[string]struct{} `json:"Volumes,omitempty"`
	Labels     map[string]string   `json:"Labels,omitempty"`
}

type ociRootFS struct {
	Type    string   `json:"type"`
	DiffIDs []string `json:"diff_ids"`
}

type ociConfig struct {
	Created      string         `json:"created,omitempty"`
	Architecture string         `json:"architecture"`
	OS           string         `json:"os"`
	Config       ociImageConfig `json:"config"`
	RootFS       ociRootFS      `json:"rootfs"`
}

// imageRef is an image pinned by digest.
type imageRef struct{ Host, Repo, Digest string }

var imageRefPattern = regexp.MustCompile(`^([a-zA-Z0-9.-]+(?::[0-9]+)?)/([a-z0-9._/-]+)@(sha256:[0-9a-f]{64})$`)

// parseImageRef reads <registry>/<repo>@sha256:<digest>. A tag is refused:
// a build's inputs are pinned.
func parseImageRef(s string) (imageRef, error) {
	m := imageRefPattern.FindStringSubmatch(s)
	if m == nil {
		return imageRef{}, fmt.Errorf("%w: %q is not <registry>/<repo>@sha256:<digest>", errBadBase, s)
	}
	return imageRef{Host: m[1], Repo: m[2], Digest: m[3]}, nil
}

// isLoopback reports whether host (with or without a port) is this machine.
func isLoopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// registryBase is a registry's URL root. Only this machine is spoken to in
// the clear.
func registryBase(host string) string {
	switch {
	case host == "docker.io":
		return "https://registry-1.docker.io"
	case isLoopback(host):
		return "http://" + host
	}
	return "https://" + host
}

var httpClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	TLSHandshakeTimeout:   30 * time.Second,
	ResponseHeaderTimeout: 2 * time.Minute,
	IdleConnTimeout:       90 * time.Second,
}}

// statusError is an HTTP answer other than the one a call expected. It
// names the status alone: a registry's body is not repeated.
type statusError struct {
	Op   string
	Code int
}

func (e *statusError) Error() string { return fmt.Sprintf("%s: HTTP %d", e.Op, e.Code) }

// withRetry repeats f over passing failures, waiting longer each time.
func withRetry(ctx context.Context, f func() error) error {
	delay := time.Second
	for attempt := 1; ; attempt++ {
		err := f()
		if err == nil || attempt == retryAttempts || !retryable(err) {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		delay *= 2
	}
}

func retryable(err error) bool {
	for _, final := range []error{errBadHash, errBadRelease, errNoGPGV, errUnsafeLocation, context.Canceled} {
		if errors.Is(err, final) {
			return false
		}
	}
	var status *statusError
	if errors.As(err, &status) {
		return status.Code == http.StatusTooManyRequests || status.Code >= 500
	}
	return true
}

// timedBody cancels its request's deadline when the body is closed.
type timedBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b timedBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// httpGet fetches a public URL. The caller closes the body.
func httpGet(ctx context.Context, target string) (io.ReadCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		return nil, &statusError{Op: "GET " + target, Code: resp.StatusCode}
	}
	return timedBody{ReadCloser: resp.Body, cancel: cancel}, nil
}

// blobStore keeps content by sha256 under <cache>/blobs/sha256.
type blobStore struct{ dir string }

func openStore(cache string) (blobStore, error) {
	dir := filepath.Join(cache, "blobs", "sha256")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return blobStore{}, err
	}
	return blobStore{dir: dir}, nil
}

// path takes a bare sha256 or a sha256: digest.
func (s blobStore) path(digest string) string {
	return filepath.Join(s.dir, strings.TrimPrefix(digest, "sha256:"))
}

// verify hashes a stored blob.
func (s blobStore) verify(digest string) error {
	f, err := os.Open(s.path(digest))
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got, want := hex.EncodeToString(h.Sum(nil)), strings.TrimPrefix(digest, "sha256:"); got != want {
		return fmt.Errorf("%w: %s holds %s, want %s", errBadHash, s.path(digest), got, want)
	}
	return nil
}

// ensure makes the blob present and verified, calling get to download it
// when it is absent. At most limit bytes are read from get, and content
// that does not hash to digest is never kept.
func (s blobStore) ensure(ctx context.Context, digest string, limit int64, get func(context.Context) (io.ReadCloser, error)) error {
	if _, err := os.Stat(s.path(digest)); err == nil {
		return s.verify(digest)
	}
	want := strings.TrimPrefix(digest, "sha256:")
	return withRetry(ctx, func() error {
		body, err := get(ctx)
		if err != nil {
			return err
		}
		defer body.Close()
		tmp, err := os.CreateTemp(s.dir, ".download-*")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		h := sha256.New()
		if _, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(body, limit+1)); err != nil {
			return err
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			return fmt.Errorf("%w: downloaded %s, want %s", errBadHash, got, want)
		}
		if err := tmp.Close(); err != nil {
			return err
		}
		if err := os.Chmod(tmp.Name(), 0o644); err != nil {
			return err
		}
		return os.Rename(tmp.Name(), s.path(digest))
	})
}

// registry is a v2 registry client for one repository.
type registry struct {
	base, repo string
	basic      string // Authorization value for a push; empty for a pull
	bearer     string // the anonymous pull token, once fetched
}

func (r *registry) url(path string) string { return r.base + "/v2/" + r.repo + "/" + path }

// authority is a URL's host and port in one form, the scheme's default
// port spelled out.
func authority(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[strings.ToLower(u.Scheme)]
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// checkOrigin refuses a URL that would carry the registry's credentials
// off the configured registry: another scheme, another host or port, or
// credentials of its own. The registry's own base decides, so http is
// possible only for a loopback registry (registryBase).
func (r *registry) checkOrigin(u *url.URL) error {
	base, err := url.Parse(r.base)
	if err != nil {
		return err
	}
	if u.User != nil || !strings.EqualFold(u.Scheme, base.Scheme) || authority(u) != authority(base) {
		return fmt.Errorf("%w: %s://%s", errUnsafeLocation, u.Scheme, u.Hostname())
	}
	return nil
}

// readTransport reports whether a redirected read may use this URL's
// scheme: https, or http only between a loopback registry and loopback.
func (r *registry) readTransport(u *url.URL) bool {
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	return strings.EqualFold(u.Scheme, "http") && strings.HasPrefix(r.base, "http://") && isLoopback(u.Host)
}

// checkRedirect is the rule for every hop of a registry request. An upload
// stays on the registry. A read may go on to storage, as OCI registries
// send blobs to presigned URLs, but it goes without the registry's
// authorization. Once a read has left the registry it stays unauthenticated,
// even on a hop back: Go's client would otherwise restore the header there.
func (r *registry) checkRedirect(next *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("%w: more than %d redirects", errUnsafeLocation, maxRedirects)
	}
	if method := via[0].Method; method != http.MethodGet && method != http.MethodHead {
		return r.checkOrigin(next.URL)
	}
	if next.URL.User != nil || !r.readTransport(next.URL) {
		return fmt.Errorf("%w: %s://%s", errUnsafeLocation, next.URL.Scheme, next.URL.Hostname())
	}
	left := r.checkOrigin(next.URL) != nil
	for _, hop := range via {
		left = left || r.checkOrigin(hop.URL) != nil
	}
	if left {
		next.Header.Del("Authorization")
		next.Header.Del("Referer") // the last hop's URL may be presigned
	}
	return nil
}

// do sends a request. A request with credentials starts on the configured
// registry, and checkRedirect rules every hop after that. An anonymous GET
// answered 401 fetches the token the challenge names and is sent once more.
func (r *registry) do(req *http.Request) (*http.Response, error) {
	guarded := *httpClient
	guarded.CheckRedirect = r.checkRedirect
	client := &guarded
	if r.basic != "" {
		if err := r.checkOrigin(req.URL); err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", r.basic)
	} else if r.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearer)
	}
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || r.basic != "" || r.bearer != "" || req.Method != http.MethodGet {
		return resp, err
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	resp.Body.Close()
	token, err := fetchToken(req.Context(), challenge)
	if err != nil {
		return nil, err
	}
	r.bearer = token
	retry := req.Clone(req.Context())
	retry.Header.Set("Authorization", "Bearer "+token)
	return client.Do(retry)
}

var challengeParam = regexp.MustCompile(`([a-z]+)="([^"]*)"`)

// fetchToken answers a Bearer challenge anonymously.
func fetchToken(ctx context.Context, challenge string) (string, error) {
	scheme, rest, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "bearer") {
		return "", fmt.Errorf("%w: the registry asked for %q sign-in", errBadBase, scheme)
	}
	params := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(rest, -1) {
		params[m[1]] = m[2]
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || (realm.Scheme != "https" && !isLoopback(realm.Host)) {
		return "", fmt.Errorf("%w: the registry's token address is not https", errBadBase)
	}
	q := realm.Query()
	for _, name := range []string{"service", "scope"} {
		if params[name] != "" {
			q.Set(name, params[name])
		}
	}
	realm.RawQuery = q.Encode()
	body, err := httpGet(ctx, realm.String())
	if err != nil {
		return "", err
	}
	defer body.Close()
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(body, maxManifestBytes)).Decode(&answer); err != nil {
		return "", fmt.Errorf("token answer: %w", err)
	}
	if answer.Token != "" {
		return answer.Token, nil
	}
	return answer.AccessToken, nil
}

// get fetches a manifest or blob path. The caller closes the body.
func (r *registry) get(ctx context.Context, path string) (io.ReadCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url(path), nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", strings.Join([]string{mediaTypeOCIIndex, mediaTypeOCIManifest, mediaTypeDockerList, mediaTypeDockerManifest}, ", "))
	resp, err := r.do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		return nil, &statusError{Op: "GET " + path, Code: resp.StatusCode}
	}
	return timedBody{ReadCloser: resp.Body, cancel: cancel}, nil
}

// baseImage is the arm64 image of a pinned base, with every blob verified
// in the store.
type baseImage struct {
	Manifest ociManifest
	Config   ociConfig
}

// loadBase resolves ref to its arm64 image. Anything the store lacks comes
// from the registry; everything is checked against ref's digest chain.
func loadBase(ctx context.Context, store blobStore, ref imageRef) (baseImage, error) {
	reg := &registry{base: registryBase(ref.Host), repo: ref.Repo}
	manifestBlob := func(digest string) ([]byte, error) {
		err := store.ensure(ctx, digest, maxManifestBytes, func(ctx context.Context) (io.ReadCloser, error) {
			return reg.get(ctx, "manifests/"+digest)
		})
		if err != nil {
			return nil, err
		}
		return os.ReadFile(store.path(digest))
	}
	data, err := manifestBlob(ref.Digest)
	if err != nil {
		return baseImage{}, fmt.Errorf("base image: %w", err)
	}
	var index ociIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return baseImage{}, fmt.Errorf("%w: %w", errBadBase, err)
	}
	if len(index.Manifests) > 0 {
		digest := ""
		for _, m := range index.Manifests {
			if m.Platform != nil && m.Platform.Architecture == "arm64" && m.Platform.OS == "linux" {
				digest = m.Digest
				break
			}
		}
		if digest == "" {
			return baseImage{}, fmt.Errorf("%w: no linux/arm64 image", errBadBase)
		}
		if data, err = manifestBlob(digest); err != nil {
			return baseImage{}, fmt.Errorf("base image: %w", err)
		}
	}
	var base baseImage
	if err := json.Unmarshal(data, &base.Manifest); err != nil {
		return baseImage{}, fmt.Errorf("%w: %w", errBadBase, err)
	}
	blob := func(d ociDescriptor) error {
		return store.ensure(ctx, d.Digest, d.Size, func(ctx context.Context) (io.ReadCloser, error) {
			return reg.get(ctx, "blobs/"+d.Digest)
		})
	}
	if err := blob(base.Manifest.Config); err != nil {
		return baseImage{}, fmt.Errorf("base config: %w", err)
	}
	config, err := os.ReadFile(store.path(base.Manifest.Config.Digest))
	if err != nil {
		return baseImage{}, err
	}
	if err := json.Unmarshal(config, &base.Config); err != nil {
		return baseImage{}, fmt.Errorf("%w: %w", errBadBase, err)
	}
	if base.Config.Architecture != "arm64" || base.Config.OS != "linux" {
		return baseImage{}, fmt.Errorf("%w: the image is %s/%s, want linux/arm64", errBadBase, base.Config.OS, base.Config.Architecture)
	}
	if len(base.Config.RootFS.DiffIDs) != len(base.Manifest.Layers) {
		return baseImage{}, fmt.Errorf("%w: %d layers and %d diff ids", errBadBase, len(base.Manifest.Layers), len(base.Config.RootFS.DiffIDs))
	}
	for _, layer := range base.Manifest.Layers {
		if layer.MediaType != mediaTypeOCILayer && layer.MediaType != mediaTypeDockerLayer {
			return baseImage{}, fmt.Errorf("%w: layer type %s", errBadBase, layer.MediaType)
		}
		if err := blob(layer); err != nil {
			return baseImage{}, fmt.Errorf("base layer: %w", err)
		}
	}
	return base, nil
}
