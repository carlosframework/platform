package secretstatus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/secretseal"
)

// appsPrefix is where every app's bundles live: apps/<account>/<app>/.
const appsPrefix = "apps/"

// claimOrder is ByClaim's row order.
var claimOrder = []string{HolderDeployment, HolderFleetHistory, HolderNone, HolderUnrecognised, HolderOtherKey}

// Build walks every app's config bundles in src.Store and reports their
// secrets. It reads with Store.ListDirs, Store.List and the appconfig
// readers, and writes nothing.
//
// It returns an error, a *ListError, only when the top-level listing of
// apps/ fails. Everything else it cannot read, or will not read because
// its key has the wrong shape, is a NotRead and the walk goes on. A key's
// shape is checked on the raw key before anything reads it.
func Build(ctx context.Context, src Source) (Report, error) {
	dirs, err := src.Store.ListDirs(ctx, appsPrefix)
	if err != nil {
		return Report{}, &ListError{Folder: appsPrefix, Err: err}
	}
	b := &builder{
		src:    src,
		claims: map[string]*Counts{},
		r: Report{
			ByClaim:      []ClaimRow{},
			V1:           []VarRef{},
			NotRead:      append([]NotRead{}, src.Unread...),
			StaleWriters: StaleWritersUnknown,
			NotMeasured: []string{
				NotMeasuredEscrow, NotMeasuredPlacement, NotMeasuredVersions, NotMeasuredDBR1, NotMeasuredKeymail,
			},
		},
	}
	if !src.Keys.None() {
		b.r.Verified = &Verified{Failed: []VarRef{}, Mismatched: []VarRef{}}
		if p := src.Keys.P256(); p != nil {
			b.heldP256 = appconfig.KeyFingerprint(p.PublicKey())
		}
	}
	slices.Sort(dirs)
	for _, dir := range dirs {
		acct, ok := child(dir, appsPrefix)
		if !ok || !controlname.ValidAccount(acct) {
			b.notRead("", ReasonNotAppPath)
			continue
		}
		apps, err := src.Store.ListDirs(ctx, dir)
		if err != nil {
			b.notRead(acct, ReasonUnreadable)
			continue
		}
		slices.Sort(apps)
		for _, appDir := range apps {
			app, ok := child(appDir, dir)
			if !ok || !controlname.ValidApp(app) {
				b.notRead("", ReasonNotAppPath)
				continue
			}
			b.app(ctx, acct, app)
		}
	}
	for _, h := range claimOrder {
		c, ok := b.claims[h]
		if !ok {
			continue
		}
		row := ClaimRow{Holder: h, Counts: *c}
		if h == HolderDeployment {
			row.Fingerprint = src.DeploymentFP
		}
		b.r.ByClaim = append(b.r.ByClaim, row)
	}
	return b.r, nil
}

// child is the one name a ListDirs result adds below prefix, false when the
// result is not exactly prefix + name + "/".
func child(dir, prefix string) (string, bool) {
	rest, ok := strings.CutPrefix(dir, prefix)
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(rest, "/")
	if !ok || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return name, true
}

type builder struct {
	src      Source
	r        Report
	claims   map[string]*Counts
	heldP256 string // the fingerprint of src.Keys.P256(), "" when not held

	// With src.LocalStore: every key under apps/, sorted, from the one
	// listing (listed when the first app needs it), or that listing's
	// error.
	listed    bool
	localKeys []string
	localErr  error
}

// list is Store.List(ctx, prefix), or for a local store the keys of the one
// apps/ listing that start with prefix: the same keys, since a directory
// store's List filters its whole-tree walk by prefix the same way.
func (b *builder) list(ctx context.Context, prefix string) ([]string, error) {
	if !b.src.LocalStore {
		return b.src.Store.List(ctx, prefix)
	}
	if !b.listed {
		b.listed = true
		b.localKeys, b.localErr = b.src.Store.List(ctx, appsPrefix)
		slices.Sort(b.localKeys)
	}
	if b.localErr != nil {
		return nil, b.localErr
	}
	i, _ := slices.BinarySearch(b.localKeys, prefix)
	j := i
	for j < len(b.localKeys) && strings.HasPrefix(b.localKeys[j], prefix) {
		j++
	}
	return slices.Clone(b.localKeys[i:j]), nil
}

func (b *builder) notRead(what string, reason Reason) {
	b.r.NotRead = append(b.r.NotRead, NotRead{What: what, Reason: reason})
}

// app reads one app's default bundle, its environments and its instance
// overlays.
func (b *builder) app(ctx context.Context, acct, app string) {
	st := b.src.Store
	label := acct + "/" + app
	if m, err := appconfig.Get(ctx, st, acct, app); err != nil {
		b.notRead(label+" default", ReasonUnreadable)
	} else {
		b.bundle(acct, app, "default", m)
	}

	b.each(ctx, appconfig.EnvironmentsPrefix(acct, app), label+" environments/", label, ReasonNotEnvBundle, func(rest string) {
		name, ok := strings.CutSuffix(rest, ".json")
		switch {
		case !ok && appconfig.ValidEnvironmentName(rest):
			// Named like a bundle but stored without .json. ListEnvironments
			// would trim a suffix that is not there and read prod.json for
			// it; here it is reported and never read.
			b.notRead(fmt.Sprintf("%s environment %q", label, rest), ReasonEnvNoJSON)
			return
		case !ok || !appconfig.ValidEnvironmentName(name):
			b.notRead(label, ReasonNotEnvBundle)
			return
		}
		bundle := "environment " + name
		m, _, found, err := appconfig.GetEnvironment(ctx, st, acct, app, name)
		switch {
		case err != nil:
			b.notRead(label+" "+bundle, ReasonUnreadable)
		case found:
			b.bundle(acct, app, bundle, m)
		}
	})

	b.each(ctx, appconfig.InstancesConfigPrefix(acct, app), label+" instances-config/", label, ReasonNotOverlay, func(rest string) {
		host, ok := strings.CutSuffix(rest, ".json")
		if !ok || !appconfig.ValidInstanceHost(host) {
			b.notRead(label, ReasonNotOverlay)
			return
		}
		bundle := "instance " + host
		m, _, found, err := appconfig.LoadInstanceConfig(ctx, st, acct, app, host)
		switch {
		case err != nil:
			b.notRead(label+" "+bundle, ReasonUnreadable)
		case found:
			b.bundle(acct, app, bundle, m)
		}
	})
}

