// Package hostenv is a box's /etc/carlos/host.env as a parameter layout
// (region HA spec 2 §5 step 2, §4). Every value a hosting box reads from
// host.env is one parameter, named for its variable, under
// /carlos/<deployment>/<region>/, or under /carlos/<deployment>/shared/
// for the values every region of the deployment holds alike. A box's
// start-up assembles host.env from the two; an operator seeds them from a
// box's existing file.
//
// Where the parameters live is an adapter's business (awsssm.go, AWS SSM
// SecureStrings). This file names no provider (§25): host.env is a file,
// and Params is all the core asks of a parameter store.
package hostenv

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"

	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/ingresshealth"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Path is the file a box's units read their environment from.
const Path = "/etc/carlos/host.env"

// SharedScope is the scope of the values every region holds alike.
const SharedScope = "shared"

// Required are the variables a hosting box cannot run without (§5 step 2):
// the buckets and their region, the release and secrets keys, the box's
// region and channel, the alert topic, and the claim and region HA
// switches. Assembling host.env refuses without any of them.
var Required = []string{
	"CARLOS_ALERT_SNS_TOPIC_ARN",
	"CARLOS_DEPLOYMENT_BUCKET",
	"CARLOS_HIBERNATE_BUCKET",
	"CARLOS_HIBERNATE_REGION",
	"CARLOS_HOST_CLAIM",
	"CARLOS_HOST_CLAIM_ORIGINS",
	"CARLOS_REGION",
	"CARLOS_REGION_HA",
	"CARLOS_RELEASE_PUBKEY",
	"CARLOS_SECRETS_KEY",
	"CARLOS_SYSTEM_CHANNEL",
}

// Optional are the other variables a box its region's group launched may
// carry, from the agent's config surface (README's host.env list and the
// variables the agent reads). Together with Required they are the
// allowlist: any other name, under either scope, is refused by name,
// never by value, by write (Assemble) and by seed. The list leaves out
// the keys that select a box's authority (a fleet's or tunnel's identity,
// an address override, a pool, the data, opt and deployment directories,
// the relay's settings) and every token or API credential, except the
// deployment's own required secrets, CARLOS_SECRETS_KEY and
// CARLOS_RELEASE_PUBKEY. CARLOS_ALERT_WEBHOOK is left out on the same
// rule: a webhook URL can carry a credential. So are the status
// destination overrides, CARLOS_STATUS_BUCKET, CARLOS_STATUS_PREFIX and
// CARLOS_STATUS_REGION: a group box reports to the deployment bucket,
// unprefixed, where the console reads its guard-ready report, while it is
// joining and once it is hosting. An endpoint override such as
// CARLOS_S3_ENDPOINT stays, because it selects no box authority and only
// operators can write the parameter paths. CARLOS_REGION and the group
// marker, which do select, are cross-checked against the signed roster
// where the agent uses them (internal/host's mode selection). Adding a
// variable is a code change, reviewed.
//
// PLATFORM_APPS_DOMAIN is the deployment's public apps domain, the same
// value every fixed box carries (#1091). A group member derives the
// per-account wildcard parents (<sqid>.<apps>, <name>.<apps>) from it and
// serves the certificates the mirror has already put on its disk. It
// selects no box authority, and a member orders nothing with it: a member
// never contends for the issuer lease. validateAppsDomain refuses a value
// the edge could misread.
//
// CARLOS_MAIL_REGION and CARLOS_DEPLOYMENT_REGION are the box-local
// mailer's two AWS regions, SES's and the deployment bucket's (platform
// mail submission plan, Task 5). They select no box authority: they name
// the regions the mailer's own key is used in.
var Optional = []string{
	"CARLOS_ACME_DELEGATION_ZONE",
	"CARLOS_ACME_DIRECTORY",
	"CARLOS_ALERT_CPU_PCT",
	"CARLOS_ALERT_DISK_PCT",
	"CARLOS_ALERT_MEM_PCT",
	"CARLOS_AWS_REGION",
	"CARLOS_BACKHAUL_CRAWLER_LANE",
	"CARLOS_BACKHAUL_FAIR_SHARE",
	"CARLOS_BACKHAUL_MAX_INFLIGHT",
	"CARLOS_BACKHAUL_MAX_STREAMS",
	"CARLOS_BACKHAUL_QUEUE",
	"CARLOS_CHANGE_INDEX",
	"CARLOS_DEMO_API_CONSOLE_ORIGIN",
	"CARLOS_DEMO_API_ORIGIN",
	"CARLOS_DEPLOYMENT_REGION",
	"CARLOS_DEPLOYMENT_SINGLE_TENANT",
	"CARLOS_DNS01_ACCOUNTS",
	"CARLOS_DNS01_ZONES",
	"CARLOS_DNS_PROVIDER",
	"CARLOS_EDGE_GZIP",
	"CARLOS_EDGE_PROTECT",
	"CARLOS_EDGE_RECORDS",
	"CARLOS_GROUP_ADMISSION",
	"CARLOS_HA_FIXED_BOX_IDENTITIES",
	"CARLOS_HA_GENERATIONS",
	"CARLOS_HIBERNATE_IDLE",
	"CARLOS_HIBERNATE_PREFIX",
	"CARLOS_HOST_CLAIM_RETIRED_LOCATIONS",
	"CARLOS_HOST_METRICS",
	"CARLOS_INGRESS_PROXY_SOURCES",
	"CARLOS_INGRESS_TARGET_GROUPS",
	"CARLOS_LAYOUT_DEFAULT",
	"CARLOS_LOG_RETENTION_DAYS",
	"CARLOS_LOG_RETENTION_MB",
	"CARLOS_MAIL_REGION",
	"CARLOS_MOVES_PHASE1",
	"CARLOS_MOVE_READY_DELTA_BYTES",
	"CARLOS_PLAN_LIMITS",
	"CARLOS_REQUIRE_POINTER_DIGEST",
	"CARLOS_S3_ENDPOINT",
	"CARLOS_S3_QUIRKS",
	"CARLOS_STEERING_ZONE_ID",
	"CARLOS_SWAP",
	"CARLOS_TERMINATION_QUEUE_URL",
	"CARLOS_UNIT_SETTLE",
	"CARLOS_VERSIONS_GRACE",
	"CARLOS_WILDCARD_DOMAINS",
	"PLATFORM_APPS_DOMAIN",
	"STATUS_BOX_REGION",
	"STATUS_NAME_REGION",
}

