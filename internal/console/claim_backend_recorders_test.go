package console

import (
	"context"
	"encoding/json"
	"time"

	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/objstore"
)

type StoreProvisionerBoundary struct {
	raw   objstore.Provisioner
	check hostops.MutationCheck
}

func NewStoreProvisionerBoundary(raw objstore.Provisioner, check hostops.MutationCheck) (objstore.Provisioner, error) {
	if raw == nil || check == nil {
		return nil, hostops.ErrContract
	}
	return &StoreProvisionerBoundary{raw: raw, check: check}, nil
}

var _ objstore.Provisioner = (*StoreProvisionerBoundary)(nil)

func (w *StoreProvisionerBoundary) EnsureBucket(ctx context.Context, name string) (string, error) {
	body, err := json.Marshal(map[string]any{"name": name})
	if err != nil {
		return "", err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "EnsureBucket", Key: name, After: body})
	if err != nil {
		return "", err
	}
	return w.raw.EnsureBucket(ctx, name)
}
func (w *StoreProvisionerBoundary) EnsureUser(ctx context.Context, name string, path string, bucketARN string, deny *objstore.DenyTag, mode objstore.DenyMode) (string, error) {
	body, err := json.Marshal(map[string]any{"name": name, "path": path, "bucketARN": bucketARN, "deny": deny})
	if err != nil {
		return "", err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "EnsureUser", Key: name, After: body})
	if err != nil {
		return "", err
	}
	return w.raw.EnsureUser(ctx, name, path, bucketARN, deny, mode)
}
func (w *StoreProvisionerBoundary) MintKey(ctx context.Context, user string) (string, string, error) {
	body, err := json.Marshal(map[string]any{"user": user})
	if err != nil {
		return "", "", err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "MintKey", Key: user, After: body})
	if err != nil {
		return "", "", err
	}
	return w.raw.MintKey(ctx, user)
}
func (w *StoreProvisionerBoundary) DeleteKey(ctx context.Context, user string, id string) error {
	body, err := json.Marshal(map[string]any{"user": user, "id": id})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "DeleteKey", Key: user, After: body})
	if err != nil {
		return err
	}
	return w.raw.DeleteKey(ctx, user, id)
}
func (w *StoreProvisionerBoundary) ReapKeys(ctx context.Context, user string, keep []string) error {
	body, err := json.Marshal(map[string]any{"user": user, "keep": keep})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "ReapKeys", Key: user, After: body})
	if err != nil {
		return err
	}
	return w.raw.ReapKeys(ctx, user, keep)
}
func (w *StoreProvisionerBoundary) EmptyBucket(ctx context.Context, name string) error {
	body, err := json.Marshal(map[string]any{"name": name})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "EmptyBucket", Key: name, After: body})
	if err != nil {
		return err
	}
	return w.raw.EmptyBucket(ctx, name)
}
func (w *StoreProvisionerBoundary) DeleteBucket(ctx context.Context, name string) error {
	body, err := json.Marshal(map[string]any{"name": name})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "DeleteBucket", Key: name, After: body})
	if err != nil {
		return err
	}
	return w.raw.DeleteBucket(ctx, name)
}
func (w *StoreProvisionerBoundary) DeleteUser(ctx context.Context, user string) error {
	body, err := json.Marshal(map[string]any{"user": user})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "DeleteUser", Key: user, After: body})
	if err != nil {
		return err
	}
	return w.raw.DeleteUser(ctx, user)
}
func (w *StoreProvisionerBoundary) EnsureWriter(ctx context.Context, name, path, policy string) error {
	body, err := json.Marshal(map[string]any{"name": name, "path": path, "policy": policy})
	if err != nil {
		return err
	}
	if err := w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "EnsureWriter", Key: name, After: body}); err != nil {
		return err
	}
	return w.raw.EnsureWriter(ctx, name, path, policy)
}
func (w *StoreProvisionerBoundary) MintSession(ctx context.Context, user string, scope objstore.WriteScope, ttl time.Duration) (objstore.Session, error) {
	body, err := json.Marshal(map[string]any{"user": user, "scope": scope, "ttl": ttl.String()})
	if err != nil {
		return objstore.Session{}, err
	}
	if err := w.check(ctx, hostops.MutationTarget{Surface: "objstore.Provisioner", Method: "MintSession", Key: user, After: body}); err != nil {
		return objstore.Session{}, err
	}
	return w.raw.MintSession(ctx, user, scope, ttl)
}

type ScannerBoundary struct {
	raw   objstore.Scanner
	check hostops.MutationCheck
}

func NewScannerBoundary(raw objstore.Scanner, check hostops.MutationCheck) (objstore.Scanner, error) {
	if raw == nil || check == nil {
		return nil, hostops.ErrContract
	}
	return &ScannerBoundary{raw: raw, check: check}, nil
}

