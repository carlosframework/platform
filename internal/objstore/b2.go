// The Backblaze B2 backend (§3): the shared S3 bucket half (s3bucket.go)
// plus B2's own native API (not its S3-compatible one) as its credential
// half.
//
// B2 has no IAM-shaped user/principal any more than Linode does — a key IS
// the principal, minted and scoped to one bucket at creation. Where it
// differs from Linode is authentication: every native-API call needs a
// short-lived account authorisation (b2_authorize_account) rather than a
// bearer token good indefinitely, so this file also owns caching that
// authorisation and refreshing it when it expires. Every idempotence mapping
// below is load-bearing for the same reason aws.go's and linode.go's are:
// the grant, rotate and teardown walks in this package are re-runnable after
// a half-failure only because each verb treats "already exists" and
// "already gone" as success rather than error.
package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
)

// b2AuthorizeURL is the one B2 endpoint that is not relative to an
// account's own apiUrl — it is how that apiUrl is discovered in the first
// place, so it has to be a fixed constant rather than derived from anything
// this file already knows.
const b2AuthorizeURL = "https://api.backblazeb2.com/b2api/v3/b2_authorize_account"

// b2KeyCapabilities is the capability set every key this package mints
// carries. It is the same for every target: enough to drive an app's own
// object storage (list/read/write/delete) and nothing account-administrative
// (no capability to create or delete other keys, buckets, or the account
// itself), so a delivered key cannot be used to widen its own scope.
var b2KeyCapabilities = []string{"listBuckets", "listFiles", "readFiles", "writeFiles", "deleteFiles"}

// b2Doer is the subset of *http.Client this file calls — one method,
// narrowed to a plain func type rather than an interface because that is all
// http.Client.Do is. It exists so b2_test.go can drive every call with a
// stub and no network, the same reason aws.go narrows *iam.Client to iamAPI
// and linode.go narrows to linodeDoer.
type b2Doer func(*http.Request) (*http.Response, error)

// b2Auth is one b2_authorize_account answer: the account id every request
// body needs, the api root every later call goes to, and the token that
// authenticates them. It expires after 24h, which is why b2Provisioner
// caches it rather than treating it as a per-call value.
type b2Auth struct {
	accountID string
	apiURL    string
	token     string
}

// b2Provisioner implements Provisioner against the shared S3 bucket half
// plus B2's native key API as its credential half.
type b2Provisioner struct {
	s3Buckets

	keyID  string // the master application key id this console authorises with
	appKey string // the master application key's secret

	do b2Doer

	mu   sync.Mutex
	auth *b2Auth // cached account authorisation; nil until the first call needs one
}

var _ Provisioner = (*b2Provisioner)(nil)

