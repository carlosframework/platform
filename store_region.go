package main

// store_region.go is the CLI half of regional object stores
// (docs/superpowers/specs/2026-12-17-regional-store-grant-design.md):
// --region on carlos store create and grant, and the checks that keep a
// console older than regional stores, which would ignore the region and make
// the bucket in its own, from acting on one.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/objstore"
)

// storePlace is where a create, grant or provision asks for the store:
// Region, "" for none (--region not given), and Unscanned, the caller's
// acknowledgement that a store in another region is not virus scanned. The
// zero value sends what every request sent before regions.
type storePlace struct {
	Region    string
	Unscanned bool
}

// storeRegionFlag is the --region flag create and grant take: the cloud
// region the store's bucket is made in, "" for none.
func storeRegionFlag(fs *flag.FlagSet, usage string) *string {
	return fs.String("region", "", usage)
}

// storeUnscannedFlag is the --unscanned flag create and grant take.
func storeUnscannedFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("unscanned", false, "accept that a store in another region is not virus scanned (needed with --region for one)")
}

// storeRegionFlagValid is the client-side check on --region, before any
// session is resolved, so a typo costs nothing. set is whether the flag was
// given at all: an explicitly empty or blank --region (an unset shell
// variable, say) is refused rather than read as the default (invariant: an
// explicitly requested location fails closed).
func storeRegionFlagValid(raw string, set bool) error {
	r := strings.TrimSpace(raw)
	if set && r == "" {
		return errors.New("--region is empty. name a region code such as eu-west-2, or leave --region out for a store in the deployment's own region")
	}
	if r == "" || objstore.ValidRegion(r) {
		return nil
	}
	return fmt.Errorf("--region %q is not a region code (e.g. eu-west-2)", raw)
}

// storeBucketFlagValid is grant's client-side check on --bucket, before any
// session is resolved: an explicitly empty or blank --bucket is refused
// rather than read as a request to mint (invariant: an explicitly requested
// bucket fails closed).
func storeBucketFlagValid(raw string, set bool) error {
	if set && strings.TrimSpace(raw) == "" {
		return errors.New("--bucket is empty. name the bucket to adopt, or leave --bucket out to make one")
	}
	return nil
}

// storeRegionalAdoption refuses grant --bucket with --region naming a
// region other than the deployment's own (StoreRegions lists its own
// first), before anything is asked of the console that spends money: a
// store in another region always gets a bucket CARLOS makes. The console
// refuses it too, from its read of the record.
func storeRegionalAdoption(res apiStoreReply, region, bucket string) error {
	if bucket == "" || region == "" || res.StoreRegions == nil || len(*res.StoreRegions) == 0 || (*res.StoreRegions)[0] == region {
		return nil
	}
	return errors.New("a store in another region cannot adopt a bucket. CARLOS makes its bucket; leave --bucket out. nothing was granted")
}

// storeRegionSupported refuses a region the console will not honour: one
// older than regional stores (no store_regions in its reply, so it would
// ignore the region and use its own), or one that does not make stores in
// region.
func storeRegionSupported(res apiStoreReply, region string) error {
	if region == "" {
		return nil
	}
	if res.StoreRegions == nil {
		return errors.New("this console is older than regional object storage and would make the bucket in its own region. " +
			"Upgrade the console, or drop --region")
	}
	if !slices.Contains(*res.StoreRegions, region) {
		if len(*res.StoreRegions) == 0 {
			return fmt.Errorf("this deployment makes no object stores, so none can be made in %s", region)
		}
		return fmt.Errorf("this deployment does not make object stores in %s. it makes them in %s",
			region, strings.Join(*res.StoreRegions, ", "))
	}
	return nil
}

// storeGrantRegionSupported is grant's storeRegionSupported: a store
// already granted in region is served there whether or not the deployment
// still places new stores in it, so only an older console is refused for
// it; any other grant needs region listed.
func storeGrantRegionSupported(cur apiStoreReply, region string) error {
	if region != "" && cur.StoreRegions != nil && cur.Grant != nil && cur.Region == region {
		return nil
	}
	return storeRegionSupported(cur, region)
}

// storeRegionDeclared is create's check on the declaration's reply: the
// console knows about regions, and the store will be made in region.
func storeRegionDeclared(res apiStoreReply, region string) error {
	if err := storeRegionSupported(res, region); err != nil {
		return err
	}
	if region != "" && res.Region != region {
		return fmt.Errorf("the console recorded this store in %s, not %s. nothing was provisioned", res.Region, region)
	}
	return nil
}

