package awsmanaged

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/objstore"
)

// The rendered region-host IAM for managed fleets (infra/modules/region-host
// managed_fleets.tf). The module's tofu test compares its actual plan output
// with these same fixtures (ledger ruling P4); this test pins their shape.
// It is structural: exact sets, ARN classes, required conditions and the
// boundary as a username substitution of the fleet-data policy. It does not
// evaluate IAM and says nothing about live authorization.

const (
	infraAccount     = "123456789012"
	infraDeployment  = "production"
	infraPrefix      = "carlos-fleet-"
	infraUserPath    = "/carlos-managed-fleet/"
	infraBoundaryARN = "arn:aws:iam::123456789012:policy/carlos-test-host-managed-fleet-boundary"
	infraFleetBucket = "arn:aws:s3:::carlos-fleet-*"
	infraUserBucket  = "arn:aws:s3:::carlos-fleet-${aws:username}"
	infraFleetUsers  = "arn:aws:iam::123456789012:user/carlos-managed-fleet/*"
)

type infraRegion struct {
	image                   string
	subnets, groups, iTypes []string
}

// The tofu test's managed_fleets_regions, sorted as the module renders them.
var infraRegions = map[string]infraRegion{
	"eu-west-1": {image: "ami-0123456789abcdef0", subnets: []string{"subnet-0123456789abcdef0", "subnet-0123456789abcdef1"},
		groups: []string{"sg-0123456789abcdef0"}, iTypes: []string{"t4g.medium", "t4g.small"}},
	"us-east-1": {image: "ami-0fedcba9876543210", subnets: []string{"subnet-0fedcba9876543210"},
		groups: []string{"sg-0fedcba9876543210"}, iTypes: []string{"m7g.large"}},
}

// The deployment and data buckets of the tofu test.
var infraProtected = []string{"arn:aws:s3:::carlos-test-platform", "arn:aws:s3:::carlos-test-ie"}

// A region host carries deployment and region only (group.tf group_tags);
// TestAWSComputeManagedTags shows ListDeployment drops it.
var infraRegionHostTags = map[string]string{"carlos:deployment": infraDeployment, "carlos:region": "ie"}

var infraIdentityTags = []string{tagDeployment, tagFleet, tagLabel, tagOperation}

// IAM actions the console grant must never hold (Fable F11). UpdateUser
// renames a user, and a user's name is what its boundary opens.
var infraForbiddenIAM = regexp.MustCompile(`^iam:(CreatePolicyVersion|SetDefaultPolicyVersion|Attach.*|Put.*PermissionsBoundary|PutRolePolicy|PassRole|TagUser|UpdateUser)$`)

type infraValues []string

func (v *infraValues) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*v = infraValues{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*v = many
	return nil
}

type infraStatement struct {
	Sid       string                            `json:"Sid"`
	Effect    string                            `json:"Effect"`
	Action    infraValues                       `json:"Action"`
	Resource  infraValues                       `json:"Resource"`
	Condition map[string]map[string]infraValues `json:"Condition"`
}

type infraDoc struct {
	Version   string           `json:"Version"`
	Statement []infraStatement `json:"Statement"`
}

// loadInfraDoc decodes a fixture strictly: NotAction, NotResource or
// Principal in a host or boundary document is a shape this test refuses.
func loadInfraDoc(t *testing.T, name string) infraDoc {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var d infraDoc
	if err := dec.Decode(&d); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if d.Version != "2012-10-17" || len(d.Statement) == 0 {
		t.Fatalf("%s: version %q, %d statements", name, d.Version, len(d.Statement))
	}
	seen := map[string]bool{}
	for _, st := range d.Statement {
		if !regexp.MustCompile(`^[A-Za-z0-9]+$`).MatchString(st.Sid) || seen[st.Sid] {
			t.Fatalf("%s: Sid %q missing, invalid or repeated", name, st.Sid)
		}
		seen[st.Sid] = true
		if st.Effect != "Allow" && st.Effect != "Deny" || len(st.Action) == 0 || len(st.Resource) == 0 {
			t.Fatalf("%s: statement %s is incomplete", name, st.Sid)
		}
	}
	return d
}

