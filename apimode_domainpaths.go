package main

// The CLI half of a hostname's prefix map (carlos domains paths): the
// per-host read and the wholesale write (#1722).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// domainPathsResponseLimit bounds the per-host read. The paths door accepts
// a map of up to domains.MaxPathsPerClaim entries in an 8 MiB body
// (console maxPathsBody), and this read answers that whole map plus the
// claim's other fields, so it reads well past getJSON's 1 MiB: a map the
// console accepted must never fail to read back (#1722 review R2 P1-5).
const domainPathsResponseLimit = 16 << 20

// domainPaths reads ONE hostname's published prefix map off the per-host
// claim door. Published, not derived: this is the map the owning platform
// PUT, which is a different fact from the route_paths rows `carlos routes`
// prints. The reconcile pass drops an entry whose target is not a
// same-account route on the box, so a prefix present here and absent there is
// a refused flip — the one thing an operator debugging a migration needs to
// see, and invisible everywhere else.
//
// A console that predates path routing sends no `paths` key, which decodes as
// an empty map: "this hostname splits no traffic" is the same answer such a
// deployment would give if asked, so there is nothing to distinguish.
func (s *apiSession) domainPaths(ctx context.Context, a apiAcct, app, host string) (map[string]string, error) {
	status, body, err := s.getJSONLimit(ctx, apiPath(a, app, "/domains/"+url.PathEscape(host)), domainPathsResponseLimit)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var res struct {
		Paths map[string]string `json:"paths"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("domains paths: unreadable response: %w", err)
	}
	return res.Paths, nil
}

// apiDomainPathsResult is the paths PUT's answer: the normalized host, how
// many prefixes are now stored, and whether this call changed them.
type apiDomainPathsResult struct {
	Host     string `json:"host"`
	Prefixes int    `json:"prefixes"`
	Changed  bool   `json:"changed"`
}

// domainPutPaths publishes ONE hostname's whole prefix map (#1722) through
// the same door a platform publishes through: wholesale, so paths is the
// entire map and an empty one clears it. The console validates every entry.
func (s *apiSession) domainPutPaths(ctx context.Context, a apiAcct, app, host string, paths map[string]string) (apiDomainPathsResult, error) {
	in := struct {
		Paths map[string]string `json:"paths"`
	}{paths}
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/domains/"+url.PathEscape(host)+"/paths"), in)
	if err != nil {
		return apiDomainPathsResult{}, err
	}
	if status != http.StatusOK {
		return apiDomainPathsResult{}, apiErrorFromBody(status, body)
	}
	var res apiDomainPathsResult
	if err := json.Unmarshal(body, &res); err != nil {
		return apiDomainPathsResult{}, fmt.Errorf("domains paths: unreadable response: %w", err)
	}
	return res, nil
}