var _ objstore.Scanner = (*ScannerBoundary)(nil)

func (w *ScannerBoundary) EnsureEnabled(ctx context.Context, bucket string) error {
	body, err := json.Marshal(map[string]any{"bucket": bucket})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Scanner", Method: "EnsureEnabled", Key: bucket, After: body})
	if err != nil {
		return err
	}
	return w.raw.EnsureEnabled(ctx, bucket)
}
func (w *ScannerBoundary) EnsureDisabled(ctx context.Context, bucket string) error {
	body, err := json.Marshal(map[string]any{"bucket": bucket})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Scanner", Method: "EnsureDisabled", Key: bucket, After: body})
	if err != nil {
		return err
	}
	return w.raw.EnsureDisabled(ctx, bucket)
}
func (w *ScannerBoundary) Verdict(ctx context.Context, bucket string, key string, version string) (objstore.Verdict, error) {
	return w.raw.Verdict(ctx, bucket, key, version)
}
func (w *ScannerBoundary) Status(ctx context.Context, bucket string, key string) (objstore.Verdict, objstore.ScanObject, error) {
	return w.raw.Status(ctx, bucket, key)
}
func (w *ScannerBoundary) Scan(ctx context.Context, bucket string, key string, version string, size int64) (objstore.Verdict, bool, error) {
	body, err := json.Marshal(map[string]any{"bucket": bucket, "key": key, "version": version, "size": size})
	if err != nil {
		return objstore.VerdictUnknown, false, err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "objstore.Scanner", Method: "Scan", Key: bucket, After: body})
	if err != nil {
		return objstore.VerdictUnknown, false, err
	}
	return w.raw.Scan(ctx, bucket, key, version, size)
}
func (w *ScannerBoundary) Enforcement() objstore.DenyTag {
	return w.raw.Enforcement()
}
func (w *ScannerBoundary) Capacity(ctx context.Context) (int, int, error) {
	return w.raw.Capacity(ctx)
}
func (w *ScannerBoundary) Provenance(ctx context.Context) (string, string, error) {
	return w.raw.Provenance(ctx)
}

type MailProvisionerBoundary struct {
	raw   mail.Provisioner
	check hostops.MutationCheck
}

func NewMailProvisionerBoundary(raw mail.Provisioner, check hostops.MutationCheck) (mail.Provisioner, error) {
	if raw == nil || check == nil {
		return nil, hostops.ErrContract
	}
	return &MailProvisionerBoundary{raw: raw, check: check}, nil
}

var _ mail.Provisioner = (*MailProvisionerBoundary)(nil)