// NewB2Provisioner builds a Provisioner against B2's S3-compatible endpoint
// (via cfg, the same coordinates every backend's bucket half uses) plus B2's
// native key API, authenticated with keyID/appKey — the account's MASTER
// application key, the one credential this console is trusted to authorise
// with at all.
//
// keyID and appKey are both required: every credential-half call in this
// file needs an account authorisation to even begin, and a Provisioner that
// is silently unable to mint or reap keys would fail deep inside a grant or
// teardown walk instead of at construction, where the fix (go create a
// master key) is obvious and cheap.
func NewB2Provisioner(ctx context.Context, cfg S3Config, keyID, appKey string) (Provisioner, error) {
	if keyID == "" || appKey == "" {
		return nil, errors.New("objstore: b2 provisioner requires a master application key id and key")
	}
	s3Client, err := S3ClientFor(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &b2Provisioner{
		s3Buckets: s3Buckets{s3: s3Client, cfg: cfg},
		keyID:     keyID,
		appKey:    appKey,
		do:        http.DefaultClient.Do,
	}, nil
}

// Capabilities: B2's key API is a credential API this console can drive, and
// the confinement it writes lives on the key itself — a bucketId set at
// creation — not on any owning principal, because there isn't one.
func (p *b2Provisioner) Capabilities() Capabilities {
	return Capabilities{MintsKeys: true, Isolation: IsolationCredential}
}

// ---- wire shapes ----------------------------------------------------------

// b2AuthorizeResponse is b2_authorize_account's body. Only the fields this
// file actually uses are modelled; B2 answers a good deal more (download
// URLs, recommended part sizes, ...) that nothing here needs.
type b2AuthorizeResponse struct {
	AccountID          string `json:"accountId"`
	AuthorizationToken string `json:"authorizationToken"`
	APIInfo            struct {
		StorageAPI struct {
			APIURL string `json:"apiUrl"`
		} `json:"storageApi"`
	} `json:"apiInfo"`
}

// b2ErrorBody is the shape every B2 API error answers with, native and
// S3-compatible endpoints alike.
type b2ErrorBody struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// b2APIError is a decoded b2ErrorBody, carrying which verb produced it so a
// wrapped error names the call that failed without every call site having to
// say so itself.
type b2APIError struct {
	Verb    string
	Status  int
	Code    string
	Message string
}

func (e *b2APIError) Error() string {
	return fmt.Sprintf("objstore: b2 %s: %s (http %d): %s", e.Verb, e.Code, e.Status, e.Message)
}

type b2ListBucketsRequest struct {
	AccountID  string `json:"accountId"`
	BucketName string `json:"bucketName"`
}

type b2ListBucketsResponse struct {
	Buckets []struct {
		BucketID   string `json:"bucketId"`
		BucketName string `json:"bucketName"`
	} `json:"buckets"`
}

type b2CreateKeyRequest struct {
	AccountID    string   `json:"accountId"`
	KeyName      string   `json:"keyName"`
	Capabilities []string `json:"capabilities"`
	BucketID     string   `json:"bucketId"`
}

// b2CreateKeyResponse is b2_create_key's body. ApplicationKey (the secret)
// is answered ONLY here — B2 never lets it be read back, same as Linode's
// SecretKey and AWS's SecretAccessKey — so MintKey is the only place this
// struct's ApplicationKey field is ever read.
type b2CreateKeyResponse struct {
	ApplicationKeyID string `json:"applicationKeyId"`
	ApplicationKey   string `json:"applicationKey"`
	KeyName          string `json:"keyName"`
}

type b2DeleteKeyRequest struct {
	ApplicationKeyID string `json:"applicationKeyId"`
}

type b2ListKeysRequest struct {
	AccountID   string `json:"accountId"`
	MaxKeyCount int    `json:"maxKeyCount"`
	// StartApplicationKeyID is the pagination cursor. omitempty matches B2's
	// own contract: the first page is requested by leaving the field off
	// entirely, not by sending it empty.
	StartApplicationKeyID string `json:"startApplicationKeyId,omitempty"`
}

type b2ListKeysResponse struct {
	Keys []struct {
		ApplicationKeyID string `json:"applicationKeyId"`
		KeyName          string `json:"keyName"`
	} `json:"keys"`
	// NextApplicationKeyID is "" (B2 answers it as JSON null) on the last
	// page — the same "no more pages" signal ReapKeys' loop checks for.
	NextApplicationKeyID string `json:"nextApplicationKeyId"`
}

// ---- error classification --------------------------------------------------

// isExpiredAuthToken reports whether err is B2's answer to a call made with
// an authorisation token past its 24h life. It is checked by exactly one
// caller, call(), which re-authorises once and retries — never in a loop —
// so a token that expires again immediately surfaces as a real error rather
// than spinning.
func isExpiredAuthToken(err error) bool {
	var apiErr *b2APIError
	return errors.As(err, &apiErr) && apiErr.Code == "expired_auth_token"
}

// isKeyGone reports whether err is B2's answer to deleting an
// applicationKeyId that does not exist. B2 has no dedicated "key not found"
// code the way IAM has NoSuchEntityException — an unrecognised
// applicationKeyId comes back as a plain 400 bad_request, indistinguishable
// on the wire from other malformed-request answers to this same call. That
// is accepted here deliberately: b2_delete_key's only two failure shapes in
// practice are a malformed id (which is also our bug to fix, not the
// operator's to retry past) and an absent one, and treating both as "already
// gone" keeps DeleteKey and ReapKeys idempotent the way every other backend
// in this package is. not_found is accepted too, in case a future B2 API
// version starts sending it.
func isKeyGone(err error) bool {
	var apiErr *b2APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == "bad_request" || apiErr.Code == "not_found"
}

// ---- HTTP plumbing ----------------------------------------------------------

// authorise calls b2_authorize_account with the master key pair, unconditionally
// — callers that want caching go through ensureAuth or reauthorise instead.
func (p *b2Provisioner) authorise(ctx context.Context) (*b2Auth, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b2AuthorizeURL, nil)
	if err != nil {
		return nil, fmt.Errorf("objstore: build b2 authorise request: %w", err)
	}
	req.SetBasicAuth(p.keyID, p.appKey)
	resp, err := p.do(req)
	if err != nil {
		return nil, fmt.Errorf("objstore: b2 authorise: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, decodeB2Error("b2_authorize_account", resp)
	}
	var out b2AuthorizeResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("objstore: decode b2 authorise response: %w", err)
	}
	return &b2Auth{
		accountID: out.AccountID,
		apiURL:    out.APIInfo.StorageAPI.APIURL,
		token:     out.AuthorizationToken,
	}, nil
}

