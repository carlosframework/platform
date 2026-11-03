package objstore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTerminationProofCredentials(t *testing.T) {
	// CopyObject and multipart completion authorize the destination through
	// PutObject too. The inline policy must refuse it even if the deployment's
	// store prefix causes the permissions boundary to match the data bucket.
	const proof = "arn:aws:s3:::regional-data/control/terminations/v1/111122223333/eu-west-1/i-1123456789abcdef0/digest.json"
	for _, deny := range []bool{false, true} {
		var p policyDocument
		if err := json.Unmarshal([]byte(storePolicyJSON("arn:aws:s3:::tenant-store", nil, deny)), &p); err != nil {
			t.Fatal(err)
		}
		for _, op := range []string{"s3:PutObject", "s3:GetObject", "s3:DeleteObject", "s3:PutObjectTagging"} {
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
	if !strings.Contains(boundary, `Resource = "arn:aws:s3:::${var.store_bucket_prefix}*/*"`) {
		t.Fatal("store boundary changed; re-evaluate intersection")
	}
	// The box's own data-bucket object grant covers the proof and its locks.
	if !strings.Contains(tf, `Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]`+"\n        Resource = [\n          \"${var.deployment_bucket_arn}/*\",\n          \"${var.data_bucket_arn}/*\",") {
		t.Fatal("trusted box data grant changed")
	}
}
