package media

import (
	"errors"
	"fmt"
	"strings"
)

// PayloadVersion is the payload schema's version.
const PayloadVersion = 1

// A presigned URL is base + "?" + query. The query's parameters that are
// identical in all five transfers (X-Amz-Algorithm, X-Amz-Credential,
// X-Amz-Expires, X-Amz-Security-Token) are sent once as Shared; every other
// parameter (X-Amz-Date, X-Amz-SignedHeaders, X-Amz-Signature, x-id, and any
// the SDK adds) stays in the transfer's own Query. Both are kept exactly as
// the SDK encoded them, never decoded and re-encoded.
type Transfer struct {
	URL    string            `json:"u,omitempty"` // scheme://host/escaped-path, no query; empty for outputs
	Name   string            `json:"n,omitempty"` // output file name; its URL is Transfers.OutPrefix + Name
	Method string            `json:"m"`
	Query  string            `json:"q"`           // the raw query less the shared parameters
	Header map[string]string `json:"h,omitempty"` // the exact signed headers to send
}

// Transfers are the five presigned requests of one execution, and the
// progress object's.
type Transfers struct {
	Shared    string     `json:"s"` // the four shared parameters, raw, joined by "&"
	Source    Transfer   `json:"src"`
	OutPrefix string     `json:"op"`
	Outputs   []Transfer `json:"out"`
	Result    Transfer   `json:"res"`
	// Progress is the progress PUT's own query. It travels in ProgressEnv,
	// never in the payload (progress.go).
	Progress string `json:"-"`
}

// URL is the full presigned URL of x: its base (x.URL, or OutPrefix + Name
// for an output), "?", its own query, "&", the shared parameters.
func (t Transfers) URL(x Transfer) string {
	base := x.URL
	if base == "" {
		base = t.OutPrefix + x.Name
	}
	q := x.Query
	if t.Shared != "" {
		if q != "" {
			q += "&"
		}
		q += t.Shared
	}
	return base + "?" + q
}

// sharedParams are the query parameters every transfer of one grant has in
// common.
var sharedParams = []string{"X-Amz-Algorithm", "X-Amz-Credential", "X-Amz-Expires", "X-Amz-Security-Token"}

// SplitPresigned compacts one presigned URL: base is everything before the
// "?", shared the four shared parameters and rest every other one, each
// raw, in the order the URL has them, joined by "&". Nothing is decoded.
// A URL with no query, no scheme and host, or a shared parameter missing
// or repeated is an error. Transfers.URL(Transfer{URL: base, Query: rest})
// with Shared = shared gives back the same parameters.
func SplitPresigned(raw string) (base, shared, rest string, err error) {
	base, query, ok := strings.Cut(raw, "?")
	if !ok || query == "" {
		return "", "", "", errors.New("presigned URL has no query")
	}
	scheme, after, ok := strings.Cut(base, "://")
	if !ok || scheme == "" || after == "" || strings.HasPrefix(after, "/") {
		return "", "", "", errors.New("presigned URL has no scheme and host")
	}
	var sh, other []string
	count := map[string]int{}
	for _, p := range strings.Split(query, "&") {
		if p == "" {
			continue
		}
		name, _, _ := strings.Cut(p, "=")
		isShared := false
		for _, s := range sharedParams {
			if name == s {
				isShared = true
				break
			}
		}
		if isShared {
			count[name]++
			sh = append(sh, p)
		} else {
			other = append(other, p)
		}
	}
	for _, s := range sharedParams {
		if count[s] != 1 {
			return "", "", "", fmt.Errorf("presigned URL has %s %d times", s, count[s])
		}
	}
	return base, strings.Join(sh, "&"), strings.Join(other, "&"), nil
}

// JobLimits are the limits the codec enforces on one execution.
//
// MaxHDRMS is the maximum for an HDR video source up to 1080p
// (Limits.MaxHDR); 0, as an older console sends it, means MaxMS. The codec
// holds it to MaxMS either way.
//
// Above1080pNeedsLong is set on a video class that does not take a source
// above 1080p (ClassSpec.TakesAbove1080p false: the short video class).
// The codec then answers needs_long_class for such a source, after the
// duration maximum and before the granted duration (spec §11 A7). It is
// omitted when false, so a payload without it reads as before.
type JobLimits struct {
	SourceBytes         int64  `json:"b"`
	GrantedMS           int64  `json:"g"`
	GrantedBy           string `json:"gb"` // "class" | "allowance"
	MaxMS               int64  `json:"d"`
	MaxHDRMS            int64  `json:"dr,omitempty"` // HDR video sources up to 1080p; 0 for audio
	MaxHiMS             int64  `json:"dh"`           // video sources above 1080p; 0 for audio
	OutputBytes         int64  `json:"o"`
	Above1080pNeedsLong bool   `json:"hl,omitempty"`
}

// Payload is the codec's whole input, one environment variable
// (PayloadEnv). It never carries a job id, an account or an app name
// (spec §10).
type Payload struct {
	V         int       `json:"v"`
	Execution string    `json:"x"`
	Preset    string    `json:"p"`
	Limits    JobLimits `json:"l"`
	Expiry    int64     `json:"e"` // grant expiry, Unix seconds
	Transfers Transfers `json:"tr"`
}

// Validate checks the payload's shape: the version, a 32-hex execution, a
// known preset, the three outputs named OutputNames(preset) in order, a
// GET source and PUT outputs and result. Its errors never quote a value
// from the payload (a field could hold a presigned URL, and the codec
// logs the reason): they name the field, and at most a position or a
// constant.
func (p Payload) Validate() error {
	if p.V != PayloadVersion {
		return fmt.Errorf("payload version is not %d", PayloadVersion)
	}
	if !isExecution(p.Execution) {
		return errors.New("payload execution is not 32 hex characters")
	}
	names := OutputNames(p.Preset)
	if names == nil {
		return errors.New("payload preset is unknown")
	}
	t := p.Transfers
	if t.Source.Method != "GET" || t.Source.URL == "" {
		return errors.New("payload source is not a GET with a URL")
	}
	if t.OutPrefix == "" {
		return errors.New("payload has no output prefix")
	}
	if len(t.Outputs) != len(names) {
		return fmt.Errorf("payload does not have %d outputs", len(names))
	}
	for i, o := range t.Outputs {
		if o.Name != names[i] {
			return fmt.Errorf("payload output %d is not named %s", i, names[i])
		}
		if o.Method != "PUT" || o.URL != "" {
			return fmt.Errorf("payload output %s is not a PUT under the prefix", names[i])
		}
	}
	if t.Result.Method != "PUT" || t.Result.URL == "" {
		return errors.New("payload result is not a PUT with a URL")
	}
	return nil
}

// isExecution reports whether s is 32 lower-case hex characters.
func isExecution(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