// ensureAuth answers the cached authorisation, authorising for the first
// time if this is the first call this Provisioner has ever made. Lazy,
// rather than authorising in NewB2Provisioner, so construction stays offline
// like every other backend's constructor here.
func (p *b2Provisioner) ensureAuth(ctx context.Context) (*b2Auth, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.auth != nil {
		return p.auth, nil
	}
	auth, err := p.authorise(ctx)
	if err != nil {
		return nil, err
	}
	p.auth = auth
	return auth, nil
}

// reauthorise forces a fresh authorisation and replaces the cached one. The
// only caller is call(), after a request has already come back
// expired_auth_token — so this is never speculative, only reactive.
func (p *b2Provisioner) reauthorise(ctx context.Context) (*b2Auth, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	auth, err := p.authorise(ctx)
	if err != nil {
		return nil, err
	}
	p.auth = auth
	return auth, nil
}

// decodeB2Error reads resp's body as a b2ErrorBody and wraps it as a
// *b2APIError naming verb, so isExpiredAuthToken/isKeyGone and every wrapped
// error message can see which call produced it.
func decodeB2Error(verb string, resp *http.Response) error {
	var eb b2ErrorBody
	if err := json.NewDecoder(resp.Body).Decode(&eb); err != nil {
		return fmt.Errorf("objstore: b2 %s: http %d (unparseable error body: %w)", verb, resp.StatusCode, err)
	}
	return &b2APIError{Verb: verb, Status: resp.StatusCode, Code: eb.Code, Message: eb.Message}
}