func sortedCopy(v []string) []string {
	out := slices.Clone(v)
	sort.Strings(out)
	return out
}

func sameValues(a, b []string) bool { return slices.Equal(sortedCopy(a), sortedCopy(b)) }

func infraRegionNames() []string {
	var out []string
	for r := range infraRegions {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// conditionKeys lists a statement's condition keys, reducing tag keys to
// their family (aws:RequestTag/carlos:fleet -> aws:RequestTag/).
func conditionKeys(st infraStatement) []string {
	var out []string
	for _, keys := range st.Condition {
		for k := range keys {
			for _, fam := range []string{"aws:RequestTag/", "aws:ResourceTag/"} {
				if strings.HasPrefix(k, fam) {
					k = fam
				}
			}
			out = append(out, k)
		}
	}
	return out
}

// The condition keys the EC2 service authorization reference lists for each
// resource type of the three actions, narrowed to the keys this grant could
// use. A key on a statement whose resource type lacks it is a fixture error:
// IAM would find it absent and refuse the launch, or ignore the bound.
var ec2ConditionKeys = map[string]map[string][]string{
	"ec2:RunInstances": {
		"image":             {"aws:ResourceTag/", "ec2:ImageID", "ec2:Owner", "ec2:Public", "ec2:Region"},
		"subnet":            {"aws:ResourceTag/", "ec2:SubnetID", "ec2:Vpc", "ec2:Region", "ec2:AvailabilityZone"},
		"security-group":    {"aws:ResourceTag/", "ec2:SecurityGroupID", "ec2:Vpc", "ec2:Region"},
		"network-interface": {"aws:RequestTag/", "aws:TagKeys", "ec2:Subnet", "ec2:Vpc", "ec2:AssociatePublicIpAddress", "ec2:Region"},
		"volume":            {"aws:RequestTag/", "aws:TagKeys", "ec2:Encrypted", "ec2:VolumeType", "ec2:VolumeSize", "ec2:Region"},
		"instance": {"aws:RequestTag/", "aws:TagKeys", "ec2:InstanceType", "ec2:InstanceProfile", "ec2:MetadataHttpTokens",
			"ec2:MetadataHttpPutResponseHopLimit", "ec2:MetadataHttpEndpoint", "ec2:Region"},
	},
	"ec2:CreateTags": {
		"instance": {"aws:RequestTag/", "aws:ResourceTag/", "aws:TagKeys", "ec2:CreateAction", "ec2:Region"},
		"volume":   {"aws:RequestTag/", "aws:ResourceTag/", "aws:TagKeys", "ec2:CreateAction", "ec2:Region"},
	},
	"ec2:TerminateInstances": {"instance": {"aws:ResourceTag/", "ec2:Region"}},
	"ec2:GetConsoleOutput":   {"instance": {"aws:ResourceTag/", "ec2:Region"}},
}

var (
	ec2ImageARN   = regexp.MustCompile(`^arn:aws:ec2:([a-z0-9-]+)::image/(.+)$`)
	ec2AccountARN = regexp.MustCompile(`^arn:aws:ec2:([a-z0-9-]+):([0-9]{12}):(instance|volume|network-interface|subnet|security-group)/(.+)$`)
)

// ec2Resource classifies an EC2 resource ARN and checks it against the
// configured regions, images, subnets and groups. Created resources must be
// a whole type in a configured region of this account; used resources must
// be exactly a configured one. An image ARN has no account field.
func ec2Resource(t *testing.T, sid, arn string) (kind, region string) {
	t.Helper()
	if m := ec2ImageARN.FindStringSubmatch(arn); m != nil {
		cfg, ok := infraRegions[m[1]]
		if !ok || m[2] != cfg.image {
			t.Errorf("%s: image %s is not the approved image of a configured region", sid, arn)
		}
		return "image", m[1]
	}
	m := ec2AccountARN.FindStringSubmatch(arn)
	if m == nil {
		t.Errorf("%s: %s is not a recognised EC2 resource ARN", sid, arn)
		return "", ""
	}
	cfg, ok := infraRegions[m[1]]
	if !ok || m[2] != infraAccount {
		t.Errorf("%s: %s is outside the configured regions or this account", sid, arn)
	}
	switch m[3] {
	case "subnet":
		if !slices.Contains(cfg.subnets, m[4]) {
			t.Errorf("%s: subnet %s is not approved in %s", sid, m[4], m[1])
		}
	case "security-group":
		if !slices.Contains(cfg.groups, m[4]) {
			t.Errorf("%s: security group %s is not approved in %s", sid, m[4], m[1])
		}
	default:
		if m[4] != "*" {
			t.Errorf("%s: created %s resources are named by type, got %s", sid, m[3], arn)
		}
	}
	return m[3], m[1]
}

func checkLaunchTags(t *testing.T, st infraStatement, keyFamily string) {
	t.Helper()
	if got := st.Condition["StringEquals"][keyFamily+tagDeployment]; !slices.Equal(got, []string{infraDeployment}) {
		t.Errorf("%s: %s%s is %v", st.Sid, keyFamily, tagDeployment, got)
	}
	for _, k := range infraIdentityTags[1:] {
		if got := st.Condition["StringLike"][keyFamily+k]; !slices.Equal(got, []string{"?*"}) {
			t.Errorf("%s: %s%s must be nonempty, got %v", st.Sid, keyFamily, k, got)
		}
	}
	if got := st.Condition["ForAllValues:StringEquals"]["aws:TagKeys"]; !sameValues(got, infraIdentityTags) {
		t.Errorf("%s: tag keys %v, want exactly the four identity keys", st.Sid, got)
	}
}

func TestManagedFleetRenderedPolicyIsolation(t *testing.T) {
	ctx := context.Background()

	// The fixture's inputs are a configuration the Task 4 adapter accepts,
	// and a fleet user and bucket it would make fall inside the grant.
	scfg := StorageConfig{Deployment: infraDeployment, AccountID: infraAccount, IAMRegion: "us-east-1",
		BucketPrefix: infraPrefix, UserPath: infraUserPath, BoundaryARN: infraBoundaryARN, Regions: infraRegionNames()}
	if err := validateStorageConfig(scfg); err != nil {
		t.Fatalf("fixture inputs are not a valid adapter configuration: %v", err)
	}
	if err := validateConfig(ComputeConfig{Deployment: infraDeployment, AccountID: infraAccount, Regions: infraRegionNames()}); err != nil {
		t.Fatalf("fixture inputs are not a valid compute configuration: %v", err)
	}
	bucketA, userA, err := fleetResourceNames(scfg, "shop")
	if err != nil {
		t.Fatal(err)
	}
	bucketB, _, err := fleetResourceNames(scfg, "shop-two")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix("arn:aws:s3:::"+bucketA, strings.TrimSuffix(infraFleetBucket, "*")) ||
		!strings.HasPrefix("arn:aws:iam::"+infraAccount+":user"+infraUserPath+userA, strings.TrimSuffix(infraFleetUsers, "*")) {
		t.Fatalf("fleet bucket %s or user %s falls outside the grant", bucketA, userA)
	}
	for _, p := range infraProtected {
		if strings.HasPrefix(p, strings.TrimSuffix(infraFleetBucket, "*")) {
			t.Fatalf("protected bucket %s matches the fleet prefix", p)
		}
	}

	t.Run("console grant", func(t *testing.T) {
		doc := loadInfraDoc(t, "managed-console-policy.json")
		wantAllow := []string{
			"ec2:DescribeImages", "ec2:DescribeInstances", "ec2:RunInstances", "ec2:CreateTags",
			"ec2:TerminateInstances", "ec2:GetConsoleOutput",
			"s3:CreateBucket", "s3:TagResource", "s3:GetBucketLocation", "s3:GetBucketTagging",
			"s3:GetBucketVersioning", "s3:PutBucketVersioning", "s3:GetEncryptionConfiguration",
			"s3:PutEncryptionConfiguration", "s3:GetBucketPublicAccessBlock", "s3:PutBucketPublicAccessBlock",
			"s3:GetLifecycleConfiguration", "s3:PutLifecycleConfiguration",
			"iam:CreateUser", "iam:PutUserPolicy", "iam:GetUser", "iam:GetUserPolicy", "iam:ListUserPolicies",
			"iam:ListAttachedUserPolicies", "iam:ListGroupsForUser", "iam:ListAccessKeys", "iam:CreateAccessKey",
			"iam:DeleteAccessKey", "iam:DeleteUser",
		}
		allow := map[string]bool{}
		covered := map[string]map[string]bool{} // region -> RunInstances resource kinds
		var denies []infraStatement
		for _, st := range doc.Statement {
			if st.Effect == "Deny" {
				denies = append(denies, st)
				continue
			}
			for _, a := range st.Action {
				if strings.ContainsAny(a, "*?") {
					t.Errorf("%s: wildcard action %s", st.Sid, a)
				}
				allow[a] = true
			}
			service := strings.SplitN(st.Action[0], ":", 2)[0]
			for _, a := range st.Action {
				if !strings.HasPrefix(a, service+":") {
					t.Errorf("%s mixes services", st.Sid)
				}
			}
			switch service {
			case "ec2":
				checkEC2Statement(t, st, covered)
			case "s3":
				if !slices.Equal(st.Resource, []string{infraFleetBucket}) || st.Condition != nil {
					t.Errorf("%s: S3 bucket actions must name exactly %s, got %v", st.Sid, infraFleetBucket, st.Resource)
				}
			case "iam":
				if !slices.Equal(st.Resource, []string{infraFleetUsers}) {
					t.Errorf("%s: IAM actions must name exactly %s, got %v", st.Sid, infraFleetUsers, st.Resource)
				}
				escalates := slices.Contains(st.Action, "iam:CreateUser") || slices.Contains(st.Action, "iam:PutUserPolicy")
				bounded := len(st.Condition) == 1 && len(st.Condition["StringEquals"]) == 1 &&
					slices.Equal(st.Condition["StringEquals"]["iam:PermissionsBoundary"], []string{infraBoundaryARN})
				if escalates != bounded || !escalates && st.Condition != nil {
					t.Errorf("%s: CreateUser and PutUserPolicy, and only they, need the exact boundary: %v", st.Sid, st.Condition)
				}
				if escalates && !sameValues(st.Action, []string{"iam:CreateUser", "iam:PutUserPolicy"}) {
					t.Errorf("%s: the boundary statement carries %v", st.Sid, st.Action)
				}
			default:
				t.Errorf("%s: service %s has no place in this grant", st.Sid, service)
			}
		}
		// Named on its own, beside the exact set: no action that could edit
		// a policy this role relies on, attach one, move a boundary, widen
		// the role itself or hand a role to a box, and no IAM wildcard that
		// could stand for one of them.
		for a := range allow {
			if infraForbiddenIAM.MatchString(a) || strings.HasPrefix(a, "iam:") && strings.Contains(a, "*") {
				t.Errorf("the console grant allows %s", a)
			}
		}
		var got []string
		for a := range allow {
			got = append(got, a)
		}
		if !sameValues(got, wantAllow) {
			t.Errorf("allowed actions\n got %v\nwant %v", sortedCopy(got), sortedCopy(wantAllow))
		}
		for _, region := range infraRegionNames() {
			for _, kind := range []string{"image", "subnet", "security-group", "network-interface", "volume", "instance"} {
				if !covered[region][kind] {
					t.Errorf("RunInstances in %s has no grant for %s", region, kind)
				}
			}
		}

		// Explicit Deny: every bucket write the grant allows, on the
		// deployment and data buckets, and nothing a read or a lease release
		// needs.
		var writes []string
		for a := range allow {
			if strings.HasPrefix(a, "s3:") && !strings.HasPrefix(a, "s3:Get") {
				writes = append(writes, a)
			}
		}
		if len(denies) != 1 {
			t.Fatalf("want one Deny, got %d", len(denies))
		}
		d := denies[0]
		if !sameValues(d.Action, writes) || !sameValues(d.Resource, infraProtected) || d.Condition != nil {
			t.Errorf("protected-bucket Deny is %+v, want %v on %v", d, sortedCopy(writes), infraProtected)
		}
	})

	t.Run("boundary covers exactly the fleet-data policy", func(t *testing.T) {
		boundary := loadInfraDoc(t, "managed-boundary-policy.json")
		inlineJSON, err := fleetDataPolicy("arn:aws:s3:::" + bucketA)
		if err != nil {
			t.Fatal(err)
		}
		inline, err := canonicalPolicy(inlineJSON)
		if err != nil {
			t.Fatal(err)
		}
		// Every Allow of the fleet user's inline policy, with its bucket
		// replaced by the prefix and ${aws:username}, is a boundary statement,
		// and the boundary has nothing else.
		bucket := "arn:aws:s3:::" + bucketA
		var want []infraStatement
		for _, st := range inline.Statement {
			if st.Effect != "Allow" {
				continue
			}
			sub := infraStatement{Sid: "Fleet" + st.Sid, Effect: "Allow", Action: infraValues(sortedCopy(st.Action))}
			if st.Sid == "Bucket" {
				sub.Sid = "FleetBucket"
			}
			for _, r := range st.Resource {
				sub.Resource = append(sub.Resource, strings.Replace(r, bucket, infraUserBucket, 1))
			}
			sub.Resource = infraValues(sortedCopy(sub.Resource))
			if st.Condition != nil {
				sub.Condition = map[string]map[string]infraValues{}
				for op, keys := range st.Condition {
					sub.Condition[op] = map[string]infraValues{}
					for k, v := range keys {
						sub.Condition[op][k] = infraValues(sortedCopy(v))
					}
				}
			}
			want = append(want, sub)
		}
		var have []infraStatement
		for _, st := range boundary.Statement {
			st.Action, st.Resource = sortedCopy(st.Action), sortedCopy(st.Resource)
			for _, keys := range st.Condition {
				for k, v := range keys {
					keys[k] = sortedCopy(v)
				}
			}
			have = append(have, st)
		}
		sort.Slice(want, func(i, j int) bool { return want[i].Sid < want[j].Sid })
		sort.Slice(have, func(i, j int) bool { return have[i].Sid < have[j].Sid })
		wb, _ := json.Marshal(want)
		hb, _ := json.Marshal(have)
		if !bytes.Equal(wb, hb) {
			t.Errorf("boundary fleet statements are not the inline policy over the user's own bucket\n got %s\nwant %s", hb, wb)
		}
		for _, st := range boundary.Statement {
			if st.Effect != "Allow" {
				t.Errorf("%s: the boundary is a ceiling; it holds no Deny", st.Sid)
			}
			for _, a := range st.Action {
				if strings.ContainsAny(a, "*?") || a == "s3:ListBucketMultipartUploads" || a == "s3:DeleteObjectVersion" {
					t.Errorf("%s: boundary allows %s", st.Sid, a)
				}
			}
			for _, r := range st.Resource {
				if rest, ok := strings.CutPrefix(r, infraUserBucket); !ok || rest != "" && rest[0] != '/' {
					t.Errorf("%s: boundary resource %s is not in the user's own bucket", st.Sid, r)
				}
			}
		}
	})

	t.Run("fleet data stays in its own bucket", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "fleet-data-policy.json"))
		if err != nil {
			t.Fatal(err)
		}
		fixture, err := fleetDataPolicy(fixtureBucketARN)
		if err != nil || !samePolicy(fixture, string(raw)) {
			t.Fatalf("fleet-data-policy.json no longer matches the renderer: %v", err)
		}
		a, b := "arn:aws:s3:::"+bucketA, "arn:aws:s3:::"+bucketB
		if a == b || strings.HasPrefix(b, a) || strings.HasPrefix(a, b) {
			t.Fatalf("two fleets share a bucket name space: %s %s", a, b)
		}
		docJSON, err := fleetDataPolicy(a)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := canonicalPolicy(docJSON)
		if err != nil {
			t.Fatal(err)
		}
		bucketLevel := map[string]bool{"s3:GetBucketLocation": true, "s3:ListBucket": true, "s3:ListBucketVersions": true}
		var denied int
		for _, st := range doc.Statement {
			if st.Effect == "Deny" {
				denied++
				// The exemption is exactly this bucket and its objects, and the
				// other fleet's name does not extend this one, so the Deny
				// covers it.
				if !sameValues(st.Action, []string{"s3:*"}) || !sameValues(st.NotResource, []string{a, a + "/*"}) || len(st.Resource) != 0 {
					t.Errorf("cross-bucket Deny is %+v", st)
				}
				continue
			}
			for _, act := range st.Action {
				for _, r := range st.Resource {
					switch {
					case bucketLevel[act] && r != a:
						t.Errorf("%s: bucket action %s on %s", st.Sid, act, r)
					case !bucketLevel[act] && !strings.HasPrefix(r, a+"/"):
						t.Errorf("%s: object action %s on %s", st.Sid, act, r)
					}
					if strings.HasPrefix(r, b) {
						t.Errorf("%s: names the other fleet's bucket", st.Sid)
					}
					// Copy sources are reads, copy destinations are puts: both
					// classes stay inside this bucket.
					if (act == "s3:GetObject" || act == "s3:GetObjectVersion" || act == "s3:PutObject") && !strings.HasPrefix(r, a+"/") {
						t.Errorf("%s: copy source or destination %s on %s", st.Sid, act, r)
					}
				}
			}
		}
		if denied != 1 {
			t.Errorf("want one cross-bucket Deny, got %d", denied)
		}
	})

	t.Run("app store inline policy carries no fleet power", func(t *testing.T) {
		p := objstore.NewMemProvisioner("eu-west-1")
		const appBucket = "arn:aws:s3:::carlos-store-test-0123"
		storeMultipart := map[string]bool{"s3:AbortMultipartUpload": true, "s3:ListMultipartUploadParts": true}
		for i, v := range []struct {
			deny *objstore.DenyTag
			mode objstore.DenyMode
		}{{nil, objstore.DenyNone}, {&objstore.DenyTag{Key: objstore.TagVerdict, Value: "infected"}, objstore.DenyNone}, {nil, objstore.DenyWrites}} {
			user := "store-user-" + string(rune('a'+i))
			if _, err := p.EnsureUser(ctx, user, "/carlos-store/", appBucket, v.deny, v.mode); err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Statement []struct {
					Effect   string
					Action   infraValues
					Resource infraValues
				}
			}
			if err := json.Unmarshal([]byte(p.PolicyFor(user)), &doc); err != nil {
				t.Fatal(err)
			}
			for _, st := range doc.Statement {
				for _, r := range st.Resource {
					if r != appBucket && r != appBucket+"/*" || strings.Contains(r, infraPrefix) {
						t.Errorf("app policy names %s", r)
					}
				}
				if st.Effect != "Allow" {
					continue
				}
				for _, act := range st.Action {
					// The store's own multipart cleanup (media conversion spec
					// §5.6) is the one multipart power an app holds: abandon an
					// upload and list its parts, on its own bucket's objects
					// only. Listing every upload in a bucket stays a fleet power.
					if storeMultipart[act] {
						if !slices.Equal(st.Resource, infraValues{appBucket + "/*"}) {
							t.Errorf("app policy allows %s on %v, want only %s/*", act, st.Resource, appBucket)
						}
						continue
					}
					if strings.Contains(act, "Version") || strings.Contains(act, "Multipart") || strings.ContainsAny(act, "*?") {
						t.Errorf("app policy allows %s", act)
					}
				}
			}
		}
	})
}