// Allowed reports whether name is a variable host.env may carry from the
// parameters: Required or Optional.
func Allowed(name string) bool {
	return slices.Contains(Required, name) || slices.Contains(Optional, name)
}

// notAllowed lists, sorted, the names in env that are not Allowed.
func notAllowed(env map[string]string) []string {
	var out []string
	for k := range env {
		if k != BoxReference && !Allowed(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// SharedKeys are the variables that are the same in every region of a
// deployment, so they are kept once, under the shared scope. Everything
// else is the region's own.
var SharedKeys = []string{
	"CARLOS_DEPLOYMENT_BUCKET",
	"CARLOS_HOST_CLAIM",
	"CARLOS_HOST_CLAIM_ORIGINS",
	"CARLOS_RELEASE_PUBKEY",
	"CARLOS_SECRETS_KEY",
	"PLATFORM_APPS_DOMAIN",
}

// BoxReference and GroupReference are the one line host.env carries that
// is not a parameter. write runs only in the start-up of a box its
// region's group launched, so a host.env it wrote marks such a box, and
// the box takes the reference its account and instance derive
// (hostactors.GroupBoxReference) instead of a status label. Every other
// box's host.env lacks it and keeps its label.
const (
	BoxReference   = "CARLOS_BOX_REFERENCE"
	GroupReference = "group"
)

// Params is a store of named, encrypted parameters.
type Params interface {
	// ByPath returns every parameter directly under prefix, keyed by its
	// name after the prefix, decrypted. A read that fails or stops part
	// way is an error, never a partial map.
	ByPath(ctx context.Context, prefix string) (map[string]string, error)
	// Set writes one parameter, encrypted, replacing any value it had.
	Set(ctx context.Context, name, value string) error
	// SetNew writes one parameter, encrypted, only if it does not exist:
	// ErrExists when it does, and the value is not changed.
	SetNew(ctx context.Context, name, value string) error
}

var (
	// ErrMissing is a required variable with no value.
	ErrMissing = errors.New("required values are missing")
	// ErrConflict is a variable held both by the region and shared, or a
	// shared value seeding would change.
	ErrConflict = errors.New("values conflict")
	// ErrValue is a name or value host.env cannot hold safely.
	ErrValue = errors.New("a name or value host.env cannot hold")
	// ErrExists is SetNew's answer for a parameter that is already set:
	// another seed wrote it first.
	ErrExists = errors.New("already set by another seed")
)

var (
	scopeName    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	keyName      = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	bindingValue = regexp.MustCompile(`^[a-z0-9{}":, -]*$`)
	bindingIID   = regexp.MustCompile(`^i-[0-9a-f]{8}([0-9a-f]{9})?$`)
	safeValue    = regexp.MustCompile(`^[A-Za-z0-9_./:,@+=%-]*$`)
)

// Prefix is the parameter path of one scope: a region's placement code or
// SharedScope. Both names are refused unless they are lower-case labels.
func Prefix(deployment, scope string) (string, error) {
	if !scopeName.MatchString(deployment) || !scopeName.MatchString(scope) {
		return "", fmt.Errorf("%w: %q and %q must be lower-case labels", ErrValue, deployment, scope)
	}
	return "/carlos/" + deployment + "/" + scope + "/", nil
}

// ValidKey reports whether name is a variable host.env carries. Other
// parameters under a scope (the bootstrap object's sha256, for one) are
// not variables and are skipped.
func ValidKey(name string) bool { return keyName.MatchString(name) }

// Assemble merges the shared and the region's values. A variable in both
// is a conflict, never resolved by precedence: one of the two is wrong.
// Every Required variable must have a value.
func Assemble(shared, regional map[string]string) (map[string]string, error) {
	env := map[string]string{}
	var both []string
	for _, src := range []map[string]string{shared, regional} {
		for k, v := range src {
			if !ValidKey(k) || k == BoxReference {
				continue
			}
			if _, dup := env[k]; dup {
				both = append(both, k)
				continue
			}
			env[k] = v
		}
	}
	if len(both) > 0 {
		sort.Strings(both)
		return nil, fmt.Errorf("%w: %s set both for the region and shared", ErrConflict, strings.Join(both, ", "))
	}
	if bad := notAllowed(env); len(bad) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrValue, strings.Join(bad, ", "))
	}
	if missing := Missing(env); len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrMissing, strings.Join(missing, ", "))
	}
	if err := validateDemoAPIOrigins(env); err != nil {
		return nil, err
	}
	if err := validateIngressTargetGroups(env, "", ""); err != nil {
		return nil, err
	}
	if err := validateProxySources(env); err != nil {
		return nil, err
	}
	if err := validateGenerationsSwitch(env, false); err != nil {
		return nil, err
	}
	if err := validateAppsDomain(env); err != nil {
		return nil, err
	}
	return env, nil
}

