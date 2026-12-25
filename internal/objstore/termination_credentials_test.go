package objstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTerminationProofCredentials(t *testing.T) {
	// CopyObject and multipart completion authorize the destination through
	// PutObject too. The inline policy must refuse it even if the deployment's
	// store prefix causes the permissions boundary to match the data bucket.
	const proof = "arn:aws:s3:::regional-data/control/terminations/v1/111122223333/eu-west-1/i-1123456789abcdef0/digest.json"
	for _, deny := range []bool{false, true} {
		var p policyDocument
		// The store user's policy, and the writer's (writecred.go), which
		// must not reach the proof either.
		doc := storePolicyJSON("arn:aws:s3:::tenant-store", nil, map[bool]DenyMode{true: DenyWrites}[deny])
		if deny {
			rb := time.Now()
			doc = writerPolicyJSON("arn:aws:s3:::tenant-store", DenyWrites, &WriteCredentials{RevokedBefore: &rb})
		}
		if err := json.Unmarshal([]byte(doc), &p); err != nil {
			t.Fatal(err)
		}
		for _, op := range []string{"s3:PutObject", "s3:GetObject", "s3:DeleteObject", "s3:PutObjectTagging", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"} {
			allowed := false
			for _, s := range p.Statement {
				if s.Effect != "Allow" {
					continue
				}
				action := false
				for _, a := range s.Action {
					if a == op || a == "s3:*" || a == "*" {
						action = true
					}
				}
				resource, _ := filepath.Match(s.Resource, proof)
				if strings.HasSuffix(s.Resource, "/*") {
					resource = strings.HasPrefix(proof, strings.TrimSuffix(s.Resource, "*"))
				}
				allowed = allowed || (action && resource)
			}
			if allowed {
				t.Fatalf("store/app credential permits %s on proof", op)
			}
		}
	}
	raw, err := os.ReadFile("../../infra/modules/region-host/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	tf := string(raw)
	start := strings.Index(tf, `resource "aws_iam_policy" "store_user_boundary"`)
	end := strings.Index(tf[start:], `resource "aws_iam_role_policy" "host_store"`)
	if start < 0 || end < 0 {
		t.Fatal("boundary missing")
	}
	boundary := tf[start : start+end]
	// The store boundary is the store statements (with a store prefix) and
	// the managed fleet statements (only while fleet users may still be
	// bound to it, managed_fleets_legacy_boundary), nothing else.
	if !strings.Contains(boundary, "Statement = concat(\n      [for st in local.store_boundary_statements : st if var.store_bucket_prefix != \"\"],\n      [for st in local.store_writer_boundary_statements : st if var.store_bucket_prefix != \"\" && var.store_write_credentials],\n      [for st in local.managed_boundary_statements : st if local.managed_legacy_boundary],\n    )") {
		t.Fatal("store boundary changed; re-evaluate intersection")
	}
	// The writer's statements name STS session names only, never S3.
	if got := boundaryResources(t, tf, "  store_writer_boundary_statements = ["); !slices.Equal(got, []string{
		`Resource = "arn:aws:sts::${data.aws_caller_identity.current.account_id}:federated-user/carlos-write-*"`,
	}) {
		t.Fatalf("store writer boundary changed; re-evaluate intersection: %q", got)
	}
	// Store statements stay bounded by store_bucket_prefix.
	if got := boundaryResources(t, tf, "  store_boundary_statements = ["); !slices.Equal(got, []string{
		`Resource = "arn:aws:s3:::${var.store_bucket_prefix}*"`,
		`Resource = "arn:aws:s3:::${var.store_bucket_prefix}*/*"`,
	}) {
		t.Fatalf("store boundary changed; re-evaluate intersection: %q", got)
	}
	// Fleet statements stay bounded by managed_fleet_bucket_prefix, on fleet
	// object prefixes that do not include control/terminations/.
	fleet, err := os.ReadFile("../../infra/modules/region-host/managed_fleets.tf")
	if err != nil {
		t.Fatal(err)
	}
	mf := string(fleet)
	// The fleet user boundary is the managed fleet statements, with the
	// bucket named by the user's own name, and nothing else.
	fstart := strings.Index(mf, `resource "aws_iam_policy" "managed_fleet_user_boundary" {`)
	if fstart < 0 {
		t.Fatal("fleet user boundary missing")
	}
	fend := strings.Index(mf[fstart:], "\n}\n")
	if fend < 0 || !strings.Contains(mf[fstart:fstart+fend], "    Statement = local.managed_user_boundary_statements\n") {
		t.Fatal("fleet user boundary changed; re-evaluate intersection")
	}
	for _, pin := range []string{
		`managed_bucket_arn    = "arn:aws:s3:::${var.managed_fleet_bucket_prefix}*"`,
		`managed_data_prefixes  = ["instances/*", "moves/*", "move-snapshots/*"]`,
		`managed_probe_prefix   = "_carlos/probes/*"`,
		`managed_secrets_object = "system/fleet-secrets-key.json"`,
		`managed_user_bucket_arn = "arn:aws:s3:::${var.managed_fleet_bucket_prefix}$${aws:username}"`,
		`managed_user_boundary_statements = jsondecode(replace(jsonencode(local.managed_boundary_statements), local.managed_bucket_arn, local.managed_user_bucket_arn))`,
	} {
		if !strings.Contains(mf, pin) {
			t.Fatalf("fleet boundary changed; re-evaluate intersection: %s", pin)
		}
	}
	if got := boundaryResources(t, mf, "  managed_boundary_statements = ["); !slices.Equal(got, []string{
		`Resource = [local.managed_bucket_arn]`,
		`Resource  = [local.managed_bucket_arn]`,
		`Resource = [for p in local.managed_data_prefixes : "${local.managed_bucket_arn}/${p}"]`,
		`Resource = ["${local.managed_bucket_arn}/${local.managed_probe_prefix}"]`,
		`Resource = ["${local.managed_bucket_arn}/${local.managed_secrets_object}"]`,
		`Resource  = ["${local.managed_bucket_arn}/${local.managed_secrets_object}"]`,
	}) {
		t.Fatalf("fleet boundary changed; re-evaluate intersection: %q", got)
	}
	// And a managed prefix may not cover the deployment, data or staging
	// buckets, nor overlap the store prefix.
	vars, err := os.ReadFile("../../infra/modules/region-host/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	for _, pin := range []string{
		"for arn in concat([var.deployment_bucket_arn, var.data_bucket_arn], var.sibling_staging_arns) :\n      startswith(trimprefix(arn, \"arn:aws:s3:::\"), var.managed_fleet_bucket_prefix)",
		"startswith(var.store_bucket_prefix, var.managed_fleet_bucket_prefix) ||\n      startswith(var.managed_fleet_bucket_prefix, var.store_bucket_prefix)",
	} {
		if !strings.Contains(string(vars), pin) {
			t.Fatalf("fleet prefix validation changed; re-evaluate intersection: %s", pin)
		}
	}
	// Every boundary-relevant expression, as whole text: an added statement,
	// a NotResource or a new Action changes a digest even when every line
	// checked above is still there.
	got, err := terminationBoundaryDigests(tf, mf, string(vars))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range terminationBoundaryWant {
		if got[name] != want {
			t.Errorf("%s changed (digest %s): re-evaluate the termination-proof intersection, then update terminationBoundaryWant", name, got[name])
		}
	}
	// The box's own data-bucket object grant covers the proof and its locks.
	if !strings.Contains(tf, `Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]`+"\n        Resource = [\n          \"${var.deployment_bucket_arn}/*\",\n          \"${var.data_bucket_arn}/*\",") {
		t.Fatal("trusted box data grant changed")
	}
}

// boundaryResources returns the trimmed Resource lines of the HCL list that
// opens with the line open and closes at the next line "  ]".
func boundaryResources(t *testing.T, tf, open string) []string {
	t.Helper()
	start := strings.Index(tf, open+"\n")
	if start < 0 {
		t.Fatalf("missing %s", open)
	}
	end := strings.Index(tf[start:], "\n  ]\n")
	if end < 0 {
		t.Fatalf("unterminated %s", open)
	}
	var out []string
	for _, line := range strings.Split(tf[start:start+end], "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "Resource") {
			out = append(out, line)
		}
	}
	return out
}