// each lists prefix and hands read the rest of every key below it that
// holds no "/". A key with one is a NotRead{label, badShape}; a failed
// listing is one NotRead{folder, ReasonUnreadable}.
func (b *builder) each(ctx context.Context, prefix, folder, label string, badShape Reason, read func(rest string)) {
	keys, err := b.list(ctx, prefix)
	if err != nil {
		b.notRead(folder, ReasonUnreadable)
		return
	}
	slices.Sort(keys)
	for _, key := range keys {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok || strings.Contains(rest, "/") {
			b.notRead(label, badShape)
			continue
		}
		read(rest)
	}
}

// bundle counts, groups, lists and verifies one bundle's secrets.
func (b *builder) bundle(acct, app, bundle string, m *appconfig.Manifest) {
	names := make([]string, 0, len(m.Vars))
	for k := range m.Vars {
		names = append(names, k)
	}
	slices.Sort(names)
	badName := false
	for _, k := range names {
		v := m.Vars[k]
		if v.Kind != "secret" {
			continue
		}
		ver := appconfig.ClassifyEnvelope(v.Envelope)
		add(&b.r.Config, ver)
		h := b.holder(v.SealedTo)
		if b.claims[h] == nil {
			b.claims[h] = &Counts{}
		}
		add(b.claims[h], ver)
		if !appconfig.ValidVarName(k) {
			// Counted above; never named, listed or opened.
			badName = true
			continue
		}
		ref := VarRef{Account: acct, App: app, Bundle: bundle, Var: k}
		if ver == appconfig.EnvelopeV1 {
			b.r.V1 = append(b.r.V1, ref)
		}
		if b.r.Verified != nil {
			b.verify(ref, ver, v)
		}
	}
	if badName {
		b.notRead(acct+"/"+app+" "+bundle, ReasonBadVar)
	}
}

func add(c *Counts, v appconfig.EnvelopeVersion) {
	switch v {
	case appconfig.EnvelopeV1:
		c.V1++
	case appconfig.EnvelopeCSB2:
		c.CSB2++
	case appconfig.EnvelopeCSB3:
		c.CSB3++
	default:
		c.Other++
	}
}

// holder is the ClaimRow a secret's sealed_to puts it in. A claim that is
// not a well-formed fingerprint goes no further, so it never matches
// anything and is never stored.
func (b *builder) holder(claim string) string {
	switch {
	case claim == "":
		return HolderNone
	case !secretseal.ValidFingerprint(claim):
		return HolderUnrecognised
	case claim == b.src.DeploymentFP:
		return HolderDeployment
	case b.src.FleetFPs[claim]:
		return HolderFleetHistory
	}
	return HolderOtherKey
}

// verify tries one secret with the keys in this terminal. A malformed or
// unknown envelope is not opened. Then the key its version needs: none
// held is NoKey. A v1 or CSB2 secret whose non-empty claim is not the held
// P-256 key is Mismatched without opening; OpenKeys makes the same check
// for CSB3. An unclaimed secret is never Mismatched. The plaintext is
// cleared at once and nothing derived from it is kept.
func (b *builder) verify(ref VarRef, ver appconfig.EnvelopeVersion, v appconfig.Var) {
	vr, keys := b.r.Verified, b.src.Keys
	// A var with a copy sealed for the P-256 key held here (Var.SealedAlso,
	// a region's key) is verified by that copy, as a box holding the key
	// would read it: always CSB2, and claimed for the held key.
	claim := v.SealedTo
	if env, c := v.EnvelopeFor(keys); env != v.Envelope {
		ver, claim = appconfig.EnvelopeVersionOf(env), c
	}
	switch ver {
	case appconfig.EnvelopeV1, appconfig.EnvelopeCSB2:
		if keys.P256() == nil {
			vr.NoKey++
			return
		}
		if claim != "" && claim != b.heldP256 {
			vr.Mismatched = append(vr.Mismatched, ref)
			return
		}
	case appconfig.EnvelopeCSB3:
		if keys.KEM() == nil {
			vr.NoKey++
			return
		}
	default:
		return
	}
	plain, err := appconfig.OpenVar(keys, appconfig.Binding{Account: ref.Account, App: ref.App}, v)
	clear(plain)
	var mismatch *appconfig.RecipientMismatchError
	switch {
	case errors.As(err, &mismatch):
		vr.Mismatched = append(vr.Mismatched, ref)
	case err != nil:
		vr.Failed = append(vr.Failed, ref)
	default:
		vr.Opened++
	}
}
