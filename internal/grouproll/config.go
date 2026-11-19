package grouproll

import (
	"encoding/base64"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Config is the deployment's group config: exactly the script's keys and
// JSON names (validate_config, held-floor-sha-map). An optional key that is
// absent is nil. state_dir is parsed and validated as the script does, but
// unused: the state directory comes from ResolveStateDir (spec V4).
type Config struct {
	Deployment   string   `json:"deployment"`
	Account      string   `json:"account"`
	Region       string   `json:"region"`
	Group        string   `json:"group"`
	GroupARN     string   `json:"group_arn"`
	Hook         string   `json:"hook"`
	TargetGroups []string `json:"target_groups"`
	Bucket       string   `json:"bucket"`
	Document     string   `json:"document"`
	StateDir     string   `json:"state_dir"`
	Profile      string   `json:"profile"`
	MinRelease   string   `json:"min_release"`

	// Planned handovers (region HA spec §25).
	HAFloor    *string `json:"ha_floor,omitempty"`
	DataBucket *string `json:"data_bucket,omitempty"`
	DataPrefix *string `json:"data_prefix,omitempty"`

	// GenerationsFloor is the enforced floor of region HA storage
	// generations (spec 2026-11-12 §9; ruling A, 2026-11-17). Unlike
	// ha_floor it is a hard gate: while it is set, Floor and the roll's
	// prepare refuse (floor_generations, never DR-4) a roll or replacement
	// to a release below it, and Floor refuses while any edges file lacks
	// replica-generations-1. The floor release is the first release that
	// refuses a generations lock (slice 0, v0.39.0). nil is unset: today's
	// behaviour.
	GenerationsFloor *string `json:"generations_floor,omitempty"`

	// SHA-pinned release mapping (§25.9). ReleasePublicKey keeps the
	// config's text, surrounding space included, as the script does.
	ReleasePublicKey *string  `json:"release_public_key,omitempty"`
	ReleaseChannels  []string `json:"release_channels,omitempty"`
	ReleasePlatform  *string  `json:"release_platform,omitempty"`

	// FixedBoxes is every fixed box of the deployment that may forward a
	// request to a member, by reference, whatever its region (held floor
	// capability ruling, 2026-11-10). The floor refuses a drain unless each
	// has an edges file: a fixed box whose first publication failed can
	// still serve and forward. nil is absent. NoFixedBoxes true says the
	// deployment has none. The floor needs exactly one of a non-empty
	// FixedBoxes and NoFixedBoxes true; anything else is a floor error.
	// The Go verb's own keys: the superseded script refuses them.
	FixedBoxes   []string `json:"fixed_boxes,omitempty"`
	NoFixedBoxes *bool    `json:"no_fixed_boxes,omitempty"`
}

// The script's patterns (:242-266 and validate_config), anchored as
// re.fullmatch anchors them. Go's $ without (?m) matches only at the end of
// the text, like \Z.
var (
	SHA             = regexp.MustCompile(`^[0-9a-f]{64}$`)
	IID             = regexp.MustCompile(`^i-(?:[0-9a-f]{8}|[0-9a-f]{17})$`)
	TX              = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)
	EdgesKey        = regexp.MustCompile(`^control/edges/([A-Za-z0-9][A-Za-z0-9._-]{0,127})\.json$`)
	Bucket          = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	HostName        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)
	releaseChannel  = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	releasePlatform = regexp.MustCompile(`^[a-z0-9]+-[a-z0-9]+$`)
	releaseVersion  = regexp.MustCompile(`^v?((?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8}))$`)
	dataPrefix      = regexp.MustCompile(`^[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*$`)
	configName      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	configAccount   = regexp.MustCompile(`^[0-9]{12}$`)
	configRegion    = regexp.MustCompile(`^[a-z]{2}(?:-[a-z]+)+-[0-9]$`)
)

var requiredKeys = []string{"deployment", "account", "region", "group", "group_arn", "hook",
	"target_groups", "bucket", "document", "state_dir", "profile", "min_release"}

var optionalKeys = []string{"ha_floor", "generations_floor", "data_prefix", "data_bucket",
	"release_public_key", "release_channels", "release_platform", "fixed_boxes", "no_fixed_boxes"}