// terminationBoundaryWant is each boundary-relevant block's digest, over its
// text with whitespace runs collapsed. Change one only after re-evaluating
// that no store, app or fleet credential reaches the termination proof.
//
// Re-pinned for store write credentials (2026-11-25): the store statements
// add the multipart pair under store_write_credentials as well as
// store_conversion (uploads in progress on the user's one bucket, as
// before), and the boundary adds store_writer_boundary_statements, which
// name STS session names only. A writer's inline policy names its store's
// one bucket (TestTerminationProofCredentials checks it).
//
// Re-pinned for the fleet user boundary (managed fleets 2c-lite Task 10,
// 2026-11-29): fleet users get their own policy,
// aws_iam_policy.managed_fleet_user_boundary, now pinned here too, whose
// Statement was managed_boundary_statements and nothing else (fleet-prefix
// buckets; objects under instances/, moves/, move-snapshots/,
// _carlos/probes/ and system/fleet-secrets-key.json). The store boundary
// keeps those same statements only while managed_fleets_legacy_boundary is
// true, and its count follows that switch instead of managed_fleets_enabled.
// No statement changed, and the prefix validations still keep the fleet
// prefix off the deployment, data and sibling buckets, so neither boundary
// reaches control/terminations/.
//
// Re-pinned for one bucket per fleet user (#2039 item 6, 2026-12-24): the
// fleet user boundary's Statement is managed_user_boundary_statements, the
// same list with the bucket named by the prefix and ${aws:username} instead
// of the prefix and a wildcard. A user name holds no "/" and no wildcard, so
// every resource is one the wildcard already matched. managed_boundary_statements
// and the store boundary did not change.
var terminationBoundaryWant = map[string]string{
	"store boundary policy":                     "a96180e5604c0913fa1ab4bd24a0295c9d82fa5d10fcd5cedb28c1bf1422aee8",
	"store boundary statements":                 "aebfa6af9d9d687802acaaa059e7cb4906001ff2f6f64d642a9d7d0812e4cabf",
	"fleet boundary statements":                 "9f1f81aaff4e195096dae1b1c086d180071d43c76ef8750b684ea88da862b4c5",
	"fleet user boundary policy":                "5e329c012c300b54eb1bcf80dd1b526fb1e49772e4aad0c33ef79623abd137ca",
	"fleet bucket local":                        "2825c8094b6fb80aa0a25683134a22a5efb59a1a02227f528dba9a9ecdb15197",
	"fleet user bucket local":                   "173f88e4d531ebceb9e07d01df0eb47dbbf95e12a14d3e054335ddfddca7c63f",
	"fleet user boundary statements":            "5280f56431184d55c15d9d37ab48a22a99b40db6e3f29fd554f7e13d50443498",
	"fleet object locals":                       "db659c3347257caaec610263af06c2126ce8a9b3e96f7c4e88ede9518a2ec6c7",
	"fleet prefix coverage validation":          "4d1ac1b667f57c84cfedf0d01dbe2ebf6648b179be911d1a26e94638d5c8adb6",
	"fleet and store prefix overlap validation": "b56a6c3e3f3d42f3bcde8697074d30789ae8f6e299c7823a98a36c7c22401ed8",
}