func validateDemoAPIOrigins(env map[string]string) error {
	site, console := env["CARLOS_DEMO_API_ORIGIN"], env["CARLOS_DEMO_API_CONSOLE_ORIGIN"]
	if site == "" && console == "" {
		return nil
	}
	if site == console || !demo.ValidAPIOrigin(site) || !demo.ValidAPIOrigin(console) {
		return ErrValue
	}
	return nil
}

// ingressTargetGroups is the W6 ingress drain's list of the target groups
// a fixed box is attached to (fixed-edge ingress drain spec §4.1).
const ingressTargetGroups = "CARLOS_INGRESS_TARGET_GROUPS"

// validateIngressTargetGroups refuses a CARLOS_INGRESS_TARGET_GROUPS the
// drain could not read, with the drain's own parser, so a bad value fails
// here at write or seed rather than as not_armed at a box's next stop. An
// empty or absent value is no drain and passes. account and region are
// the box's when the caller knows them (a group box's config); when it
// does not (Assemble and Seed run without the box's identity), the first
// entry's account and region stand in. ParseTargetGroups checks their own
// form (12 digits, a region code) before comparing, so the check is the
// value's shape, well-formed account and region fields, and that every
// entry names the same account and region. The drain
// checks them against the box itself when it is asked to run. The error
// is ErrValue and names the variable only, like every refusal here.
func validateIngressTargetGroups(env map[string]string, account, region string) error {
	value := strings.TrimSpace(env[ingressTargetGroups])
	if value == "" {
		return nil
	}
	if account == "" || region == "" {
		first, _, _ := strings.Cut(value, ",")
		parts := strings.Split(strings.TrimSpace(first), ":")
		if len(parts) != 6 {
			return fmt.Errorf("%w: %s", ErrValue, ingressTargetGroups)
		}
		region, account = parts[3], parts[4]
	}
	if _, err := ingresshealth.ParseTargetGroups(value, account, region); err != nil {
		return fmt.Errorf("%w: %s", ErrValue, ingressTargetGroups)
	}
	return nil
}