func (w *MailProvisionerBoundary) EnsureTenant(ctx context.Context, name string) error {
	body, err := json.Marshal(map[string]any{"name": name})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "EnsureTenant", Key: name, After: body})
	if err != nil {
		return err
	}
	return w.raw.EnsureTenant(ctx, name)
}
func (w *MailProvisionerBoundary) EnsureConfigSet(ctx context.Context, region string, name string, snsTopicARN string) error {
	body, err := json.Marshal(map[string]any{"region": region, "name": name, "snsTopicARN": snsTopicARN})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "EnsureConfigSet", Key: region, After: body})
	if err != nil {
		return err
	}
	return w.raw.EnsureConfigSet(ctx, region, name, snsTopicARN)
}
func (w *MailProvisionerBoundary) SetIdentityConfigSet(ctx context.Context, region string, domain string, configSet string) error {
	body, err := json.Marshal(map[string]any{"region": region, "domain": domain, "configSet": configSet})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "SetIdentityConfigSet", Key: region, After: body})
	if err != nil {
		return err
	}
	return w.raw.SetIdentityConfigSet(ctx, region, domain, configSet)
}
func (w *MailProvisionerBoundary) AssociateTenantResource(ctx context.Context, tenant string, resourceARN string) error {
	body, err := json.Marshal(map[string]any{"tenant": tenant, "resourceARN": resourceARN})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "AssociateTenantResource", Key: tenant, After: body})
	if err != nil {
		return err
	}
	return w.raw.AssociateTenantResource(ctx, tenant, resourceARN)
}
func (w *MailProvisionerBoundary) DisassociateTenantResource(ctx context.Context, tenant string, resourceARN string) error {
	body, err := json.Marshal(map[string]any{"tenant": tenant, "resourceARN": resourceARN})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "DisassociateTenantResource", Key: tenant, After: body})
	if err != nil {
		return err
	}
	return w.raw.DisassociateTenantResource(ctx, tenant, resourceARN)
}
func (w *MailProvisionerBoundary) EnsureIdentity(ctx context.Context, region string, domain string, mailFrom string, adopt bool) (mail.Identity, error) {
	body, err := json.Marshal(map[string]any{"region": region, "domain": domain, "mailFrom": mailFrom, "adopt": adopt})
	if err != nil {
		return mail.Identity{}, err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "EnsureIdentity", Key: region, After: body})
	if err != nil {
		return mail.Identity{}, err
	}
	return w.raw.EnsureIdentity(ctx, region, domain, mailFrom, adopt)
}
func (w *MailProvisionerBoundary) IdentityStatus(ctx context.Context, region string, domain string) (mail.Status, error) {
	return w.raw.IdentityStatus(ctx, region, domain)
}
func (w *MailProvisionerBoundary) KeyState(ctx context.Context, user, keyID string) (mail.KeyState, error) {
	return w.raw.KeyState(ctx, user, keyID)
}
func (w *MailProvisionerBoundary) DeleteIdentity(ctx context.Context, region string, domain string) error {
	body, err := json.Marshal(map[string]any{"region": region, "domain": domain})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "DeleteIdentity", Key: region, After: body})
	if err != nil {
		return err
	}
	return w.raw.DeleteIdentity(ctx, region, domain)
}
func (w *MailProvisionerBoundary) EnsureUser(ctx context.Context, name string, path string, identityARNs []string, configSetARNs []string, domains []string) (string, error) {
	body, err := json.Marshal(map[string]any{"name": name, "path": path, "identityARNs": identityARNs, "configSetARNs": configSetARNs, "domains": domains})
	if err != nil {
		return "", err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "EnsureUser", Key: name, After: body})
	if err != nil {
		return "", err
	}
	return w.raw.EnsureUser(ctx, name, path, identityARNs, configSetARNs, domains)
}
func (w *MailProvisionerBoundary) MintKey(ctx context.Context, user string) (string, string, error) {
	body, err := json.Marshal(map[string]any{"user": user})
	if err != nil {
		return "", "", err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "MintKey", Key: user, After: body})
	if err != nil {
		return "", "", err
	}
	return w.raw.MintKey(ctx, user)
}
func (w *MailProvisionerBoundary) SetKeyActive(ctx context.Context, user string, keyID string, active bool) error {
	body, err := json.Marshal(map[string]any{"user": user, "keyID": keyID, "active": active})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "SetKeyActive", Key: user, After: body})
	if err != nil {
		return err
	}
	return w.raw.SetKeyActive(ctx, user, keyID, active)
}
func (w *MailProvisionerBoundary) DeleteKey(ctx context.Context, user string, keyID string) error {
	body, err := json.Marshal(map[string]any{"user": user, "keyID": keyID})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "DeleteKey", Key: user, After: body})
	if err != nil {
		return err
	}
	return w.raw.DeleteKey(ctx, user, keyID)
}
func (w *MailProvisionerBoundary) ReapKeys(ctx context.Context, user string, keep []string) error {
	body, err := json.Marshal(map[string]any{"user": user, "keep": keep})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "ReapKeys", Key: user, After: body})
	if err != nil {
		return err
	}
	return w.raw.ReapKeys(ctx, user, keep)
}
func (w *MailProvisionerBoundary) DeleteUser(ctx context.Context, user string) error {
	body, err := json.Marshal(map[string]any{"user": user})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "mail.Provisioner", Method: "DeleteUser", Key: user, After: body})
	if err != nil {
		return err
	}
	return w.raw.DeleteUser(ctx, user)
}

type DNSWriterBoundary struct {
	raw   dnsrec.Writer
	check hostops.MutationCheck
}

func NewDNSWriterBoundary(raw dnsrec.Writer, check hostops.MutationCheck) (dnsrec.Writer, error) {
	if raw == nil || check == nil {
		return nil, hostops.ErrContract
	}
	return &DNSWriterBoundary{raw: raw, check: check}, nil
}

var _ dnsrec.Writer = (*DNSWriterBoundary)(nil)

func (w *DNSWriterBoundary) EnsureRecord(ctx context.Context, r dnsrec.Record) error {
	body, err := json.Marshal(map[string]any{"r": r})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "dnsrec.Writer", Method: "EnsureRecord", Key: "", After: body})
	if err != nil {
		return err
	}
	return w.raw.EnsureRecord(ctx, r)
}
func (w *DNSWriterBoundary) DeleteRecord(ctx context.Context, r dnsrec.Record) error {
	body, err := json.Marshal(map[string]any{"r": r})
	if err != nil {
		return err
	}
	err = w.check(ctx, hostops.MutationTarget{Surface: "dnsrec.Writer", Method: "DeleteRecord", Key: "", After: body})
	if err != nil {
		return err
	}
	return w.raw.DeleteRecord(ctx, r)
}
