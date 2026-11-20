package route53zones

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/rootaws"
	"github.com/carlosframework/platform/internal/zonehost"
)

type Config struct {
	AccessKeyID, SecretAccessKey string
	DelegationSetID              string
	Nameservers                  []string
	SteeringZoneID, SteeringHost string
}

func (c Config) String() string   { return "route53zones.Config" }
func (c Config) GoString() string { return c.String() }

type Host struct {
	client route53API
	config Config
}

func (h *Host) String() string   { return "route53zones.Host" }
func (h *Host) GoString() string { return h.String() }

var _ zonehost.Host = (*Host)(nil)

type route53API interface {
	CreateHostedZone(context.Context, *route53.CreateHostedZoneInput, ...func(*route53.Options)) (*route53.CreateHostedZoneOutput, error)
	ListHostedZones(context.Context, *route53.ListHostedZonesInput, ...func(*route53.Options)) (*route53.ListHostedZonesOutput, error)
	DeleteHostedZone(context.Context, *route53.DeleteHostedZoneInput, ...func(*route53.Options)) (*route53.DeleteHostedZoneOutput, error)
	ListResourceRecordSets(context.Context, *route53.ListResourceRecordSetsInput, ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error)
	ChangeResourceRecordSets(context.Context, *route53.ChangeResourceRecordSetsInput, ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error)
}

// Method values keep the linker from retaining every exported SDK method when
// the console links html/template. See internal/steering/route53.go (#275).
type route53Methods struct {
	create      func(context.Context, *route53.CreateHostedZoneInput, ...func(*route53.Options)) (*route53.CreateHostedZoneOutput, error)
	listZones   func(context.Context, *route53.ListHostedZonesInput, ...func(*route53.Options)) (*route53.ListHostedZonesOutput, error)
	delete      func(context.Context, *route53.DeleteHostedZoneInput, ...func(*route53.Options)) (*route53.DeleteHostedZoneOutput, error)
	listRecords func(context.Context, *route53.ListResourceRecordSetsInput, ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error)
	change      func(context.Context, *route53.ChangeResourceRecordSetsInput, ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error)
}

func (m route53Methods) CreateHostedZone(ctx context.Context, in *route53.CreateHostedZoneInput, opts ...func(*route53.Options)) (*route53.CreateHostedZoneOutput, error) {
	return m.create(ctx, in, opts...)
}
func (m route53Methods) ListHostedZones(ctx context.Context, in *route53.ListHostedZonesInput, opts ...func(*route53.Options)) (*route53.ListHostedZonesOutput, error) {
	return m.listZones(ctx, in, opts...)
}
func (m route53Methods) DeleteHostedZone(ctx context.Context, in *route53.DeleteHostedZoneInput, opts ...func(*route53.Options)) (*route53.DeleteHostedZoneOutput, error) {
	return m.delete(ctx, in, opts...)
}
func (m route53Methods) ListResourceRecordSets(ctx context.Context, in *route53.ListResourceRecordSetsInput, opts ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error) {
	return m.listRecords(ctx, in, opts...)
}
func (m route53Methods) ChangeResourceRecordSets(ctx context.Context, in *route53.ChangeResourceRecordSetsInput, opts ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error) {
	return m.change(ctx, in, opts...)
}

func New(ctx context.Context, c Config) (*Host, error) {
	if c.AccessKeyID == "" {
		return nil, errors.New("route53zones: AccessKeyID is empty")
	}
	if c.SecretAccessKey == "" {
		return nil, errors.New("route53zones: SecretAccessKey is empty")
	}
	if c.DelegationSetID == "" || len(c.Nameservers) != 4 {
		return nil, fmt.Errorf("route53zones: delegation set and four nameservers are required")
	}
	c.Nameservers = slices.Clone(c.Nameservers)
	seen := map[string]bool{}
	for i, n := range c.Nameservers {
		n = canonical(n)
		if n == "" || strings.ContainsAny(n, " \t\r\n") || seen[n] {
			return nil, fmt.Errorf("route53zones: invalid or duplicate nameserver %q", n)
		}
		seen[n] = true
		c.Nameservers[i] = n
	}
	var opts []func(*awsconfig.LoadOptions) error
	if strings.TrimSpace(os.Getenv("AWS_REGION")) == "" && strings.TrimSpace(os.Getenv("AWS_DEFAULT_REGION")) == "" {
		opts = append(opts, awsconfig.WithRegion("us-east-1"))
	}
	cfg, err := rootaws.LoadStaticConfig(ctx, c.AccessKeyID, c.SecretAccessKey, opts...)
	if err != nil {
		return nil, fmt.Errorf("route53zones: load AWS config: %w", err)
	}
	client := route53.NewFromConfig(cfg)
	// The client holds the keys now; the stored config keeps none, so no
	// formatting of a Host can print them.
	c.AccessKeyID, c.SecretAccessKey = "", ""
	return &Host{config: c, client: route53Methods{create: client.CreateHostedZone, listZones: client.ListHostedZones, delete: client.DeleteHostedZone, listRecords: client.ListResourceRecordSets, change: client.ChangeResourceRecordSets}}, nil
}
func (h *Host) Nameservers() []string {
	ns := slices.Clone(h.config.Nameservers)
	for i, n := range ns {
		ns[i] = canonical(n)
	}
	return ns
}
func canonical(name string) string { return strings.ToLower(strings.TrimSuffix(name, ".")) }
func fqdn(name string) string      { return canonical(name) + "." }