// proxySources is the region NLB's private node addresses, the only
// socket peers the edge trusts to send a PROXY protocol v2 header (edge
// PROXY protocol spec §4.2).
const proxySources = "CARLOS_INGRESS_PROXY_SOURCES"

// maxProxySources bounds the list: one address per enabled zone of the
// region NLB.
const maxProxySources = 16

// ParseProxySources reads a CARLOS_INGRESS_PROXY_SOURCES value: a
// comma-separated list of 1 to 16 distinct RFC 1918 IPv4 addresses
// (10/8, 172.16/12, 192.168/16), in the order given. An empty or
// whitespace-only value is no list and gives nil, nil: the edge then
// trusts no peer and reads no header. Anything else, a public or IPv6
// address, a prefix, an empty entry, a repeat or a 17th entry, is
// ErrValue naming the variable only, never the value. The edge reads its
// list with this parser, and write and seed refuse with it, so a value
// the edge would refuse never reaches a box.
func ParseProxySources(value string) ([]netip.Addr, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	refused := fmt.Errorf("%w: %s", ErrValue, proxySources)
	entries := strings.Split(value, ",")
	if len(entries) > maxProxySources {
		return nil, refused
	}
	out := make([]netip.Addr, 0, len(entries))
	for _, raw := range entries {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil || !addr.Is4() || !addr.IsPrivate() || slices.Contains(out, addr) {
			return nil, refused
		}
		out = append(out, addr)
	}
	return out, nil
}

// generationsSwitch is the box's region HA storage generations switch,
// set per group by the release manager at switch-on.
const generationsSwitch = "CARLOS_HA_GENERATIONS"

// validateGenerationsSwitch refuses, at write, seed and group assembly, a
// CARLOS_HA_GENERATIONS other than exactly "" (or absent), "0", "off",
// "on", "fast" or, outside a group, "single", with ErrValue naming the
// variable only. The agent turns generations on only for "on" and "fast"
// on a group member and "single" on a fixed box; its activation floor arms
// on anything but empty, "0" or "off", so a mistyped value never reaches a
// box. group is whether env is a group member's: a caller that cannot tell
// (Assemble) passes false.
func validateGenerationsSwitch(env map[string]string, group bool) error {
	switch env[generationsSwitch] {
	case "", "0", "off", "on", "fast":
		return nil
	case "single":
		if !group {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrValue, generationsSwitch)
}

// appsDomainKey is the deployment's public apps domain.
const appsDomainKey = "PLATFORM_APPS_DOMAIN"

// validateAppsDomain refuses, at write, seed and group assembly, a
// PLATFORM_APPS_DOMAIN that is not empty and not a lower-case dotted host
// name: two or more labels of 1 to 63 letters, digits or hyphens, no label
// starting or ending with a hyphen, at most 253 bytes, no trailing dot.
// The edge's readers do not all trim a trailing dot (wildcard.go's
// steering parent), so one is refused here rather than trimmed. The error
// is ErrValue naming the variable only.
func validateAppsDomain(env map[string]string) error {
	v, ok := env[appsDomainKey]
	if !ok || v == "" {
		return nil
	}
	refused := fmt.Errorf("%w: %s", ErrValue, appsDomainKey)
	if len(v) > 253 {
		return refused
	}
	labels := strings.Split(v, ".")
	if len(labels) < 2 {
		return refused
	}
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return refused
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return refused
			}
		}
	}
	// A top-level label is never all digits, so an IPv4 address or "10.0"
	// is not an apps domain.
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return refused
	}
	return nil
}

// validateProxySources refuses, at write and seed, a
// CARLOS_INGRESS_PROXY_SOURCES the edge could not read. An empty or
// absent value passes: the edge reads no header, as before the variable.
func validateProxySources(env map[string]string) error {
	_, err := ParseProxySources(env[proxySources])
	return err
}

