package awsmanaged

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
)

// fleetPolicyName is the one inline policy a fleet user carries. It is not
// objstore's carlos-store: a fleet user's data powers (versions, multipart,
// the secrets-key object) are not an app store's, and neither policy is
// ever widened to stand in for the other.
const fleetPolicyName = "carlos-fleet-data"

// fleetSecretsKeyObject is the private half of the fleet's secrets key,
// written once by the first box (spec Phase 2 addendum 2; 2b-2 writes it).
const fleetSecretsKeyObject = "system/fleet-secrets-key.json"

// maxInlinePolicy is IAM's limit on all of one user's inline policies
// together, whitespace excluded. The document is built compact.
const maxInlinePolicy = 2048

// fleetDataPrefixes are the box's data consumers in internal/lease: leases,
// replicas and files live under instances/<host>/; restore and move staging
// use moves/ and move-snapshots/ with exact versions. The same three
// prefixes the region-host HA grant scopes version access to.
var fleetDataPrefixes = []string{"instances/*", "moves/*", "move-snapshots/*"}

// fleetProbePrefix is the storage challenge's namespace (2b-2 writes it).
const fleetProbePrefix = "_carlos/probes/*"

var bucketARNRE = regexp.MustCompile(`^arn:aws:s3:::([a-z0-9][a-z0-9-]{1,61}[a-z0-9])$`)

type policyDoc struct {
	Version   string            `json:"Version"`
	Statement []policyStatement `json:"Statement"`
}

type policyStatement struct {
	Sid         string                          `json:"Sid"`
	Effect      string                          `json:"Effect"`
	Action      stringSet                       `json:"Action"`
	Resource    stringSet                       `json:"Resource,omitempty"`
	NotResource stringSet                       `json:"NotResource,omitempty"`
	Condition   map[string]map[string]stringSet `json:"Condition,omitempty"`
}

// stringSet is an IAM value that may be written as one string or a list.
// It decodes both forms and is compared sorted, as IAM evaluates it.
type stringSet []string

func (s *stringSet) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*s = stringSet{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*s = many
	return nil
}

// fleetDataPolicy is the fleet user's inline policy for exactly one bucket.
// Bucket-level actions name only the bucket ARN and object actions only
// object ARNs under it. ListBucket carries no prefix condition, so a GET of
// a missing key answers 404 rather than 403. The secrets-key object may be
// created only by a request carrying If-None-Match: *, so the first writer
// wins and nothing overwrites it. No DeleteObjectVersion: lease release
// deletes a bare key, and destructive version paths stay refused. No
// ListBucketMultipartUploads either: S3 has no prefix condition key for it,
// so it could only be granted bucket-wide, and nothing in the platform lists
// uploads (a box aborts and lists the parts of its own uploads). The final
// Deny keeps every other bucket out of reach even if some resource policy
// elsewhere would allow it.
func fleetDataPolicy(bucketARN string) (string, error) {
	if !bucketARNRE.MatchString(bucketARN) {
		return "", errors.New("awsmanaged: fleet bucket ARN is invalid")
	}
	objects := func(prefixes ...string) stringSet {
		var out stringSet
		for _, p := range prefixes {
			out = append(out, bucketARN+"/"+p)
		}
		return out
	}
	versionPrefixes := append(append(stringSet{}, fleetDataPrefixes...), fleetProbePrefix, fleetSecretsKeyObject)
	doc := policyDoc{Version: "2012-10-17", Statement: []policyStatement{
		{Sid: "Bucket", Effect: "Allow", Action: stringSet{"s3:GetBucketLocation", "s3:ListBucket"}, Resource: stringSet{bucketARN}},
		{Sid: "Versions", Effect: "Allow", Action: stringSet{"s3:ListBucketVersions"}, Resource: stringSet{bucketARN},
			Condition: map[string]map[string]stringSet{"StringLike": {"s3:prefix": versionPrefixes}}},
		{Sid: "Data", Effect: "Allow", Action: stringSet{
			"s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:GetObjectVersion",
			"s3:AbortMultipartUpload", "s3:ListMultipartUploadParts",
		}, Resource: objects(fleetDataPrefixes...)},
		{Sid: "Probes", Effect: "Allow", Action: stringSet{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"}, Resource: objects(fleetProbePrefix)},
		{Sid: "KeyRead", Effect: "Allow", Action: stringSet{"s3:GetObject"}, Resource: objects(fleetSecretsKeyObject)},
		{Sid: "KeyCreate", Effect: "Allow", Action: stringSet{"s3:PutObject"}, Resource: objects(fleetSecretsKeyObject),
			Condition: map[string]map[string]stringSet{"StringEquals": {"s3:if-none-match": {"*"}}}},
		{Sid: "OnlyThisBucket", Effect: "Deny", Action: stringSet{"s3:*"}, NotResource: stringSet{bucketARN, bucketARN + "/*"}},
	}}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return "", errors.New("awsmanaged: encode fleet data policy")
	}
	out := strings.TrimSuffix(b.String(), "\n")
	if len(out) > maxInlinePolicy {
		return "", errors.New("awsmanaged: fleet data policy is too long")
	}
	return out, nil
}

// canonicalPolicy decodes an IAM policy document strictly (an unknown field
// such as Principal or NotAction is an error, never silently dropped) and
// returns it with every set sorted and statements ordered by Sid, so two
// documents IAM evaluates identically compare equal.
func canonicalPolicy(doc string) (policyDoc, error) {
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.DisallowUnknownFields()
	var p policyDoc
	if err := dec.Decode(&p); err != nil {
		return policyDoc{}, errors.New("awsmanaged: policy document is not a recognised shape")
	}
	if dec.More() {
		return policyDoc{}, errors.New("awsmanaged: policy document has trailing data")
	}
	seen := map[string]bool{}
	for i := range p.Statement {
		st := &p.Statement[i]
		if st.Sid == "" || seen[st.Sid] {
			return policyDoc{}, errors.New("awsmanaged: policy statements need distinct Sids")
		}
		seen[st.Sid] = true
		for _, set := range []stringSet{st.Action, st.Resource, st.NotResource} {
			sort.Strings(set)
		}
		for _, keys := range st.Condition {
			for _, set := range keys {
				sort.Strings(set)
			}
		}
	}
	sort.Slice(p.Statement, func(i, j int) bool { return p.Statement[i].Sid < p.Statement[j].Sid })
	return p, nil
}

// samePolicy reports whether got is structurally want.
func samePolicy(got, want string) bool {
	g, err := canonicalPolicy(got)
	if err != nil {
		return false
	}
	w, err := canonicalPolicy(want)
	if err != nil {
		return false
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	return bytes.Equal(gb, wb)
}