// boxRef is a box reference as an edges key names it (EdgesKey).
var boxRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// LoadConfig reads and validates the config at path. A file that cannot be
// read or decoded is "record" (the script's decode and main); a decoded
// config that fails validation is "config_invalid".
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, refuse("record")
	}
	v, err := decodeStrict(raw)
	if err != nil {
		return Config{}, refuse("record")
	}
	return ValidateConfig(v)
}

// ValidateConfig is the script's validate_config over a decoded JSON value.
func ValidateConfig(v any) (Config, error) {
	invalid := refuse("config_invalid")
	c, ok := v.(map[string]any)
	if !ok {
		return Config{}, invalid
	}
	allowed := map[string]bool{}
	for _, k := range requiredKeys {
		if _, ok := c[k]; !ok {
			return Config{}, invalid
		}
		allowed[k] = true
	}
	for _, k := range optionalKeys {
		allowed[k] = true
	}
	for k := range c {
		if !allowed[k] {
			return Config{}, invalid
		}
	}
	var out Config
	optional := func(key string, valid func(string) bool) (*string, bool) {
		raw, present := c[key]
		if !present {
			return nil, true
		}
		s, ok := raw.(string)
		if !ok || !valid(s) {
			return nil, false
		}
		return &s, true
	}
	if out.ReleasePublicKey, ok = optional("release_public_key", func(s string) bool {
		_, ok := ParseReleasePublicKey(s)
		return ok
	}); !ok {
		return Config{}, invalid
	}
	if raw, present := c["release_channels"]; present {
		list, ok := raw.([]any)
		if !ok || len(list) < 1 || len(list) > 4 {
			return Config{}, invalid
		}
		seen := map[string]bool{}
		for _, e := range list {
			s, ok := e.(string)
			if !ok || !releaseChannel.MatchString(s) || seen[s] {
				return Config{}, invalid
			}
			seen[s] = true
			out.ReleaseChannels = append(out.ReleaseChannels, s)
		}
	}
	if raw, present := c["fixed_boxes"]; present {
		list, ok := raw.([]any)
		if !ok || len(list) > 1024 {
			return Config{}, invalid
		}
		out.FixedBoxes = []string{}
		seen := map[string]bool{}
		for _, e := range list {
			s, ok := e.(string)
			if !ok || !boxRef.MatchString(s) || strings.HasSuffix(s, ".json") || seen[s] {
				return Config{}, invalid
			}
			seen[s] = true
			out.FixedBoxes = append(out.FixedBoxes, s)
		}
	}
	if raw, present := c["no_fixed_boxes"]; present {
		b, ok := raw.(bool)
		if !ok {
			return Config{}, invalid
		}
		out.NoFixedBoxes = &b
	}
	if out.ReleasePlatform, ok = optional("release_platform", releasePlatform.MatchString); !ok {
		return Config{}, invalid
	}
	if out.HAFloor, ok = optional("ha_floor", releaseVersion.MatchString); !ok {
		return Config{}, invalid
	}
	if out.GenerationsFloor, ok = optional("generations_floor", releaseVersion.MatchString); !ok {
		return Config{}, invalid
	}
	if out.DataBucket, ok = optional("data_bucket", Bucket.MatchString); !ok {
		return Config{}, invalid
	}
	if out.DataPrefix, ok = optional("data_prefix", func(s string) bool {
		if utf8.RuneCountInString(s) > 1024 || (s != "" && !dataPrefix.MatchString(s)) {
			return false
		}
		for _, part := range strings.Split(s, "/") {
			if part == ".." {
				return false
			}
		}
		return true
	}); !ok {
		return Config{}, invalid
	}
	str := map[string]string{}
	for _, k := range requiredKeys {
		if k == "target_groups" {
			continue
		}
		s, ok := c[k].(string)
		if !ok || s == "" || utf8.RuneCountInString(s) > 1024 {
			return Config{}, invalid
		}
		str[k] = s
	}
	if !releaseVersion.MatchString(str["min_release"]) {
		return Config{}, invalid
	}
	for _, k := range []string{"deployment", "group", "hook", "profile", "document"} {
		if !configName.MatchString(str[k]) {
			return Config{}, invalid
		}
	}
	if !configAccount.MatchString(str["account"]) || !configRegion.MatchString(str["region"]) ||
		!Bucket.MatchString(str["bucket"]) {
		return Config{}, invalid
	}
	// Path(state_dir).is_absolute() and ".." not in its parts.
	if !strings.HasPrefix(str["state_dir"], "/") {
		return Config{}, invalid
	}
	for _, part := range strings.Split(str["state_dir"], "/") {
		if part == ".." {
			return Config{}, invalid
		}
	}
	doc := str["document"]
	if doc == "SSM-SessionManagerRunShell" || (strings.HasPrefix(doc, "AWS-") && doc != "AWS-StartNonInteractiveCommand") {
		return Config{}, invalid
	}
	regionAccount := regexp.QuoteMeta(str["region"] + ":" + str["account"])
	groupARN := regexp.MustCompile(`^(?:arn:aws(?:-[a-z]+)*:autoscaling:` + regionAccount +
		`:autoScalingGroup:[A-Za-z0-9-]+:autoScalingGroupName/` + regexp.QuoteMeta(str["group"]) + `)$`)
	if !groupARN.MatchString(str["group_arn"]) {
		return Config{}, invalid
	}
	tgs, ok := c["target_groups"].([]any)
	if !ok || len(tgs) != 2 {
		return Config{}, invalid
	}
	partition := strings.Split(str["group_arn"], ":")[1]
	targetGroup := regexp.MustCompile(`^(?:arn:` + partition + `:elasticloadbalancing:` + regionAccount +
		`:targetgroup/[A-Za-z0-9-]+/[0-9a-f]{16})$`)
	for _, e := range tgs {
		s, ok := e.(string)
		if !ok || !targetGroup.MatchString(s) {
			return Config{}, invalid
		}
		out.TargetGroups = append(out.TargetGroups, s)
	}
	if out.TargetGroups[0] == out.TargetGroups[1] {
		return Config{}, invalid
	}
	out.Deployment, out.Account, out.Region = str["deployment"], str["account"], str["region"]
	out.Group, out.GroupARN, out.Hook = str["group"], str["group_arn"], str["hook"]
	out.Bucket, out.Document, out.StateDir = str["bucket"], str["document"], str["state_dir"]
	out.Profile, out.MinRelease = str["profile"], str["min_release"]
	return out, nil
}