// storeRegionLanded is the last check after a walk: a store granted for
// region must say its bucket is there. A console that made it elsewhere is
// reported, never narrated as a success.
func storeRegionLanded(res apiStoreReply, region string) error {
	if region == "" || res.Provisioned == nil || res.Provisioned.Region == region {
		return nil
	}
	return fmt.Errorf("the console made bucket %s in %s, not %s. run carlos store status --app %s",
		res.Provisioned.Bucket, res.Provisioned.Region, region, res.App)
}

// storeGrantIn is the grant verb after its flags: with a region, it first
// reads the store's status to learn that the console knows about regions
// and makes stores in this one (storeRegionSupported). An older console
// ignores the field and would grant in its own region, so it is asked
// nothing that spends money until that is settled.
func storeGrantIn(ctx context.Context, sess *apiSession, acct apiAcct, app, env, bucket string, place storePlace, out io.Writer) error {
	region := place.Region
	if region != "" {
		cur, err := sess.storeGet(ctx, acct, app, env)
		if err != nil {
			return err
		}
		if err := storeEnvMismatch(cur, env); err != nil {
			return err
		}
		if err := storeGrantRegionSupported(cur, region); err != nil {
			return err
		}
		if err := storeRegionalAdoption(cur, region, bucket); err != nil {
			return err
		}
	}
	res, err := sess.storeGrantIn(ctx, acct, app, env, bucket, place)
	if err != nil {
		return err
	}
	if err := storeEnvMismatch(res, env); err != nil {
		return err
	}
	if err := storeRegionLanded(res, region); err != nil {
		return err
	}
	printStoreGrant(out, res)
	return nil
}

// storeCreateIn is storeCreate for a store declared where place says (no
// region: the deployment's own; the console refuses that for a store
// already declared elsewhere).
func (s *apiSession) storeCreateIn(ctx context.Context, a apiAcct, app, env, envPrefix string, place storePlace) (apiStoreReply, error) {
	in := struct {
		EnvPrefix string `json:"env_prefix,omitempty"`
		Region    string `json:"region,omitempty"`
		Unscanned bool   `json:"unscanned,omitempty"`
	}{envPrefix, place.Region, place.Unscanned}
	status, body, err := s.postJSON(ctx, apiPath(a, app, storeEnvTail("/store", env)), in)
	if err != nil {
		return apiStoreReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreReply{}, fmt.Errorf("store create: unreadable response: %w", err)
	}
	return out, nil
}

// storeGrantIn is storeGrant naming the store's region (none for a store
// in the deployment's own region).
func (s *apiSession) storeGrantIn(ctx context.Context, a apiAcct, app, env, bucket string, place storePlace) (apiStoreReply, error) {
	in := struct {
		Bucket    string `json:"bucket,omitempty"`
		Region    string `json:"region,omitempty"`
		Unscanned bool   `json:"unscanned,omitempty"`
	}{bucket, place.Region, place.Unscanned}
	status, body, err := s.postJSON(ctx, apiPath(a, app, storeEnvTail("/store/grant", env)), in)
	if err != nil {
		return apiStoreReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreReply{}, fmt.Errorf("store grant: unreadable response: %w", err)
	}
	return out, nil
}

// storeProvisionIn runs the account-approved provisioning walk, naming the
// region the caller checked the declaration says (none for the zero
// storePlace, which sends {} exactly as before regions). The server may
// spend its full 60-second storeGrantTimeout on backend work, so this one
// JSON door gets a scoped client with a slightly longer deadline; mutating
// the session's ordinary 30-second client would silently widen every later
// call.
func (s *apiSession) storeProvisionIn(ctx context.Context, a apiAcct, app, env string, place storePlace) (apiStoreReply, error) {
	clone := *s
	client := *s.c
	httpc := *s.c.httpc
	httpc.Timeout = storeProvisionHTTPTimeout
	client.httpc = &httpc
	clone.c = &client

	in := struct {
		Region    string `json:"region,omitempty"`
		Unscanned bool   `json:"unscanned,omitempty"`
	}{place.Region, place.Unscanned}
	status, body, err := clone.postJSON(ctx, apiPath(a, app, storeEnvTail("/store/provision", env)), in)
	if err != nil {
		return apiStoreReply{}, err
	}
	if status != http.StatusOK {
		return apiStoreReply{}, apiErrorFromBody(status, body)
	}
	var out apiStoreReply
	if err := json.Unmarshal(body, &out); err != nil {
		return apiStoreReply{}, fmt.Errorf("store create: unreadable provision response: %w", err)
	}
	return out, nil
}
