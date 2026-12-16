package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// configSnapshot is the config bundles and records a migration copies,
// keyed by source key: the bytes read and validated, once, before anything
// was written (hunt H3-M3, rounds 2 and 3; records: refuseSigninRecords).
type configSnapshot map[string][]byte

// source is the bytes the migration copies for the object at key: the
// snapshot's for a config bundle or a record, which is never read again,
// and the store's for anything else.
func (s configSnapshot) source(ctx context.Context, store release.Store, key string) ([]byte, error) {
	if body, ok := s[key]; ok {
		return body, nil
	}
	body, _, err := store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("accounts migrate: read %s: %w", key, err)
	}
	return body, nil
}

// snapshotConfig reads every config bundle the plan copies (the default
// bundle, every environment, every instance layer) once, and refuses the
// plan if any of them holds a bound secret.
//
// A v2 envelope is sealed to the (account, app) whose config holds it, and
// authenticates that pair (appconfig.Open). The migration copies config
// byte for byte and then stamps the destination account on the app's
// routes, so every box would render the copy as to/app and every bound
// secret in it would fail to open: the app's whole config stalls.
// Re-sealing needs the deployment's private key, which this verb does not
// hold and must not, so it refuses instead, naming each such secret and
// how to remove it, before anything is written.
//
// The returned snapshot is what the copy writes (copyMigrationPlan), so the
// bytes validated are the bytes copied: a bound secret written to the
// source after this read is not in the copy (reportConfigChanged says so).
// A v1 envelope opens under any account and travels as before. A bundle
// that does not parse holds nothing this can refuse and is copied as read.
//
// records is the plan's record bodies as refuseSigninRecords read and
// judged them; they join the snapshot, so the copy writes those bytes too.
func snapshotConfig(ctx context.Context, store release.Store, app, from, to string, plan []copyOp, records map[string][]byte) (configSnapshot, error) {
	snap := configSnapshot{}
	for key, body := range records {
		snap[key] = body
	}
	var refused []string
	for _, c := range plan {
		b, ok := configBundleAt(to, app, c.to)
		if c.pointer || !ok {
			continue
		}
		body, _, err := store.Get(ctx, c.from)
		if err != nil {
			return nil, fmt.Errorf("accounts migrate: read %s: %w", c.from, err)
		}
		snap[c.from] = body
		if names := boundSecrets(body); len(names) > 0 {
			refused = append(refused, "  "+b.recovery(app, from, to, c.from, names))
		}
	}
	if len(refused) == 0 {
		return snap, nil
	}
	sort.Strings(refused)
	return nil, fmt.Errorf("accounts migrate: %s holds secrets that open only for the account and app they\n"+
		"were sealed to, so copies under %s would not open there. Nothing was copied.\n"+
		"Remove them, run the migration, then set them again under %s:\n%s",
		app, to, to, strings.Join(refused, "\n"))
}

// boundSecrets is the sorted names of body's secrets that are v2 (bound)
// envelopes, read off the prefix with no key.
func boundSecrets(body []byte) []string {
	var m appconfig.Manifest
	if json.Unmarshal(body, &m) != nil {
		return nil
	}
	var names []string
	for _, name := range m.SortedKeys() {
		if v := m.Vars[name]; v.Kind == "secret" && appconfig.EnvelopeBound(v.Envelope) {
			names = append(names, name)
		}
	}
	return names
}

// configBundle is one of an app's config bundles: the default (env and
// instance both empty), a named environment, or one instance's layer.
type configBundle struct{ env, instance string }

// configBundleAt reports whether key, a destination key of the plan, is one
// of app's config bundles under to, and which.
func configBundleAt(to, app, key string) (configBundle, bool) {
	envs, insts := appconfig.EnvironmentsPrefix(to, app), appconfig.InstancesConfigPrefix(to, app)
	switch {
	case key == appconfig.Key(to, app):
		return configBundle{}, true
	case strings.HasPrefix(key, envs):
		return configBundle{env: strings.TrimSuffix(strings.TrimPrefix(key, envs), ".json")}, true
	case strings.HasPrefix(key, insts):
		return configBundle{instance: strings.TrimSuffix(strings.TrimPrefix(key, insts), ".json")}, true
	}
	return configBundle{}, false
}