func (h *Host) CreateZone(ctx context.Context, domain, key string) (zonehost.Zone, error) {
	domain = canonical(domain)
	if domain == "" || key == "" {
		return zonehost.Zone{}, fmt.Errorf("route53zones: domain and key are required")
	}
	out, err := h.client.CreateHostedZone(ctx, &route53.CreateHostedZoneInput{Name: aws.String(domain), CallerReference: aws.String(key), DelegationSetId: aws.String(h.config.DelegationSetID)})
	var existing *r53types.HostedZoneAlreadyExists
	var created *r53types.HostedZone
	if errors.As(err, &existing) {
		created, err = h.findByKey(ctx, domain, key)
	} else if err == nil {
		created = out.HostedZone
	}
	if err != nil {
		return zonehost.Zone{}, fmt.Errorf("route53zones: create zone: %w", err)
	}
	if created == nil || aws.ToString(created.Id) == "" {
		return zonehost.Zone{}, fmt.Errorf("route53zones: create returned no zone ID")
	}
	z := zonehost.Zone{ID: strings.TrimPrefix(aws.ToString(created.Id), "/hostedzone/"), Domain: domain}
	// Retry branding after recovering a prior create: a crash can fall between
	// CreateHostedZone and this batch, before the caller has saved the zone ID.
	if err := h.brand(ctx, z); err != nil {
		return z, err
	}
	return z, nil
}
func (h *Host) findByKey(ctx context.Context, domain, key string) (*r53types.HostedZone, error) {
	in := &route53.ListHostedZonesInput{}
	for {
		out, err := h.client.ListHostedZones(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, z := range out.HostedZones {
			if aws.ToString(z.CallerReference) != key {
				continue
			}
			if canonical(aws.ToString(z.Name)) != domain {
				return nil, fmt.Errorf("route53zones: key belongs to another domain")
			}
			return &z, nil
		}
		if !out.IsTruncated {
			break
		}
		if aws.ToString(out.NextMarker) == "" || aws.ToString(out.NextMarker) == aws.ToString(in.Marker) {
			return nil, fmt.Errorf("route53zones: invalid zone pagination cursor")
		}
		in.Marker = out.NextMarker
	}
	return nil, fmt.Errorf("route53zones: existing zone not found by caller reference")
}
func (h *Host) records(ctx context.Context, id string) ([]r53types.ResourceRecordSet, error) {
	in := &route53.ListResourceRecordSetsInput{HostedZoneId: aws.String(id)}
	var result []r53types.ResourceRecordSet
	for {
		out, err := h.client.ListResourceRecordSets(ctx, in)
		if err != nil {
			return nil, err
		}
		result = append(result, out.ResourceRecordSets...)
		if !out.IsTruncated {
			return result, nil
		}
		if aws.ToString(out.NextRecordName) == "" || (aws.ToString(in.StartRecordName) == aws.ToString(out.NextRecordName) && in.StartRecordType == out.NextRecordType && aws.ToString(in.StartRecordIdentifier) == aws.ToString(out.NextRecordIdentifier)) {
			return nil, fmt.Errorf("route53zones: invalid record pagination cursor")
		}
		in.StartRecordName = out.NextRecordName
		in.StartRecordType = out.NextRecordType
		in.StartRecordIdentifier = out.NextRecordIdentifier
	}
}
func (h *Host) change(ctx context.Context, id string, changes []r53types.Change) error {
	if len(changes) == 0 {
		return nil
	}
	_, err := h.client.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{HostedZoneId: aws.String(id), ChangeBatch: &r53types.ChangeBatch{Changes: changes}})
	if err != nil {
		return fmt.Errorf("route53zones: change records: %w", err)
	}
	return nil
}
func (h *Host) brand(ctx context.Context, z zonehost.Zone) error {
	records, err := h.records(ctx, z.ID)
	if err != nil {
		return fmt.Errorf("route53zones: read SOA: %w", err)
	}
	ns := h.Nameservers()
	if len(ns) != 4 {
		return fmt.Errorf("route53zones: four nameservers are required")
	}
	for _, r := range records {
		if canonical(aws.ToString(r.Name)) != z.Domain || r.Type != r53types.RRTypeSoa {
			continue
		}
		if len(r.ResourceRecords) != 1 {
			return fmt.Errorf("route53zones: invalid SOA")
		}
		soa := aws.ToString(r.ResourceRecords[0].Value)
		end := strings.IndexAny(soa, " \t\r\n")
		if end < 1 || len(strings.Fields(soa)) != 7 {
			return fmt.Errorf("route53zones: invalid SOA value")
		}
		r.ResourceRecords = []r53types.ResourceRecord{{Value: aws.String(fqdn(ns[0]) + soa[end:])}}
		names := r53types.ResourceRecordSet{Name: aws.String(fqdn(z.Domain)), Type: r53types.RRTypeNs, TTL: aws.Int64(172800)}
		for _, n := range ns {
			names.ResourceRecords = append(names.ResourceRecords, r53types.ResourceRecord{Value: aws.String(fqdn(n))})
		}
		return h.change(ctx, z.ID, []r53types.Change{{Action: r53types.ChangeActionUpsert, ResourceRecordSet: &r}, {Action: r53types.ChangeActionUpsert, ResourceRecordSet: &names}})
	}
	return fmt.Errorf("route53zones: zone has no apex SOA")
}

