package grouproll

import (
	"context"
	"encoding/base64"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The release mapping's defaults (script release_for_sha).
var (
	defaultReleaseChannels = []string{"stable"}
	defaultReleasePlatform = "linux-arm64"
)

// floorPopulation marks a floor row whose live list is this build's
// population: every edges file in the listing, whatever its age (Astra r3
// F3.1). An older tool's row has no marker and kept only fresh files, so
// drainPeers never builds a drain list from it.
const floorPopulation = "all-files-v1"

// Floor is the script's Operator.floor (held-floor-sha-map; region HA
// spec §25.9, group roll verb spec §9): which rule a departure or a roll
// takes. "drain" when every box with an edges file publishes
// ha_handover: 1, every declared fixed box has one, and the release the
// transaction leaves running is at or above ha_floor; "dr4" when a
// definite finding says otherwise. kind is "replace", "remove" or "roll";
// version is the release the member prepared (roll only).
//
// The floor counts every edges file in the deployment's control/edges/
// listing, whatever its age (§25.9; held floor capability ruling,
// 2026-11-10): an age test hid quiet live boxes, since a box that is not
// HA publishes only on change, hours apart. The file is a hint, not proof:
// a start does not always republish it (an older writer drops ha_handover
// from its gate and skips the PUT), so a box rolled back below the floor
// can keep a capable file. A present file without the capability is DR-4,
// naming the box. Every present file, capable or not, must also be
// acknowledged at drain time (§25.4 step 1, Edge.DrainAckPeers), or the
// drain fails before any move. Every box in the config's fixed_boxes
// must have a file, or it is DR-4 naming the box: a fixed box can serve
// with no file. The config must declare a non-empty fixed_boxes or
// no_fixed_boxes true, not both; anything else is a floor error. ha_take is
// not read here: it says a box answers takes (region HA), which only take
// candidates need. The journaled live list is the boxes counted.
//
// A floor that cannot be read (an unreadable edges file or listing, a
// template release that cannot be compared, a SHA-256 that cannot be
// mapped through the signed router pointers, a prepared release the
// pointers contradict) journals floor-error, says each error and refuses
// with floor_error. It never falls back to DR-4. A chosen rule journals
// floor and says the rule and each reason.
func (e *Engine) Floor(ctx context.Context, kind, version string) (rule string, err error) {
	// reasons are definite findings below the floor, so DR-4 applies.
	// errs mean the floor could not be read: refuse, never fall back.
	reasons, errs, live := []any{}, []any{}, []any{}
	releases := map[string]any{}
	var haFloor any
	if e.c.HAFloor != nil {
		haFloor = *e.c.HAFloor
	}
	if e.c.HAFloor == nil || e.c.DataPrefix == nil || e.c.DataBucket == nil {
		reasons = append(reasons, Text("floor_config"))
	} else {
		floor := *e.c.HAFloor
		err := func() error {
			// The fixed-box declaration is explicit: a non-empty list, or
			// no_fixed_boxes true, never both and never neither. Silence
			// is never read as "no fixed boxes": an unlisted forwarder
			// with no file would be invisible.
			none := e.c.NoFixedBoxes != nil && *e.c.NoFixedBoxes
			switch {
			case len(e.c.FixedBoxes) > 0 && none:
				errs = append(errs, Text("floor_fixed_both"))
			case len(e.c.FixedBoxes) == 0 && !none:
				errs = append(errs, Text("floor_fixed_boxes"))
			}
			keys, err := e.edgesList(ctx)
			if err != nil {
				return err
			}
			filed := map[string]bool{}
			for _, key := range keys {
				m := EdgesKey.FindStringSubmatch(key)
				if m == nil {
					continue
				}
				filed[m[1]] = true
				v, err := e.edgesKey(ctx, key)
				if err != nil {
					if !refusalOrUncertain(err) {
						return err
					}
					errs = append(errs, Text("floor_unreadable", "key", key))
					continue
				}
				edges, _ := v.(map[string]any)
				// Every present file counts, with no age test.
				live = append(live, m[1])
				// Only the integer 1 counts: the decoder keeps 1.0 and 1e0 as
				// json.Number and true as bool.
				if handover, ok := edges["ha_handover"].(int64); !ok || handover != 1 {
					reasons = append(reasons, Text("floor_box", "box", m[1]))
				}
			}
			// A declared fixed box with no file may still serve and
			// forward (its first PUT failed): DR-4, naming it.
			for _, box := range e.c.FixedBoxes {
				if !filed[box] {
					reasons = append(reasons, Text("floor_fixed_missing", "box", box))
				}
			}
			if kind == "replace" {
				rel, err := e.templateRelease(ctx)
				if err != nil {
					return err
				}
				switch {
				case SHA.MatchString(rel):
					// group_config.release pins the artifact SHA-256.
					mapped, err := e.releaseForSHA(ctx, rel)
					if err != nil {
						if !isRefusal(err) {
							return err
						}
						errs = append(errs, Text("floor_sha", "sha", rel, "why", err.Error()))
					} else {
						releases[rel] = mapped
						if belowFloor(mapped, floor) {
							reasons = append(reasons, Text("floor_template_sha", "sha", rel, "release", mapped))
						}
					}
				case !releaseVersion.MatchString(rel):
					// A suffixed release cannot be compared.
					errs = append(errs, Text("floor_template", "release", rel))
				case belowFloor(rel, floor):
					reasons = append(reasons, Text("floor_template", "release", rel))
				}
			}
			compare := kind == "roll"
			if kind == "roll" && e.c.ReleasePublicKey != nil {
				// The member prepared --to-sha256 from its own verified
				// pointer; the signed records must name the same release.
				sha, _ := e.header["new"].(string)
				mapped, err := e.rollRelease(ctx, sha, version)
				if err != nil {
					if !isRefusal(err) {
						return err
					}
					errs = append(errs, Text("floor_sha", "sha", sha, "why", err.Error()))
					compare = false // already an error; not compared
				} else {
					releases[sha] = mapped
					version = mapped
				}
			}
			if compare {
				if !releaseVersion.MatchString(version) {
					errs = append(errs, Text("floor_version", "release", version))
				} else if belowFloor(version, floor) {
					reasons = append(reasons, Text("floor_version", "release", version))
				}
			}
			return nil
		}()
		if err != nil {
			if !refusalOrUncertain(err) {
				return "", err
			}
			errs = append(errs, reasonOf(err))
		}
	}
	if len(errs) > 0 {
		if _, err := e.event("floor-error", map[string]any{"errors": errs, "reasons": reasons}); err != nil {
			return "", err
		}
		for _, reason := range errs {
			e.say("floor", reason.(string))
		}
		return "", refuse("floor_error")
	}
	rule = "drain"
	if len(reasons) > 0 {
		rule = "dr4"
	}
	if _, err := e.event("floor", map[string]any{"rule": rule, "reasons": reasons, "live": live, "population": floorPopulation,
		"ha_floor": haFloor, "releases": releases}); err != nil {
		return "", err
	}
	if rule == "drain" {
		e.say("rule", Text("rule_drain"))
	} else {
		e.say("rule", Text("rule_dr4"))
	}
	for _, reason := range reasons {
		e.say("floor", reason.(string))
	}
	return rule, nil
}

// rollRelease is the roll --to-sha256 mapping (§9): the release the
// signed router pointers name for sha, which must be the release the
// member's prepare reported. A different one is the release_mismatch
// refusal; any other doubt is releaseForSHA's refusal.
func (e *Engine) rollRelease(ctx context.Context, sha, prepared string) (string, error) {
	mapped, err := e.releaseForSHA(ctx, sha)
	if err != nil {
		return "", err
	}
	if prepared != mapped {
		return "", refuse("release_mismatch", "prepared", prepared, "release", mapped)
	}
	return mapped, nil
}

// releaseForSHA is the script's release_for_sha: the vX.Y.Z version of
// the one release whose release_platform artifact is sha, read from the
// signed router pointers of release_channels (release.ReleaseForArtifact)
// under release_public_key. Every doubt is a Refusal naming why (a
// release_* text); only a journal failure or a cancelled context is
// returned as itself.
func (e *Engine) releaseForSHA(ctx context.Context, sha string) (string, error) {
	if e.c.ReleasePublicKey == nil {
		return "", refuse("release_key")
	}
	pub, ok := ParseReleasePublicKey(*e.c.ReleasePublicKey)
	if !ok {
		return "", refuse("release_key")
	}
	channels := e.c.ReleaseChannels
	if channels == nil {
		channels = defaultReleaseChannels
	}
	platform := defaultReleasePlatform
	if e.c.ReleasePlatform != nil {
		platform = *e.c.ReleasePlatform
	}
	version, err := release.ReleaseForArtifact(ctx, pointerStore{e}, pub, channels, platform, sha)
	var pe *release.PointerError
	var amb *release.AmbiguousArtifactError
	switch {
	case err == nil:
	case errors.As(err, &pe):
		switch pe.Fault {
		case release.PointerUnreadable:
			if !refusalOrUncertain(pe.Err) {
				return "", pe.Err
			}
			return "", refuse("release_unreadable", "key", pe.Key)
		case release.PointerScoped:
			return "", refuse("release_scoped", "key", pe.Key)
		case release.PointerSignature:
			return "", refuse("release_signature", "key", pe.Key)
		case release.PointerCancelled:
			return "", refuse("release_cancelled", "key", pe.Key)
		}
		return "", refuse("release_invalid", "key", pe.Key, "channel", pe.Channel)
	case errors.Is(err, release.ErrUnknownArtifact):
		return "", refuse("release_unknown", "channels", strings.Join(channels, ", "), "platform", platform)
	case errors.As(err, &amb):
		return "", refuse("release_ambiguous", "versions", strings.Join(amb.Versions, ", "))
	default:
		return "", err
	}
	if !releaseVersion.MatchString(version) {
		return "", refuse("release_uncomparable", "release", version)
	}
	return version, nil
}

// pointerStore is the script's call("release_pointer", channel=...) as a
// release.Store: each router pointer GET in the config bucket is one
// journaled call, its bytes kept (base64) in the response row.
type pointerStore struct{ e *Engine }

func (p pointerStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	e := p.e
	channel := strings.TrimSuffix(strings.TrimPrefix(key, "control/system/router/"), ".json")
	var body []byte
	_, err := e.call(ctx, "release_pointer", map[string]any{"channel": channel}, time.Time{},
		func(ctx context.Context, _ func(string)) (any, error) {
			if e.Objects == nil {
				return nil, refuse("unsupported")
			}
			b, err := readObject(ctx, e.Objects.Bucket(e.c.Bucket), key)
			if err != nil {
				return nil, err
			}
			body = b
			return map[string]any{"body": base64.StdEncoding.EncodeToString(b)}, nil
		})
	if err != nil {
		return nil, "", err
	}
	return body, "", nil
}

func (pointerStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", refuse("unsupported")
}
func (pointerStore) List(context.Context, string) ([]string, error) {
	return nil, refuse("unsupported")
}
func (pointerStore) ListDirs(context.Context, string) ([]string, error) {
	return nil, refuse("unsupported")
}
func (pointerStore) Delete(context.Context, string) error { return refuse("unsupported") }

// edgesList is the script's call("edges_list"): every key under
// control/edges/ in the config bucket, sorted.
func (e *Engine) edgesList(ctx context.Context) ([]string, error) {
	var keys []string
	_, err := e.call(ctx, "edges_list", map[string]any{}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		if e.Objects == nil {
			return nil, refuse("unsupported")
		}
		k, err := e.Objects.Bucket(e.c.Bucket).List(ctx, "control/edges/")
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var u Uncertain
			if errors.As(err, &u) {
				return nil, u
			}
			return nil, Uncertain{Key: "api"}
		}
		sort.Strings(k)
		keys = k
		out := make([]any, len(k))
		for i, s := range k {
			out[i] = s
		}
		return out, nil
	})
	return keys, err
}