// doCall issues one POST against auth.apiURL/b2api/v3/verb with reqBody as
// its JSON body and auth.token as its Authorization header, decoding a 2xx
// response into respBody (skipped entirely when respBody is nil, for calls
// like b2_delete_key whose success body this package never reads). It does
// not know about token expiry or retries — call() is the layer that does —
// so this stays a single, uncomplicated HTTP round trip.
func (p *b2Provisioner) doCall(ctx context.Context, auth *b2Auth, verb string, reqBody, respBody any) error {
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return fmt.Errorf("objstore: marshal b2 %s request: %w", verb, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, auth.apiURL+"/b2api/v3/"+verb, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("objstore: build b2 %s request: %w", verb, err)
	}
	req.Header.Set("Authorization", auth.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return fmt.Errorf("objstore: b2 %s: %w", verb, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return decodeB2Error(verb, resp)
	}
	if respBody == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(respBody); err != nil {
		return fmt.Errorf("objstore: decode b2 %s response: %w", verb, err)
	}
	return nil
}

// call is doCall plus the one thing every credential-half verb below needs
// on top of it: transparent recovery from an expired authorisation. It
// ensures an authorisation exists, makes the request, and — ONLY on
// expired_auth_token — reauthorises once and retries exactly once more. A
// second failure is returned as-is rather than looped on, so a token that
// keeps expiring (clock skew, a revoked master key) surfaces as a real error
// instead of retrying forever.
func (p *b2Provisioner) call(ctx context.Context, verb string, reqBody, respBody any) error {
	auth, err := p.ensureAuth(ctx)
	if err != nil {
		return err
	}
	err = p.doCall(ctx, auth, verb, reqBody, respBody)
	if err != nil && isExpiredAuthToken(err) {
		auth, err = p.reauthorise(ctx)
		if err != nil {
			return err
		}
		err = p.doCall(ctx, auth, verb, reqBody, respBody)
	}
	return err
}

// bucketID resolves name to the bucket id B2's key API scopes a key by —
// b2_create_key takes a bucketId, never a bucket name, so every MintKey call
// needs this first.
func (p *b2Provisioner) bucketID(ctx context.Context, name string) (string, error) {
	auth, err := p.ensureAuth(ctx)
	if err != nil {
		return "", err
	}
	var out b2ListBucketsResponse
	req := b2ListBucketsRequest{AccountID: auth.accountID, BucketName: name}
	if err := p.call(ctx, "b2_list_buckets", req, &out); err != nil {
		return "", fmt.Errorf("objstore: b2 resolve bucket %q: %w", name, err)
	}
	if len(out.Buckets) == 0 {
		return "", fmt.Errorf("objstore: b2 bucket %q not found in this account", name)
	}
	return out.Buckets[0].BucketID, nil
}

// ---- Provisioner: credential half ------------------------------------------

// EnsureUser creates nothing — B2 has no user/principal object for it to
// create; a key IS the principal, minted and scoped in one step by MintKey.
// Per the seam's own doc (provisioner.go), a backend with no principal to
// create answers a stable reference naming what it will scope instead, so
// the record keeps that string and `store status` has something to show.
// The convention here is the keyName every key for this target carries,
// since that is what MintKey names it and ReapKeys/DeleteUser filter on.
func (p *b2Provisioner) EnsureUser(ctx context.Context, t Target) (string, error) {
	return "b2-key-name:" + t.Principal, nil
}

// MintKey creates a fresh B2 application key named t.Principal (so it can be
// found again by ReapKeys) and scoped to exactly t.Bucket's bucket id, the
// one bucketId b2_create_key accepts — that scoping at creation time is B2's
// whole confinement mechanism, there being no separate policy object the way
// IAM has one.
//
// The id this returns is applicationKeyId, and — unlike Linode, where the
// object-storage key's integer id and its S3 access key are two different
// values that have to be reconciled by listing — applicationKeyId IS the S3
// access key id on B2's S3-compatible endpoint. That happy coincidence is
// why this file never needs a Linode-shaped "list and match" step to turn a
// record's KeyID back into something B2's own API accepts: id, here, already
// is both.
func (p *b2Provisioner) MintKey(ctx context.Context, t Target) (string, string, error) {
	auth, err := p.ensureAuth(ctx)
	if err != nil {
		return "", "", err
	}
	bucketID, err := p.bucketID(ctx, t.Bucket)
	if err != nil {
		return "", "", err
	}
	req := b2CreateKeyRequest{
		AccountID:    auth.accountID,
		KeyName:      t.Principal,
		Capabilities: b2KeyCapabilities,
		BucketID:     bucketID,
	}
	var out b2CreateKeyResponse
	if err := p.call(ctx, "b2_create_key", req, &out); err != nil {
		return "", "", fmt.Errorf("objstore: b2 create key %q: %w", t.Principal, err)
	}
	return out.ApplicationKeyID, out.ApplicationKey, nil
}

// DeleteKey removes the B2 application key id. Since id (applicationKeyId)
// already is the value B2's own delete call takes — see MintKey's comment on
// why that coincidence holds — this needs no list-and-resolve step the way
// Linode's DeleteKey does. isKeyGone folding an already-absent key into
// success is what makes RotateFinish's PrevKeyID escape hatch and Rotate
// step-1 safe to re-run against a key that is already deleted.
func (p *b2Provisioner) DeleteKey(ctx context.Context, t Target, id string) error {
	err := p.call(ctx, "b2_delete_key", b2DeleteKeyRequest{ApplicationKeyID: id}, nil)
	if err != nil && !isKeyGone(err) {
		return fmt.Errorf("objstore: b2 delete key %q for %q: %w", id, t.Principal, err)
	}
	return nil
}

// ReapKeys deletes every key named t.Principal whose applicationKeyId is not
// in keep, paginating b2_list_keys on nextApplicationKeyId until the account
// has no more keys to show.
//
// The keyName match is not an optimisation, it is the entire safety
// property: b2_list_keys returns EVERY key on the whole account, with no
// bucket or project scoping of its own, so nothing but matching on keyName
// stands between this and deleting another app's keys — or, just as
// importantly, the master key named in NewB2Provisioner's keyID that this
// very Provisioner authorises with. That master key's own keyName is never
// equal to any t.Principal this package mints (principals are per-app
// identifiers like UserName(acct, app); nothing here ever names one after an
// operator's own master key), so the filter below guarantees this method can
// never delete the credential it is running as — without ReapKeys having to
// special-case that key by id.
func (p *b2Provisioner) ReapKeys(ctx context.Context, t Target, keep []string) error {
	auth, err := p.ensureAuth(ctx)
	if err != nil {
		return err
	}
	keepSet := make(map[string]bool, len(keep))
	for _, id := range keep {
		keepSet[id] = true
	}
	var cursor string
	for {
		req := b2ListKeysRequest{AccountID: auth.accountID, MaxKeyCount: 1000, StartApplicationKeyID: cursor}
		var out b2ListKeysResponse
		if err := p.call(ctx, "b2_list_keys", req, &out); err != nil {
			return fmt.Errorf("objstore: b2 list keys: %w", err)
		}
		for _, k := range out.Keys {
			if k.KeyName != t.Principal {
				continue // never touch a key belonging to another app, or the operator's own
			}
			if keepSet[k.ApplicationKeyID] {
				continue
			}
			if err := p.DeleteKey(ctx, t, k.ApplicationKeyID); err != nil {
				return err
			}
		}
		if out.NextApplicationKeyID == "" {
			return nil
		}
		cursor = out.NextApplicationKeyID
	}
}

// DeleteUser removes t entirely. There is no user object to delete — only
// its keys — so this is exactly ReapKeys with nothing kept, the same
// equivalence DeleteUser documents for AWS's IAM user and Linode's label.
func (p *b2Provisioner) DeleteUser(ctx context.Context, t Target) error {
	return p.ReapKeys(ctx, t, nil)
}