func owned(z zonehost.Zone, r r53types.ResourceRecordSet) bool {
	name := canonical(aws.ToString(r.Name))
	apex := canonical(z.Domain)
	return (r.Type == r53types.RRTypeA && (name == apex || name == "www."+apex)) ||
		(r.Type == r53types.RRTypeTxt && (name == domains.ChallengeName(apex) || name == domains.ChallengeName("www."+apex)))
}

type recordKey struct {
	name string
	typ  r53types.RRType
	id   string
}

func identity(r r53types.ResourceRecordSet) recordKey {
	return recordKey{canonical(aws.ToString(r.Name)), r.Type, aws.ToString(r.SetIdentifier)}
}

func (h *Host) SetManaged(ctx context.Context, z zonehost.Zone, m zonehost.ManagedSet) error {
	if err := m.ValidateForZone(z); err != nil {
		return err
	}
	desired := managedRecords(z, m)
	wanted := map[recordKey]bool{}
	for _, r := range desired {
		wanted[identity(r)] = true
	}
	records, err := h.records(ctx, z.ID)
	if err != nil {
		return fmt.Errorf("route53zones: list managed records: %w", err)
	}
	var changes []r53types.Change
	for _, r := range records {
		if owned(z, r) && !wanted[identity(r)] {
			changes = append(changes, r53types.Change{Action: r53types.ChangeActionDelete, ResourceRecordSet: &r})
		}
	}
	aliasesFirst(changes)
	for _, r := range desired {
		changes = append(changes, r53types.Change{Action: r53types.ChangeActionUpsert, ResourceRecordSet: &r})
	}
	return h.change(ctx, z.ID, changes)
}
func managedRecords(z zonehost.Zone, m zonehost.ManagedSet) []r53types.ResourceRecordSet {
	var records []r53types.ResourceRecordSet
	if len(m.Apex) == 0 {
		// Unpointed: Validate allows no www or TXT here, so nothing is wanted
		// and SetManaged deletes every owned set.
		return nil
	}
	if m.Apex[0].Region == "" {
		r := r53types.ResourceRecordSet{Name: aws.String(fqdn(z.Domain)), Type: r53types.RRTypeA, TTL: aws.Int64(300)}
		for _, a := range m.Apex {
			r.ResourceRecords = append(r.ResourceRecords, r53types.ResourceRecord{Value: aws.String(a.IP)})
		}
		records = append(records, r)
	} else {
		for _, a := range m.Apex {
			r := r53types.ResourceRecordSet{Name: aws.String(fqdn(z.Domain)), Type: r53types.RRTypeA, TTL: aws.Int64(60), SetIdentifier: aws.String(a.SetID), Region: r53types.ResourceRecordSetRegion(a.Region), ResourceRecords: []r53types.ResourceRecord{{Value: aws.String(a.IP)}}}
			if a.HealthCheckID != "" {
				r.HealthCheckId = aws.String(a.HealthCheckID)
			}
			records = append(records, r)
		}
	}
	if m.WWW {
		records = append(records, r53types.ResourceRecordSet{Name: aws.String(fqdn("www." + canonical(z.Domain))), Type: r53types.RRTypeA, AliasTarget: &r53types.AliasTarget{DNSName: aws.String(fqdn(z.Domain)), HostedZoneId: aws.String(z.ID), EvaluateTargetHealth: true}})
	}
	txtIndex := map[string]int{}
	for _, txt := range m.TXT {
		name := fqdn(txt.Name)
		i, ok := txtIndex[name]
		if !ok {
			i = len(records)
			txtIndex[name] = i
			records = append(records, r53types.ResourceRecordSet{Name: aws.String(name), Type: r53types.RRTypeTxt, TTL: aws.Int64(300)})
		}
		records[i].ResourceRecords = append(records[i].ResourceRecords, r53types.ResourceRecord{Value: aws.String(strconv.Quote(txt.Value))})
	}
	return records
}

