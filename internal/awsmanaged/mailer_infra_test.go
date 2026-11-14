package awsmanaged

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The box-local mailer's IAM (infra/modules/region-host/mailer.tf; platform
// mail submission plan, Task 8), checked across every .tf file of the
// module, which a tofu test cannot enumerate:
//   - no aws_iam_access_key resource anywhere: the mailer's key is created
//     by the operator and never enters tofu state;
//   - ses:SendRawEmail is granted only in mailer.tf, and mailer.tf attaches
//     nothing to a role: the host role gains nothing (design decision 2);
//   - mailer.tf grants no s3:ListBucket, no write and no IAM action.
func TestMailerInfraGrantsOnlyTheUser(t *testing.T) {
	dir := filepath.Join("..", "..", "infra", "modules", "region-host")
	files, err := filepath.Glob(filepath.Join(dir, "*.tf"))
	if err != nil || len(files) < 5 {
		t.Fatalf("module files: %v %v", files, err)
	}
	accessKey := regexp.MustCompile(`resource\s+"aws_iam_access_key"`)
	sawMailer := false
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		if accessKey.MatchString(src) {
			t.Errorf("%s declares an aws_iam_access_key: a key would sit in tofu state", f)
		}
		if filepath.Base(f) != "mailer.tf" {
			if strings.Contains(src, "ses:SendRawEmail") {
				t.Errorf("%s grants ses:SendRawEmail; only the mailer's user may", f)
			}
			continue
		}
		sawMailer = true
		for _, never := range []string{"aws_iam_role_policy", "aws_iam_role_policy_attachment", "aws_iam_policy_attachment",
			`"s3:ListBucket"`, `"s3:Put`, `"s3:Delete`, `"s3:*"`, `"iam:`, `"ses:SendEmail"`, `"ses:*"`, `"*"`} {
			if strings.Contains(src, never) {
				t.Errorf("mailer.tf contains %s", never)
			}
		}
		for _, want := range []string{`path  = "/carlos-mailer/"`, `"carlos-mailer-${data.aws_region.current.region}"`, `Action = ["ses:SendRawEmail"]`, `Action = ["s3:GetObject"]`} {
			if !strings.Contains(src, want) {
				t.Errorf("mailer.tf lacks %s", want)
			}
		}
		// The resource strings, exactly (review P2-2): CI does not run the
		// module's tofu tests, so a widened pattern (the whole bucket, any
		// region) must fail here. Every quoted ARN in the file must be one
		// of these, and each must be present.
		resources := []string{
			`"arn:aws:ses:${var.mailer.ses_region}:${var.mailer.ses_account_id}:identity/*"`,
			`"arn:aws:ses:${var.mailer.ses_region}:${var.mailer.ses_account_id}:configuration-set/carlos-*"`,
			`"arn:aws:ses:${var.mailer.ses_region}:${var.mailer.ses_account_id}:tenant/carlos-*/*"`,
			`"${var.deployment_bucket_arn}/apps/*/*/email/senders/*"`,
			`"${var.deployment_bucket_arn}/apps/*/*/instances/*"`,
			`"${var.deployment_bucket_arn}/accounts/*/email/domains/*"`,
		}
		for _, r := range resources {
			if strings.Count(src, r) != 1 {
				t.Errorf("mailer.tf grants %s %d times, want once", r, strings.Count(src, r))
			}
		}
		quoted := regexp.MustCompile(`"(arn:aws:ses:[^"]*|\$\{var\.deployment_bucket_arn\}[^"]*)"`)
		for _, m := range quoted.FindAllString(src, -1) {
			if !slices.Contains(resources, m) {
				t.Errorf("mailer.tf grants an unpinned resource %s", m)
			}
		}
	}
	if !sawMailer {
		t.Fatal("no mailer.tf in the module")
	}
}
