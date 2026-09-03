// The Linode Object Storage backend (§3): the shared S3 bucket half
// (s3bucket.go) plus Linode's account-level object-storage keys as its
// credential half.
//
// Linode has no IAM-shaped user/principal at all — a key IS the principal,
// scoped to a bucket at the moment it is created (bucket_access) rather than
// inheriting scope from an owning user the way aws.go's IAM users do. Every
// verb below is built around that one difference; the bucket half is
// unchanged from every other backend in this package.
package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// linodeAPIBase is the Linode API v4 root every call in this file hits.
const linodeAPIBase = "https://api.linode.com/v4"

// linodeDoer is the subset of *http.Client this file calls — one method,
// narrowed to a plain func type rather than an interface because that is all
// http.Client.Do is. It exists so linode_test.go can drive every call with a
// stub and no network, the same reason aws.go narrows *iam.Client to iamAPI.
type linodeDoer func(*http.Request) (*http.Response, error)

// linodeProvisioner implements Provisioner against the shared S3 bucket half
// plus Linode Object Storage's key API as its credential half.
type linodeProvisioner struct {
	s3Buckets
	token string
	do    linodeDoer
}

var _ Provisioner = (*linodeProvisioner)(nil)

// NewLinodeProvisioner builds a Provisioner against Linode Object Storage's
// S3-compatible endpoint (via cfg, the same coordinates every backend's
// bucket half uses) plus Linode's account-level key API, authenticated with
// token — a Linode API v4 personal access token scoped to
// object_storage:read_write.
//
// token is required: every credential-half call in this file authenticates
// with it, and a Provisioner that is silently unable to mint or reap keys
// would fail deep inside a grant or teardown walk instead of at
// construction, where the fix (go create a token) is obvious and cheap.
func NewLinodeProvisioner(ctx context.Context, cfg S3Config, token string) (Provisioner, error) {
	if token == "" {
		return nil, errors.New("objstore: linode provisioner requires an API token")
	}
	s3Client, err := S3ClientFor(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &linodeProvisioner{
		s3Buckets: s3Buckets{s3: s3Client, cfg: cfg},
		token:     token,
		do:        http.DefaultClient.Do,
	}, nil
}

// Capabilities: Linode's key API is a credential API this console can drive,
// and the confinement it writes lives on the key itself — bucket_access set
// at creation — not on any owning principal, because there isn't one.
func (p *linodeProvisioner) Capabilities() Capabilities {
	return Capabilities{MintsKeys: true, Isolation: IsolationCredential}
}

// ---- wire shapes --------------------------------------------------------

// linodeBucketAccess is one entry of a key's bucket_access list. This
// package only ever sends one entry per key — a key scoped to exactly the
// target's bucket — so a key this package minted never reaches beyond it.
type linodeBucketAccess struct {
	Region      string `json:"region"`
	BucketName  string `json:"bucket_name"`
	Permissions string `json:"permissions"`
}

// linodeCreateKeyRequest is POST /object-storage/keys' body.
type linodeCreateKeyRequest struct {
	Label        string               `json:"label"`
	BucketAccess []linodeBucketAccess `json:"bucket_access"`
}

// linodeKey is a Linode object-storage key as the API renders it. SecretKey
// is populated only in the CREATE response — Linode never answers it again,
// which is why MintKey is the only place this struct's SecretKey field is
// ever read.
type linodeKey struct {
	ID        int    `json:"id"`
	Label     string `json:"label"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key,omitempty"`
}

// linodeKeyList is one page of GET /object-storage/keys.
type linodeKeyList struct {
	Data  []linodeKey `json:"data"`
	Page  int         `json:"page"`
	Pages int         `json:"pages"`
}

// ---- HTTP plumbing --------------------------------------------------------

// linodeOK reports whether status is a plain success (2xx). It exists
// because this file checks that boundary in more than one place and the
// numeric range is easy to get subtly wrong (off-by-one on 299 vs 300) if
// copied inline each time.
func linodeOK(status int) bool { return status >= 200 && status < 300 }

// linodeCall issues method against path (a Linode API v4 path, e.g.
// "/object-storage/keys" or "/object-storage/keys?page=2") with an optional
// JSON body, and returns the raw status and body bytes for the caller to
// interpret. It is the one place that knows the base URL, the bearer header
// and the content type, so every call site below reads as intent — mint,
// list, delete — rather than wire mechanics.
//
// It deliberately does NOT treat a non-2xx status as a Go error: DeleteKey
// and ReapKeys need to see 404 and decide for themselves that it means
// success, and folding that decision into this helper would make it a
// second place (besides isNoSuchEntity/isNoSuchBucket) with backend-specific
// idempotence knowledge baked into generic plumbing.
func (p *linodeProvisioner) linodeCall(ctx context.Context, method, path string, body any) (status int, respBody []byte, err error) {
	var reader *bytes.Reader
	if body != nil {
		data, merr := json.Marshal(body)
		if merr != nil {
			return 0, nil, fmt.Errorf("objstore: marshal linode request body: %w", merr)
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, linodeAPIBase+path, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("objstore: build linode request %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("objstore: linode %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("objstore: read linode response body for %s %s: %w", method, path, err)
	}
	return resp.StatusCode, data, nil
}

// listKeysForLabel lists every key on the account, paginating until
// page == pages (or pages == 0, an empty account), and returns those whose
// label equals label.
//
// This indirection is the whole reason DeleteKey and ReapKeys exist as more
// than a one-line DELETE: the record this package keeps stores a key's S3
// ACCESS KEY as KeyID — that is what every walk compares and what the app is
// delivered — but Linode deletes by its own integer id, which only this
// list exposes. There is no "get key by access key" endpoint, so resolving
// one to the other means listing and matching every time.
func (p *linodeProvisioner) listKeysForLabel(ctx context.Context, label string) ([]linodeKey, error) {
	var matched []linodeKey
	page := 1
	for {
		status, data, err := p.linodeCall(ctx, http.MethodGet, fmt.Sprintf("/object-storage/keys?page=%d", page), nil)
		if err != nil {
			return nil, err
		}
		if !linodeOK(status) {
			return nil, fmt.Errorf("objstore: list linode keys (page %d): unexpected status %d: %s", page, status, data)
		}
		var list linodeKeyList
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, fmt.Errorf("objstore: decode linode key list (page %d): %w", page, err)
		}
		for _, k := range list.Data {
			if k.Label == label {
				matched = append(matched, k)
			}
		}
		if list.Pages == 0 || list.Page >= list.Pages {
			return matched, nil
		}
		page++
	}
}

// deleteByLinodeID issues the DELETE itself, treating both a plain success
// and a 404 as fine — Linode's own "already gone" answer, and the shape
// every re-run after a crash between list-and-delete or a concurrent delete
// produces.
func (p *linodeProvisioner) deleteByLinodeID(ctx context.Context, id int, access string, t Target) error {
	status, data, err := p.linodeCall(ctx, http.MethodDelete, fmt.Sprintf("/object-storage/keys/%d", id), nil)
	if err != nil {
		return err
	}
	if !linodeOK(status) && status != http.StatusNotFound {
		return fmt.Errorf("objstore: delete linode key %d (%s) for %q: unexpected status %d: %s", id, access, t.Principal, status, data)
	}
	return nil
}

// ---- Provisioner: credential half ----------------------------------------

// EnsureUser creates nothing — Linode has no user/principal object for it
// to create; a key IS the principal, minted and scoped in one step by
// MintKey. Per the seam's own doc (provisioner.go), a backend with no
// principal to create answers a stable reference naming what it will scope
// instead, so the record keeps that string and `store status` has something
// to show. The convention here is the label every key for this target
// carries, since that label is what listKeysForLabel and every other verb
// in this file key off of.
func (p *linodeProvisioner) EnsureUser(ctx context.Context, t Target) (string, error) {
	return "linode-key-label:" + t.Principal, nil
}

// MintKey creates a fresh Linode object-storage key labelled t.Principal
// (so it can be found again by listKeysForLabel) and scoped, via
// bucket_access, to exactly t.Bucket in p.cfg.Region — that scoping at
// creation time is Linode's whole confinement mechanism, there being no
// separate policy object the way IAM has one. The secret is only ever
// present in this one response; Linode does not answer it again.
func (p *linodeProvisioner) MintKey(ctx context.Context, t Target) (string, string, error) {
	reqBody := linodeCreateKeyRequest{
		Label: t.Principal,
		BucketAccess: []linodeBucketAccess{{
			Region:      p.cfg.Region,
			BucketName:  t.Bucket,
			Permissions: "read_write",
		}},
	}
	status, data, err := p.linodeCall(ctx, http.MethodPost, "/object-storage/keys", reqBody)
	if err != nil {
		return "", "", err
	}
	if !linodeOK(status) {
		return "", "", fmt.Errorf("objstore: create linode key for %q: unexpected status %d: %s", t.Principal, status, data)
	}
	var key linodeKey
	if err := json.Unmarshal(data, &key); err != nil {
		return "", "", fmt.Errorf("objstore: decode linode create-key response for %q: %w", t.Principal, err)
	}
	return key.AccessKey, key.SecretKey, nil
}

// DeleteKey removes the Linode key whose S3 access key is id. id is the
// record's KeyID, an access key, not Linode's integer id — so this lists
// t.Principal's keys first to resolve one to the other (see
// listKeysForLabel). A key not found in that list at all is already the
// "gone" state DeleteKey promises, same as a DELETE that answers 404: the
// grant walk's crash-safety depends on this being safe to re-run against a
// key that no longer exists either way.
func (p *linodeProvisioner) DeleteKey(ctx context.Context, t Target, id string) error {
	keys, err := p.listKeysForLabel(ctx, t.Principal)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if k.AccessKey != id {
			continue
		}
		return p.deleteByLinodeID(ctx, k.ID, id, t)
	}
	return nil
}

// ReapKeys deletes every key labelled t.Principal whose access key is not in
// keep.
//
// The label match is not an optimisation, it is the entire safety property:
// Linode's list API returns every key on the whole account, with no bucket
// or project scoping of its own, so nothing but matching on label stands
// between this and deleting another app's keys — or an operator's own,
// hand-created ones. Two targets could even (misconfigured, or simply two
// apps sharing a store) name the same bucket; that must never widen what
// gets reaped. Only listKeysForLabel's label filter, never t.Bucket, decides
// what this method is allowed to touch.
func (p *linodeProvisioner) ReapKeys(ctx context.Context, t Target, keep []string) error {
	keys, err := p.listKeysForLabel(ctx, t.Principal)
	if err != nil {
		return err
	}
	keepSet := make(map[string]bool, len(keep))
	for _, id := range keep {
		keepSet[id] = true
	}
	for _, k := range keys {
		if keepSet[k.AccessKey] {
			continue
		}
		if err := p.deleteByLinodeID(ctx, k.ID, k.AccessKey, t); err != nil {
			return err
		}
	}
	return nil
}

// DeleteUser removes t entirely. There is no user object to delete — only
// its keys — so this is exactly ReapKeys with nothing kept, the same
// equivalence DeleteUser documents for AWS's own ReapKeys(keep=nil) call.
func (p *linodeProvisioner) DeleteUser(ctx context.Context, t Target) error {
	return p.ReapKeys(ctx, t, nil)
}