// edgesKey is the script's call("edges_key", key=...): one edges file,
// decoded (an empty body is {}).
func (e *Engine) edgesKey(ctx context.Context, key string) (any, error) {
	var out any
	_, err := e.call(ctx, "edges_key", map[string]any{"key": key}, time.Time{}, func(ctx context.Context, _ func(string)) (any, error) {
		if !EdgesKey.MatchString(key) {
			return nil, refuse("api")
		}
		if e.Objects == nil {
			return nil, refuse("unsupported")
		}
		body, err := readObject(ctx, e.Objects.Bucket(e.c.Bucket), key)
		if err != nil {
			return nil, err
		}
		v, err := decodeObject(body)
		if err != nil {
			return nil, err
		}
		out = v
		return v, nil
	})
	return out, err
}

// templateRelease is the script's call("template_release",
// template=header["template"]): the pinned template's CARLOS_RELEASE.
func (e *Engine) templateRelease(ctx context.Context) (string, error) {
	var rel string
	_, err := e.call(ctx, "template_release", map[string]any{"template": e.header["template"]}, time.Time{},
		func(ctx context.Context, _ func(string)) (any, error) {
			tpl, _ := e.header["template"].(map[string]any)
			r, err := e.g.TemplateRelease(ctx, tpl)
			if err != nil {
				return nil, err
			}
			rel = r
			return r, nil
		})
	return rel, err
}

// belowFloor is the script's below_floor: a version that parses and is
// below floor. An unparseable version is not below.
func belowFloor(version, floor string) bool {
	v, ok := versionTuple(version)
	f, fok := versionTuple(floor)
	if !ok || !fok {
		return false
	}
	for i := range v {
		if v[i] != f[i] {
			return v[i] < f[i]
		}
	}
	return false
}

// versionTuple is the script's release_version: vX.Y.Z (optional v, no
// leading zeros, at most nine digits each) as three integers.
func versionTuple(s string) ([3]int, bool) {
	m := releaseVersion.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i, part := range strings.Split(m[1], ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

func isRefusal(err error) bool {
	var r Refusal
	return errors.As(err, &r)
}

func refusalOrUncertain(err error) bool {
	var u Uncertain
	return isRefusal(err) || errors.As(err, &u)
}
