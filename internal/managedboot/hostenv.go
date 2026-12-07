package managedboot

import (
	"errors"
	"regexp"

	"github.com/carlosframework/platform/internal/rollout/swapflag"
)

// CredentialsPath is the fleet user's static credentials, root:carlos 0640.
const CredentialsPath = "/etc/carlos/credentials"

// HostEnvPath is the box's host.env, root:root 0600.
const HostEnvPath = "/etc/carlos/host.env"

var secretsKeyRE = regexp.MustCompile(`^[A-Za-z0-9+/=_:.-]{1,512}$`)

// ManagedHostEnv is a managed box's whole host.env: its fleet identity,
// tunnel, release key and fleet storage, overlap swaps on, and the fleet
// secrets key when it has one. A rootfs row needs overlap swaps
// (host.RootfsBoxReady's last rule) and managed readiness needs
// rootfs_ready, so without them no managed box could become ready (#1761).
// It never names a deployment bucket or directory, a host claim, a group
// admission or an AWS profile: a managed box holds no deployment
// authority. id must be the identity the box enrolled from, and r a reply
// CheckReply accepted for it.
func ManagedHostEnv(id Identity, r EnrolReply, f Frozen, secretsKey string) (map[string]string, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	in := LaunchInput{Frozen: f, Fleet: id.Fleet, Label: id.Label, Op: id.Op}
	if id.ReleasePubkey != f.ReleasePubkey {
		return nil, errIdentity
	}
	if err := CheckReply(in, r); err != nil {
		return nil, err
	}
	if secretsKey != "" && !secretsKeyRE.MatchString(secretsKey) {
		return nil, errors.New("managedboot: invalid fleet secrets key")
	}
	env := map[string]string{
		"CARLOS_REGION":               "fleet/" + id.Fleet,
		"CARLOS_FLEET":                id.Fleet,
		"CARLOS_FLEET_BOX":            id.Label,
		"CARLOS_TUNNEL_NAME":          id.Fleet + "/" + id.Label,
		"CARLOS_TUNNEL_URL":           r.TunnelURL,
		"CARLOS_TUNNEL_TOKEN":         r.TunnelToken,
		"CARLOS_RELEASE_PUBKEY":       f.ReleasePubkey,
		"CARLOS_HIBERNATE_BUCKET":     r.Bucket,
		"CARLOS_HIBERNATE_REGION":     r.BucketRegion,
		"CARLOS_HIBERNATE_PREFIX":     "instances",
		"AWS_SHARED_CREDENTIALS_FILE": CredentialsPath,
		swapflag.Env:                  swapflag.Overlap,
	}
	if secretsKey != "" {
		env["CARLOS_SECRETS_KEY"] = secretsKey
	}
	return env, nil
}

// RenderCredentials is CredentialsPath's bytes: one default profile with the
// reply's literal keys. CheckReply has already held both to a character set
// with no whitespace, comment or quote characters.
func RenderCredentials(c EnrolCredentials) ([]byte, error) {
	if !accessKeyRE.MatchString(c.ID) || !secretKeyRE.MatchString(string(c.Secret)) {
		return nil, errors.New("managedboot: invalid credentials")
	}
	return []byte("[default]\naws_access_key_id = " + c.ID + "\naws_secret_access_key = " + string(c.Secret) + "\n"), nil
}