// Missing lists the Required variables env has no value for, sorted.
func Missing(env map[string]string) []string {
	var out []string
	for _, k := range Required {
		if strings.TrimSpace(env[k]) == "" {
			out = append(out, k)
		}
	}
	return out
}

// renderedHeader is the first line of a host.env Render writes.
const renderedHeader = "# Written by carlos system host-env write from the deployment's parameters. Do not edit by hand."

// Render is host.env's bytes: one KEY=value line per variable, sorted.
// Values use bare safe characters, except the quoted fixed-identity map.
// The file means the same to systemd's
// EnvironmentFile and to a shell that sources it. A value outside the safe
// set (letters, digits and _ . / : , @ + = % -) is refused rather than
// quoted; the error names the variables, never their values, which may be
// secrets.
func Render(env map[string]string) ([]byte, error) {
	keys := make([]string, 0, len(env))
	var bad []string
	for k, v := range env {
		if _, ok := renderValue(k, v); !ValidKey(k) || !ok {
			bad = append(bad, k)
			continue
		}
		keys = append(keys, k)
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return nil, fmt.Errorf("%w: %s", ErrValue, strings.Join(bad, ", "))
	}
	sort.Strings(keys)
	var b bytes.Buffer
	b.WriteString(renderedHeader + "\n")
	for _, k := range keys {
		value, _ := renderValue(k, env[k])
		b.WriteString(k + "=" + value + "\n")
	}
	return b.Bytes(), nil
}

// The binding map alone uses single quotes, preserving its JSON quotes for
// both shell and systemd readers. Refuse shell syntax and multiline values.
func renderValue(key, value string) (string, bool) {
	if key != "CARLOS_HA_FIXED_BOX_IDENTITIES" || value == "" {
		return value, safeValue.MatchString(value)
	}
	if !bindingValue.MatchString(value) {
		return "", false
	}
	var bindings map[string]string
	if json.Unmarshal([]byte(value), &bindings) != nil || bindings == nil {
		return "", false
	}
	for ref, iid := range bindings {
		if !controlname.ValidLabel(ref) || !bindingIID.MatchString(iid) {
			return "", false
		}
	}
	return "'" + value + "'", true
}

