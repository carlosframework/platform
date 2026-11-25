package managedboot

import (
	"errors"
	"regexp"
	"strings"
)

// EnrolPath is the console's enrolment door, under the frozen origin.
const EnrolPath = "/api/fleet/enrol"

// EnrolRequest is the box's one trade: its token and what it found in /data.
// The console's managedEnrolRequest reads the same JSON.
type EnrolRequest struct {
	Token          string `json:"token"`
	DataDirEmpty   bool   `json:"data_dir_empty"`
	DataDirEntries int    `json:"data_dir_entries"`
}

// EnrolCredentials is the fleet user's access key: ID is the access-key ID
// and Secret the secret access key's UTF-8 bytes (base64 on the wire).
type EnrolCredentials struct {
	ID     string `json:"id"`
	Secret []byte `json:"secret"`
}

// EnrolReply is the console's managedEnrolReply as the box reads it.
type EnrolReply struct {
	Fleet        string           `json:"fleet"`
	Label        string           `json:"label"`
	TunnelURL    string           `json:"tunnel_url"`
	TunnelToken  string           `json:"tunnel_token"`
	Credentials  EnrolCredentials `json:"credentials"`
	Joining      bool             `json:"joining"`
	Bucket       string           `json:"bucket"`
	BucketRegion string           `json:"bucket_region"`
	Operation    string           `json:"op"`
}

var (
	bucketRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionRE      = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
	tunnelTokenRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
	accessKeyRE   = regexp.MustCompile(`^[A-Za-z0-9]{16,128}$`)
	secretKeyRE   = regexp.MustCompile(`^[A-Za-z0-9/+=]{16,128}$`)
	errReply      = errors.New("managedboot: the enrolment reply does not match this box")
)

// CheckReply holds a 200 reply to the box's frozen identity: the same fleet,
// label and operation, the frozen tunnel host, a joining box, and complete
// credentials and storage. The error never carries a reply value.
func CheckReply(in LaunchInput, r EnrolReply) error {
	switch {
	case r.Fleet != in.Fleet || r.Label != in.Label || r.Operation != in.Op:
		return errReply
	case r.TunnelURL != "https://"+in.Frozen.TunnelHost:
		return errReply
	case !r.Joining:
		return errReply
	case !tunnelTokenRE.MatchString(r.TunnelToken):
		return errReply
	case !accessKeyRE.MatchString(r.Credentials.ID) || !secretKeyRE.MatchString(string(r.Credentials.Secret)):
		return errReply
	case !bucketRE.MatchString(r.Bucket) || strings.Contains(r.Bucket, ".."):
		return errReply
	case !regionRE.MatchString(r.BucketRegion):
		return errReply
	}
	return nil
}