// TestManagedFleetBoundaryOneBucket: whatever a fleet user's own policy
// allows, its boundary holds it to its own bucket. The identity policy here
// is the worst mistake to make, every S3 action on every fleet bucket and no
// Deny. The legacy boundary, whose users' names give no bucket, lets the same
// policy into a second fleet's bucket, so the check can fail. Structural,
// like grants: not an IAM verdict.
func TestManagedFleetBoundaryOneBucket(t *testing.T) {
	scfg := StorageConfig{Deployment: infraDeployment, AccountID: infraAccount, IAMRegion: "us-east-1",
		BucketPrefix: infraPrefix, UserPath: infraUserPath, BoundaryARN: infraBoundaryARN, Regions: infraRegionNames()}
	bucketA, userA, err := fleetResourceNames(scfg, "shop")
	if err != nil {
		t.Fatal(err)
	}
	bucketB, _, err := fleetResourceNames(scfg, "shop-two")
	if err != nil {
		t.Fatal(err)
	}
	load := func(name string) policyDoc {
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		doc, err := canonicalPolicy(strings.ReplaceAll(string(raw), "${aws:username}", userA))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return doc
	}
	boundary, legacy := load("managed-boundary-policy.json"), load("managed-legacy-boundary-policy.json")
	identity := policyDoc{Version: "2012-10-17", Statement: []policyStatement{
		{Sid: "Wide", Effect: "Allow", Action: stringSet{"s3:*"}, Resource: stringSet{infraFleetBucket}}}}
	reach := func(ceiling policyDoc, action, arn string, ctx map[string]string) bool {
		return grants(identity, action, arn, ctx) && grants(ceiling, action, arn, ctx)
	}

	// One case per action and resource of the legacy boundary. The two
	// boundaries hold the same actions (boundary_names_one_bucket in the
	// module's tests).
	cases := 0
	for _, st := range legacy.Statement {
		ctx := map[string]string{}
		for _, keys := range st.Condition {
			for k, vals := range keys {
				ctx[k] = vals[0]
			}
		}
		for _, action := range st.Action {
			for _, r := range st.Resource {
				rest, ok := strings.CutPrefix(r, infraFleetBucket)
				if !ok {
					t.Fatalf("%s: legacy resource %s is not under the fleet prefix", st.Sid, r)
				}
				cases++
				object := strings.ReplaceAll(rest, "*", "h1/x")
				own, other := "arn:aws:s3:::"+bucketA+object, "arn:aws:s3:::"+bucketB+object
				if !reach(boundary, action, own, ctx) {
					t.Errorf("%s: %s is refused on the user's own %s", st.Sid, action, own)
				}
				if reach(boundary, action, other, ctx) {
					t.Errorf("%s: %s reaches another fleet's %s", st.Sid, action, other)
				}
				if !reach(legacy, action, other, ctx) {
					t.Errorf("%s: %s is refused on %s under the legacy boundary, so this case proves nothing", st.Sid, action, other)
				}
			}
		}
	}
	// Bucket 2, Versions 1, Data 6 actions on 3 prefixes, Probes 3, KeyRead 1,
	// KeyCreate 1.
	if cases != 26 {
		t.Errorf("%d cases, want 26", cases)
	}
}