// aliasesFirst orders deletes so every alias record goes before the
// records it may target (the www alias before the apex A sets), keeping
// the listing's order otherwise. Route 53 applies a batch as one change,
// so this is hardening, not a known rejection.
func aliasesFirst(deletes []r53types.Change) {
	plain := func(c r53types.Change) int {
		if c.ResourceRecordSet.AliasTarget != nil {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(deletes, func(a, b r53types.Change) int { return plain(a) - plain(b) })
}

// DeleteZone destroys all contents, including customer and email records.
// Only the zone's own SOA and NS remain for DeleteHostedZone to remove.
func (h *Host) DeleteZone(ctx context.Context, z zonehost.Zone) error {
	records, err := h.records(ctx, z.ID)
	if noSuchZone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("route53zones: list zone for deletion: %w", err)
	}
	var changes []r53types.Change
	for _, r := range records {
		if canonical(aws.ToString(r.Name)) == canonical(z.Domain) && (r.Type == r53types.RRTypeSoa || r.Type == r53types.RRTypeNs) {
			continue
		}
		changes = append(changes, r53types.Change{Action: r53types.ChangeActionDelete, ResourceRecordSet: &r})
	}
	aliasesFirst(changes)
	// Keep teardown batches within the API's 1,000 resource-record limit.
	for len(changes) > 0 {
		end, count := 0, 0
		for end < len(changes) {
			n := max(1, len(changes[end].ResourceRecordSet.ResourceRecords))
			if count+n > 1000 {
				break
			}
			count += n
			end++
		}
		if end == 0 {
			return fmt.Errorf("route53zones: record set exceeds the deletion batch limit")
		}
		err := h.change(ctx, z.ID, changes[:end])
		if noSuchZone(err) {
			return nil
		}
		if err != nil {
			return err
		}
		changes = changes[end:]
	}
	_, err = h.client.DeleteHostedZone(ctx, &route53.DeleteHostedZoneInput{Id: aws.String(z.ID)})
	if noSuchZone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("route53zones: delete zone: %w", err)
	}
	return nil
}
func noSuchZone(err error) bool {
	var missing *r53types.NoSuchHostedZone
	return errors.As(err, &missing)
}

type steered struct{ host *Host }

func (h *Host) Steered() zonehost.ApexSource { return steered{host: h} }
func (s steered) ApexTargets(ctx context.Context) ([]zonehost.ApexTarget, error) {
	h := s.host
	if h.config.SteeringZoneID == "" || h.config.SteeringHost == "" {
		return nil, fmt.Errorf("route53zones: steering zone and host are required")
	}
	records, err := h.records(ctx, h.config.SteeringZoneID)
	if err != nil {
		return nil, fmt.Errorf("route53zones: read steering records: %w", err)
	}
	var targets []zonehost.ApexTarget
	for _, r := range records {
		if canonical(aws.ToString(r.Name)) != canonical(h.config.SteeringHost) || r.Type != r53types.RRTypeA {
			continue
		}
		if r.AliasTarget != nil || len(r.ResourceRecords) != 1 {
			return nil, fmt.Errorf("route53zones: steering A set must contain one address")
		}
		targets = append(targets, zonehost.ApexTarget{IP: aws.ToString(r.ResourceRecords[0].Value), Region: string(r.Region), SetID: aws.ToString(r.SetIdentifier), HealthCheckID: aws.ToString(r.HealthCheckId)})
	}
	// An empty set is valid (unpointed) but never a steering answer.
	if len(targets) == 0 {
		return nil, fmt.Errorf("route53zones: steering host has no A records")
	}
	if err := (zonehost.ManagedSet{Apex: targets}).Validate(); err != nil {
		return nil, fmt.Errorf("route53zones: invalid steering targets: %w", err)
	}
	return targets, nil
}