// terminationBoundaryDigests extracts the boundary policy, both statement
// lists, the fleet resource locals and the two prefix validations.
func terminationBoundaryDigests(mainTF, fleetTF, varsTF string) (map[string]string, error) {
	span := func(text, open, close string) (string, error) {
		i := strings.Index(text, open)
		if i < 0 {
			return "", fmt.Errorf("missing %q", open)
		}
		j := strings.Index(text[i:], close)
		if j < 0 {
			return "", fmt.Errorf("unterminated %q", open)
		}
		return text[i : i+j+len(close)], nil
	}
	validation := func(pin string) (string, error) {
		k := strings.Index(varsTF, pin)
		if k < 0 {
			return "", fmt.Errorf("missing validation %q", pin)
		}
		// The condition only: its error message is copy, not policy.
		i := strings.LastIndex(varsTF[:k], "    condition")
		j := strings.Index(varsTF[k:], "\n    error_message")
		if i < 0 || j < 0 {
			return "", fmt.Errorf("unterminated validation %q", pin)
		}
		return varsTF[i : k+j], nil
	}
	blocks := map[string]func() (string, error){
		"store boundary policy": func() (string, error) {
			return span(mainTF, `resource "aws_iam_policy" "store_user_boundary"`, `resource "aws_iam_role_policy" "host_store"`)
		},
		"store boundary statements": func() (string, error) { return span(mainTF, "  store_boundary_statements = [\n", "\n  ]\n") },
		"fleet boundary statements": func() (string, error) { return span(fleetTF, "  managed_boundary_statements = [\n", "\n  ]\n") },
		"fleet user boundary policy": func() (string, error) {
			return span(fleetTF, `resource "aws_iam_policy" "managed_fleet_user_boundary" {`, "\n}\n")
		},
		"fleet bucket local":             func() (string, error) { return span(fleetTF, "  managed_bucket_arn ", "\n") },
		"fleet user bucket local":        func() (string, error) { return span(fleetTF, "  managed_user_bucket_arn ", "\n") },
		"fleet user boundary statements": func() (string, error) { return span(fleetTF, "  managed_user_boundary_statements ", "\n") },
		"fleet object locals": func() (string, error) {
			return span(fleetTF, "  managed_data_prefixes ", "\n  managed_secrets_object = \"system/fleet-secrets-key.json\"\n")
		},
		"fleet prefix coverage validation": func() (string, error) {
			return validation("startswith(trimprefix(arn, \"arn:aws:s3:::\"), var.managed_fleet_bucket_prefix)")
		},
		"fleet and store prefix overlap validation": func() (string, error) {
			return validation("startswith(var.store_bucket_prefix, var.managed_fleet_bucket_prefix) ||")
		},
	}
	out := map[string]string{}
	for name, extract := range blocks {
		text, err := extract()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		sum := sha256.Sum256([]byte(strings.Join(strings.Fields(text), " ")))
		out[name] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

// TestTerminationBoundaryDigestsTrip: a statement added to either list,
// whether it names a Resource or a NotResource, changes a pinned digest.
func TestTerminationBoundaryDigestsTrip(t *testing.T) {
	read := func(name string) string {
		raw, err := os.ReadFile("../../infra/modules/region-host/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	mainTF, fleetTF, varsTF := read("main.tf"), read("managed_fleets.tf"), read("variables.tf")
	base, err := terminationBoundaryDigests(mainTF, fleetTF, varsTF)
	if err != nil {
		t.Fatal(err)
	}
	added := map[string]string{
		"NotResource": "    {\n      Effect      = \"Allow\"\n      Action      = [\"s3:GetObject\", \"s3:PutObject\", \"s3:DeleteObject\"]\n      NotResource = \"arn:aws:s3:::excluded-unrelated-bucket/*\"\n    },\n",
		"Resource":    "    {\n      Effect   = \"Allow\"\n      Action   = [\"s3:GetObject\"]\n      Resource = \"arn:aws:s3:::*/*\"\n    },\n",
	}
	for kind, statement := range added {
		for _, list := range []string{"store", "fleet"} {
			m, f := mainTF, fleetTF
			if list == "store" {
				m = strings.Replace(m, "  store_boundary_statements = [\n", "  store_boundary_statements = [\n"+statement, 1)
			} else {
				f = strings.Replace(f, "  managed_boundary_statements = [\n", "  managed_boundary_statements = [\n"+statement, 1)
			}
			got, err := terminationBoundaryDigests(m, f, varsTF)
			if err != nil {
				t.Fatal(err)
			}
			if got[list+" boundary statements"] == base[list+" boundary statements"] {
				t.Fatalf("added %s statement in the %s list kept its digest", kind, list)
			}
		}
	}
}