// checkEC2Statement pins one EC2 Allow: every resource is configured, every
// condition key is one the resource types in the statement support, and the
// required bounds for that action and type are present.
func checkEC2Statement(t *testing.T, st infraStatement, covered map[string]map[string]bool) {
	t.Helper()
	if slices.Contains(st.Resource, "*") {
		if !sameValues(st.Action, []string{"ec2:DescribeImages", "ec2:DescribeInstances"}) || len(st.Resource) != 1 ||
			len(st.Condition) != 1 || len(st.Condition["StringEquals"]) != 1 ||
			!sameValues(st.Condition["StringEquals"]["aws:RequestedRegion"], infraRegionNames()) {
			t.Errorf("%s: Resource * is only for the two Describe calls, bound to the configured regions: %+v", st.Sid, st)
		}
		return
	}
	kinds := map[string]bool{}
	regions := map[string]bool{}
	for _, r := range st.Resource {
		kind, region := ec2Resource(t, st.Sid, r)
		kinds[kind] = true
		regions[region] = true
	}
	for _, act := range st.Action {
		table, ok := ec2ConditionKeys[act]
		if !ok {
			t.Errorf("%s: %s is not an EC2 action this grant expects", st.Sid, act)
			continue
		}
		for kind := range kinds {
			supported, ok := table[kind]
			if !ok {
				t.Errorf("%s: %s on a %s resource", st.Sid, act, kind)
				continue
			}
			for _, k := range conditionKeys(st) {
				if !slices.Contains(supported, k) {
					t.Errorf("%s: condition key %s is not supported for %s on %s", st.Sid, k, act, kind)
				}
			}
		}
	}
	switch {
	case slices.Equal(st.Action, []string{"ec2:RunInstances"}):
		if len(kinds) != 1 && !(len(kinds) == 2 && kinds["subnet"] && kinds["security-group"]) {
			t.Errorf("%s: one RunInstances statement per resource type (subnets with groups), got %v", st.Sid, kinds)
		}
		for region := range regions {
			if covered[region] == nil {
				covered[region] = map[string]bool{}
			}
			for kind := range kinds {
				covered[region][kind] = true
			}
		}
		switch {
		case kinds["instance"]:
			if len(regions) != 1 {
				t.Fatalf("%s: instance types are per region; one region per statement", st.Sid)
			}
			var region string
			for r := range regions {
				region = r
			}
			checkLaunchTags(t, st, "aws:RequestTag/")
			types := st.Condition["StringEquals"]["ec2:InstanceType"]
			if !sameValues(types, infraRegions[region].iTypes) {
				t.Errorf("%s: instance types %v, want %v", st.Sid, types, infraRegions[region].iTypes)
			}
			for _, it := range types {
				if !armTypeRE.MatchString(it) {
					t.Errorf("%s: %s is not an approved ARM type", st.Sid, it)
				}
			}
			if !slices.Equal(st.Condition["StringEquals"]["ec2:MetadataHttpTokens"], []string{"required"}) ||
				!slices.Equal(st.Condition["NumericEquals"]["ec2:MetadataHttpPutResponseHopLimit"], []string{"1"}) ||
				!slices.Equal(st.Condition["Null"]["ec2:InstanceProfile"], []string{"true"}) {
				t.Errorf("%s: launch needs IMDSv2, hop limit 1 and no instance profile: %v", st.Sid, st.Condition)
			}
		case kinds["volume"]:
			checkLaunchTags(t, st, "aws:RequestTag/")
		case kinds["network-interface"]:
			var want []string
			for _, r := range infraRegionNames() {
				for _, s := range infraRegions[r].subnets {
					want = append(want, "arn:aws:ec2:"+r+":"+infraAccount+":subnet/"+s)
				}
			}
			if len(st.Condition) != 1 || !sameValues(st.Condition["ArnEquals"]["ec2:Subnet"], want) {
				t.Errorf("%s: network interfaces must stay in approved subnets: %v", st.Sid, st.Condition)
			}
		default:
			if st.Condition != nil {
				t.Errorf("%s: image, subnet and group statements carry no condition", st.Sid)
			}
		}
	case slices.Equal(st.Action, []string{"ec2:CreateTags"}):
		// Which tags is the RunInstances instance and volume statements'
		// job (same request); this one only pins tagging to the launch.
		if len(st.Condition) != 1 || len(st.Condition["StringEquals"]) != 1 ||
			!slices.Equal(st.Condition["StringEquals"]["ec2:CreateAction"], []string{"RunInstances"}) ||
			kinds["image"] || kinds["subnet"] || kinds["security-group"] || kinds["network-interface"] {
			t.Errorf("%s: tags only at RunInstances, on instances and volumes: %+v", st.Sid, st)
		}
		if len(regions) != len(infraRegions) {
			t.Errorf("%s: launch tagging is needed in every configured region", st.Sid)
		}
	case sameValues(st.Action, []string{"ec2:GetConsoleOutput", "ec2:TerminateInstances"}):
		if len(kinds) != 1 || !kinds["instance"] || len(regions) != len(infraRegions) {
			t.Errorf("%s: terminate and console output name instances in every configured region", st.Sid)
		}
		if len(st.Condition) != 2 || len(st.Condition["StringEquals"]) != 1 ||
			!slices.Equal(st.Condition["StringEquals"]["aws:ResourceTag/"+tagDeployment], []string{infraDeployment}) {
			t.Errorf("%s: exact deployment tag required: %v", st.Sid, st.Condition)
		}
		null := st.Condition["Null"]
		var required []string
		for k, v := range null {
			if !slices.Equal(v, []string{"false"}) {
				t.Errorf("%s: Null %s = %v", st.Sid, k, v)
			}
			required = append(required, strings.TrimPrefix(k, "aws:ResourceTag/"))
		}
		if !sameValues(required, infraIdentityTags) {
			t.Errorf("%s: all four identity tags must be present, got %v", st.Sid, required)
		}
		missing := false
		for _, k := range required {
			if _, ok := infraRegionHostTags[k]; !ok {
				missing = true
			}
		}
		if !missing {
			t.Errorf("%s: a deployment+region region host carries every required tag", st.Sid)
		}
	default:
		t.Errorf("%s: unexpected EC2 action set %v", st.Sid, st.Action)
	}
}