// Parse reads an existing host.env: KEY=value lines, with blank lines,
// comments and a leading "export " ignored, and one layer of matching
// quotes removed from a value. A variable set twice, or a line that is
// not an assignment, is refused.
func Parse(body []byte) (map[string]string, error) {
	env := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !ValidKey(k) {
			return nil, fmt.Errorf("%w: line %d is not KEY=value", ErrValue, n)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		if _, dup := env[k]; dup {
			return nil, fmt.Errorf("%w: %s is set twice", ErrValue, k)
		}
		env[k] = v
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return env, nil
}

// Split divides env into the shared variables and the region's own.
func Split(env map[string]string) (shared, regional map[string]string) {
	shared, regional = map[string]string{}, map[string]string{}
	for k, v := range env {
		if slices.Contains(SharedKeys, k) {
			shared[k] = v
		} else {
			regional[k] = v
		}
	}
	return shared, regional
}

// Fetch assembles host.env for one region of a deployment from p, for a
// box the region's group launched: it adds BoxReference.
func Fetch(ctx context.Context, p Params, deployment, region string) ([]byte, error) {
	if region == SharedScope {
		return nil, fmt.Errorf("%w: %q is not a region", ErrValue, region)
	}
	sharedPrefix, err := Prefix(deployment, SharedScope)
	if err != nil {
		return nil, err
	}
	regionPrefix, err := Prefix(deployment, region)
	if err != nil {
		return nil, err
	}
	shared, err := p.ByPath(ctx, sharedPrefix)
	if err != nil {
		return nil, fmt.Errorf("parameters under %s: %w", sharedPrefix, err)
	}
	regional, err := p.ByPath(ctx, regionPrefix)
	if err != nil {
		return nil, fmt.Errorf("parameters under %s: %w", regionPrefix, err)
	}
	env, err := Assemble(shared, regional)
	if err != nil {
		return nil, err
	}
	env[BoxReference] = GroupReference
	if err := validateGenerationsSwitch(env, true); err != nil {
		return nil, err
	}
	return Render(env)
}

// Seeded is what Seed wrote: the parameters under each prefix.
type Seeded struct {
	SharedPrefix, RegionPrefix string
	Shared, Regional           int
}

// Seed writes env, a box's existing host.env, into the layout for region.
// The region's variables are written over whatever is there. A shared
// variable is written only when it is not yet set, and create-only
// (SetNew): one region's file never changes a value every region reads.
// A shared value that differs is a conflict, and nothing at all is
// written. Two seeds racing for the same shared variable cannot both
// win: the one SetNew refuses reads the value back and goes on only if
// it is the value it would have written. env must hold every Required
// variable, in a form Render accepts. BoxReference is never seeded: it
// is write's.
func Seed(ctx context.Context, p Params, deployment, region string, env map[string]string) (Seeded, error) {
	if region == SharedScope {
		return Seeded{}, fmt.Errorf("%w: %q is not a region", ErrValue, region)
	}
	sharedPrefix, err := Prefix(deployment, SharedScope)
	if err != nil {
		return Seeded{}, err
	}
	regionPrefix, err := Prefix(deployment, region)
	if err != nil {
		return Seeded{}, err
	}
	if missing := Missing(env); len(missing) > 0 {
		return Seeded{}, fmt.Errorf("%w: %s", ErrMissing, strings.Join(missing, ", "))
	}
	if bad := notAllowed(env); len(bad) > 0 {
		return Seeded{}, fmt.Errorf("%w: %s", ErrValue, strings.Join(bad, ", "))
	}
	if _, err := Render(env); err != nil {
		return Seeded{}, err
	}
	if err := validateIngressTargetGroups(env, "", ""); err != nil {
		return Seeded{}, err
	}
	if err := validateProxySources(env); err != nil {
		return Seeded{}, err
	}
	// The parameters Seed writes are a group member's host.env (Fetch).
	if err := validateGenerationsSwitch(env, true); err != nil {
		return Seeded{}, err
	}
	if err := validateAppsDomain(env); err != nil {
		return Seeded{}, err
	}
	shared, regional := Split(env)
	delete(regional, BoxReference)
	existing, err := p.ByPath(ctx, sharedPrefix)
	if err != nil {
		return Seeded{}, fmt.Errorf("parameters under %s: %w", sharedPrefix, err)
	}
	var differ []string
	for k, v := range shared {
		if have, ok := existing[k]; ok && have != v {
			differ = append(differ, k)
		}
	}
	if len(differ) > 0 {
		sort.Strings(differ)
		return Seeded{}, fmt.Errorf("%w: the shared %s already differ", ErrConflict, strings.Join(differ, ", "))
	}
	out := Seeded{SharedPrefix: sharedPrefix, RegionPrefix: regionPrefix}
	for _, k := range sortedKeys(shared) {
		if _, ok := existing[k]; ok {
			continue
		}
		// An empty apps domain means "not set" (validateAppsDomain), and SSM
		// cannot hold an empty SecureString: write no parameter, so the
		// region's other keys still land. A different existing value was
		// refused as a conflict above.
		if k == appsDomainKey && shared[k] == "" {
			continue
		}
		err := p.SetNew(ctx, sharedPrefix+k, shared[k])
		if errors.Is(err, ErrExists) {
			// Another seed set it since the read above: go on only if it
			// set what this one would have.
			if err := sameShared(ctx, p, sharedPrefix, k, shared[k]); err != nil {
				return out, err
			}
			continue
		}
		if err != nil {
			return out, fmt.Errorf("%s%s: %w", sharedPrefix, k, err)
		}
		out.Shared++
	}
	for _, k := range sortedKeys(regional) {
		if err := p.Set(ctx, regionPrefix+k, regional[k]); err != nil {
			return out, fmt.Errorf("%s%s: %w", regionPrefix, k, err)
		}
		out.Regional++
	}
	return out, nil
}

// sameShared reads the shared variable k back after SetNew found it set,
// and refuses unless it holds want. The error names the variable, never
// either value.
func sameShared(ctx context.Context, p Params, sharedPrefix, k, want string) error {
	now, err := p.ByPath(ctx, sharedPrefix)
	if err != nil {
		return fmt.Errorf("parameters under %s: %w", sharedPrefix, err)
	}
	have, ok := now[k]
	if !ok {
		return fmt.Errorf("%s%s: %w", sharedPrefix, k, ErrExists)
	}
	if have != want {
		return fmt.Errorf("%w: the shared %s already differ", ErrConflict, k)
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
