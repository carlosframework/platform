package hostenv

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const GroupConfigPath = "/etc/carlos/group.json"

// GroupConfig is installed by root before bootstrap. Placement may be the
// empty home placement; Region is always the canonical deployment region.
// Floor comes from the operator-seeded SSM boot/bootstrap-object. It is required
// and digest-bound: only absent-expected permits both floor objects to be absent;
// required refuses absence. A published floor is always verified.
type GroupConfig struct {
	DataBucket          string   `json:"data_bucket"`
	DeploymentAWSRegion string   `json:"deployment_aws_region"`
	QueueURL            string   `json:"queue_url"`
	V                   int      `json:"v"`
	Account             string   `json:"account"`
	AWSRegion           string   `json:"aws_region"`
	Region              string   `json:"region"`
	Deployment          string   `json:"deployment"`
	Bucket              string   `json:"bucket"`
	Group               string   `json:"group"`
	Hook                string   `json:"hook"`
	Placement           *string  `json:"placement"`
	Pools               []string `json:"pools"`
	KnownReaders        []string `json:"known_readers"`
	Floor               string   `json:"floor"`
	Release             string   `json:"release"`
	InstanceID          string   `json:"instance_id"`
	BootID              string   `json:"boot_id"`
	Deadline            int64    `json:"deadline"`
	ConfigDigest        string   `json:"config_digest"`
}

var ErrGroupConfig = errors.New("group_config_invalid")

func (c GroupConfig) Validate() error {
	if (c.Floor != "absent-expected" && c.Floor != "required") || c.V != 1 || len(c.Account) != 12 || strings.Trim(c.Account, "0123456789") != "" || !scopeName.MatchString(c.DeploymentAWSRegion) || !scopeName.MatchString(c.AWSRegion) || !scopeName.MatchString(c.Region) || c.Region == SharedScope || !scopeName.MatchString(c.Deployment) || c.Bucket == "" || c.DataBucket == "" || !scopeName.MatchString(c.Group) || c.Hook != "carlos-initial-launch" || c.Placement == nil || (*c.Placement != "" && *c.Placement != c.Region) || c.Release == "" || len(c.Pools) == 0 || c.KnownReaders == nil {
		return ErrGroupConfig
	}
	for _, list := range [][]string{c.Pools, c.KnownReaders} {
		seen := map[string]bool{}
		for _, x := range list {
			if !scopeName.MatchString(x) || seen[x] {
				return ErrGroupConfig
			}
			seen[x] = true
		}
	}
	if slices.Contains(c.Pools, "hapair") && c.Deployment != "dev" {
		return ErrGroupConfig
	}
	return nil
}

func (c GroupConfig) Digest() string {
	c.ConfigDigest = ""
	b, _ := json.Marshal(c)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	delete(m, "config_digest")
	b, _ = json.Marshal(m)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func ParseGroupConfig(b []byte) (GroupConfig, error) {
	var c GroupConfig
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if len(b) > 65536 || d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF {
		return c, ErrGroupConfig
	}
	if err := c.Validate(); err != nil {
		return c, err
	}
	if !bindingIID.MatchString(c.InstanceID) || c.BootID == "" || c.Deadline <= 0 || c.ConfigDigest != c.Digest() {
		return c, ErrGroupConfig
	}
	return c, nil
}

// AssembleGroup has its own allowlist; the fixed/claims selection is unchanged.
// The boot queue wins after selection, even over a copied fixed-box value.
func AssembleGroup(shared, regional map[string]string, c GroupConfig, queue string) (map[string]string, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	env := map[string]string{}
	for _, src := range []map[string]string{shared, regional} {
		for k, v := range src {
			if strings.HasPrefix(k, "CARLOS_HOST_CLAIM") || k == BoxReference || !ValidKey(k) {
				continue
			}
			if _, dup := env[k]; dup {
				return nil, fmt.Errorf("%w: %s", ErrConflict, k)
			}
			if !Allowed(k) && k != "AWS_REGION" && k != "CARLOS_POOLS" {
				return nil, fmt.Errorf("%w: %s", ErrValue, k)
			}
			env[k] = v
		}
	}
	for _, k := range Required {
		if strings.HasPrefix(k, "CARLOS_HOST_CLAIM") || k == "CARLOS_REGION" {
			continue
		}
		if env[k] == "" {
			return nil, fmt.Errorf("%w: %s", ErrMissing, k)
		}
	}
	pools := strings.Split(env["CARLOS_POOLS"], ",")
	want := slices.Clone(c.Pools)
	slices.Sort(want)
	slices.Sort(pools)
	if !slices.Equal(pools, want) || env["CARLOS_REGION"] != *c.Placement || env["AWS_REGION"] != c.DeploymentAWSRegion || env["CARLOS_HIBERNATE_REGION"] != c.AWSRegion || env["CARLOS_HIBERNATE_BUCKET"] != c.DataBucket || (env["CARLOS_AWS_REGION"] != "" && env["CARLOS_AWS_REGION"] != c.AWSRegion) || env["CARLOS_DEPLOYMENT_BUCKET"] != c.Bucket || env["CARLOS_REGION_HA"] != "true" || env["CARLOS_GROUP_ADMISSION"] != "1" || env["CARLOS_CHANGE_INDEX"] != "read" || queue == "" {
		return nil, ErrGroupConfig
	}
	env["CARLOS_TERMINATION_QUEUE_URL"] = queue
	env[BoxReference] = GroupReference
	if err := validateDemoAPIOrigins(env); err != nil {
		return nil, err
	}
	if err := validateIngressTargetGroups(env, c.Account, c.AWSRegion); err != nil {
		return nil, err
	}
	if err := validateProxySources(env); err != nil {
		return nil, err
	}
	if err := validateGenerationsSwitch(env, true); err != nil {
		return nil, err
	}
	if err := validateAppsDomain(env); err != nil {
		return nil, err
	}
	if _, err := Render(env); err != nil {
		return nil, err
	}
	return env, nil
}

func FetchGroup(ctx context.Context, p Params, c GroupConfig) ([]byte, error) {
	sp, err := Prefix(c.Deployment, SharedScope)
	if err != nil {
		return nil, err
	}
	rp, err := Prefix(c.Deployment, c.Region)
	if err != nil {
		return nil, err
	}
	shared, err := p.ByPath(ctx, sp)
	if err != nil {
		return nil, err
	}
	regional, err := p.ByPath(ctx, rp)
	if err != nil {
		return nil, err
	}
	env, err := AssembleGroup(shared, regional, c, c.QueueURL)
	if err != nil {
		return nil, err
	}
	return Render(env)
}

// installGroup executes the verified bootstrap with parsed environment values.
// It never evaluates the file through a shell, and strips inherited authority.
func installGroup(ctx context.Context, body []byte) error {
	env, err := Parse(body)
	if err != nil {
		return err
	}
	if _, err = Render(env); err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	childEnv := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "AWS_MAX_ATTEMPTS=1", "AWS_RETRY_MODE=standard"}
	for _, k := range sortedKeys(env) {
		childEnv = append(childEnv, k+"="+env[k])
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for _, args := range [][]string{{"bootstrap"}, {"system", "install-channel"}} {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Env = childEnv
		cmd.Dir = "/"
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err = cmd.Run(); err != nil {
			return err
		}
	}
	return nil
}