// Map is the config as the script's dict: every required key and each
// optional key that is present. The begin row records it, and Load
// compares it with the loading config.
func (c Config) Map() map[string]any {
	tgs := make([]any, len(c.TargetGroups))
	for i, s := range c.TargetGroups {
		tgs[i] = s
	}
	m := map[string]any{
		"deployment": c.Deployment, "account": c.Account, "region": c.Region,
		"group": c.Group, "group_arn": c.GroupARN, "hook": c.Hook, "target_groups": tgs,
		"bucket": c.Bucket, "document": c.Document, "state_dir": c.StateDir,
		"profile": c.Profile, "min_release": c.MinRelease,
	}
	for k, p := range map[string]*string{
		"ha_floor": c.HAFloor, "generations_floor": c.GenerationsFloor, "data_bucket": c.DataBucket, "data_prefix": c.DataPrefix,
		"release_public_key": c.ReleasePublicKey, "release_platform": c.ReleasePlatform,
	} {
		if p != nil {
			m[k] = *p
		}
	}
	if c.ReleaseChannels != nil {
		chs := make([]any, len(c.ReleaseChannels))
		for i, s := range c.ReleaseChannels {
			chs[i] = s
		}
		m["release_channels"] = chs
	}
	if c.FixedBoxes != nil {
		boxes := make([]any, len(c.FixedBoxes))
		for i, s := range c.FixedBoxes {
			boxes[i] = s
		}
		m["fixed_boxes"] = boxes
	}
	if c.NoFixedBoxes != nil {
		m["no_fixed_boxes"] = *c.NoFixedBoxes
	}
	return m
}

// ParseReleasePublicKey is the script's release_public_key: standard base64
// of a 32-byte Ed25519 public key, surrounding space ignored (Python's
// str.strip), padding required, no space or line break inside.
func ParseReleasePublicKey(s string) ([]byte, bool) {
	s = strings.TrimFunc(s, pythonSpace)
	if strings.ContainsAny(s, "\r\n") {
		// Go's decoder skips these; Python's validate=True refuses them.
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw) != 32 {
		return nil, false
	}
	return raw, true
}

// pythonSpace is str.isspace: Go's unicode.IsSpace plus the four ASCII
// separators U+001C to U+001F.
func pythonSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}