// recovery is the refusal's line for one bundle: where the secrets sit and
// how to remove them from the object that holds them, key. It is derived
// from key, not from the plan's account: a plan can take objects from the
// legacy, account-less keys (apps/<app>/…), alone (--from legacy) or beside
// the qualified ones (the default plan), and `carlos secrets unset` always
// edits the qualified apps/<account>/<app>/ bundle, so for a legacy key it
// would miss the blocker and could remove a same-named secret elsewhere.
// It selects the default bundle or a named environment; nothing in the CLI
// or the console removes or sets a var in one instance's layer
// (appconfig.ApplyInstance has no door). For a legacy key or an instance
// layer the line says so and names the object.
func (b configBundle) recovery(app, from, to, key string, names []string) string {
	list := strings.Join(names, " ")
	qualified := from != release.LegacySource && strings.HasPrefix(key, release.AppPrefix(from, app))
	switch {
	case b.instance != "":
		return fmt.Sprintf("instance %s (%s): no carlos command sets or removes an instance's own secrets, so an operator must remove them by hand from %s and restore them under %s after the migration",
			b.instance, list, key, to)
	case !qualified:
		return fmt.Sprintf("%s (%s): %s is a legacy key, which carlos secrets unset cannot edit, so an operator must remove them by hand from it",
			b.label(), list, key)
	case b.env != "":
		return fmt.Sprintf("environment %s (%s): carlos secrets unset --account %s --app %s --environment %s %s",
			b.env, list, from, app, b.env, list)
	}
	return fmt.Sprintf("default config (%s): carlos secrets unset --account %s --app %s %s", list, from, app, list)
}

// label names a bundle in the refusal.
func (b configBundle) label() string {
	switch {
	case b.instance != "":
		return "instance " + b.instance
	case b.env != "":
		return "environment " + b.env
	}
	return "default config"
}

// configChangedSince compares each snapshotted source key with what it
// holds now. changed is the keys whose bytes differ or that are gone;
// unchecked is the keys whose current state could not be read, so whether
// they changed is unknown. It sees only the snapshotted keys, at the moment
// each is read here: a bundle created at the source during the migration,
// or a write after this read, is not in either list.
func configChangedSince(ctx context.Context, store release.Store, snap configSnapshot) (changed, unchecked []string) {
	for key, body := range snap {
		cur, _, err := store.Get(ctx, key)
		switch {
		case errors.Is(err, os.ErrNotExist):
			changed = append(changed, key)
		case err != nil:
			unchecked = append(unchecked, key)
		case !bytes.Equal(cur, body):
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	sort.Strings(unchecked)
	return changed, unchecked
}

// reportConfigChanged names every config bundle written at the source while
// the migration ran. The copy holds the bytes checked before it began, so
// that change is not at the destination. It is reported, not undone: the
// copy is already written, and a re-run would meet a destination object
// that differs from its source.
//
// A bundle whose current state could not be read is reported apart: it may
// not have changed at all, so it is not told to be redone.
func reportConfigChanged(ctx context.Context, w io.Writer, store release.Store, snap configSnapshot, to string) {
	changed, unchecked := configChangedSince(ctx, store, snap)
	if len(changed) > 0 {
		fmt.Fprintf(w, "\n%s\n", colorFor(w).warn("CHANGED DURING THE MIGRATION:"))
		for _, k := range changed {
			fmt.Fprintf(w, "  %s\n", k)
		}
		fmt.Fprintf(w, "The copy under %s holds this config as it was before the migration began.\n"+
			"Make those changes again under %s.\n", to, to)
	}
	if len(unchecked) > 0 {
		fmt.Fprintf(w, "\n%s\n", colorFor(w).warn("COULD NOT CHECK:"))
		for _, k := range unchecked {
			fmt.Fprintf(w, "  %s\n", k)
		}
		fmt.Fprintf(w, "These could not be read after the copy, so whether they changed during the\n"+
			"migration is unknown. Compare each with its copy under %s by hand.\n", to)
	}
}
