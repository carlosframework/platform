package grouproll

import (
	"fmt"
	"regexp"
	"sort"
)

// text is every operator string, keyed by the script's TEXT names. It is
// the reviewed copy (copy review 2026-11-09) and changes only through a
// copy review; no operator string is written anywhere else.
var text = map[string]string{
	"config":                 "Path to the deployment JSON config.",
	"attended":               "Name the person attending this run when no terminal is attached.",
	"member":                 "Exact instance ID to maintain.",
	"sha":                    "Verified release artifact SHA256 for this architecture.",
	"transaction":            "Transaction ID from the saved journal.",
	"roll_transaction":       "Choose an unused transaction ID before arming the fault harness. The `probe-` prefix is reserved.",
	"plan":                   "Read readiness and list refusals. It changes no group or box state.",
	"roll":                   "Roll one member to the named artifact.",
	"rollback":               "Restore this transaction's old artifact while in Standby.",
	"resume":                 "Resume from the durable journal and current provider state.",
	"return":                 "Return an already restarted and admitted member.",
	"status":                 "Read the saved journal without contacting AWS.",
	"abandon":                "Close a transaction that has no group write intent.",
	"close-lost":             "Close an active transaction after confirming that its member is gone. Record failure.",
	"close_lost_refused":     "The member must be absent from the exact group and either terminated or absent from EC2.",
	"lost_closed":            "Transaction closed with outcome failed-member-lost. This does not record recovery.",
	"lost_edges_published":   "The member's edges record `{key}` is still published. Do not delete it by hand. Termination recovery on the remaining boxes retires it. Drains on the other members do not wait for the member once a box has recorded its departure.",
	"divergence_retained":    "Provider divergence flag retained: {path}",
	"abandoned":              "Transaction abandoned before any group write intent.",
	"abandon_refused":        "A write intent exists. Use resume, rollback or return.",
	"line":                   "{phase}: {detail}",
	"journal":                "Journal: {path}",
	"ready":                  "Ready for attended maintenance.",
	"sequence":               "Prepare, lower minimum, enter Standby, verify deregistration, permit, apply, verify, return, restore minimum, revoke.",
	"refused":                "Refused: {reason}",
	"session_cleanup":        "Session cleanup failed. The original session error is retained.",
	"alert":                  "ALERT: {reason}. Keep the member and transaction for the operator.",
	"fail":                   "FAIL: {reason}. Stop further rolls and resolve the provider contract.",
	"done":                   "Member returned and permit revoked.",
	"config_invalid":         "Invalid deployment config",
	"attended_required":      "A terminal or --attended-by is required",
	"unsafe_state":           "State storage is missing, unsafe, or damaged.",
	"busy":                   "Another operator holds the group lock",
	"active":                 "An unfinished transaction already exists",
	"record":                 "The transaction record is missing or corrupt",
	"journal_kind":           "This command cannot operate on this type of journal.",
	"scope":                  "The configured group, account, region or target groups do not match",
	"observation":            "A matching approved no-hook provider observation is required",
	"blocked":                "Provider divergence blocks new rolls",
	"shape":                  "The group must have min=desired=max=N, and N must be at least two.",
	"members":                "The member set or capacity changed outside this transaction",
	"offline":                "A required member is not Online in Session Manager",
	"peer":                   "Every peer must be InService and healthy in both target groups",
	"identity":               "The identity reported by root status does not match this transaction.",
	"admission":              "The member is not ready: its edge is not healthy and admitted, or it has not published itself as a serving box",
	"process":                "The expected artifact and a new edge process are required",
	"permit":                 "The permit is not accepted, unconsumed and bound to this action",
	"prepare":                "Signed artifact preparation or preserved configuration verification failed",
	"already_applied":        "The pointer was already applied",
	"already_rolled_back":    "The pointer was already rolled back",
	"rollback_failed":        "The pointer's previous rollback failed",
	"release_floor":          "The pointer version is below the configured min_release",
	"release_version":        "The pointer version is not a supported release version",
	"held":                   "The member must remain in Standby with both target groups deregistered",
	"timeout":                "The 15-minute Standby wait expired",
	"uncertain_action":       "The consumed box action has no verified completion",
	"return_intent":          "A durable return intent for this process is required.",
	"return_hook":            "The provider used a return hook. No lifecycle action will be completed. Further rolls are blocked.",
	"return_phase":           "The provider has not completed this member's return",
	"lost_member":            "Member terminated or replaced. Probe failed.",
	"unknown_phase":          "The member's return phase is unknown. Probe failed.",
	"hook":                   "The immutable launch hook must have a 900-second ABANDON default",
	"remote":                 "The command on the member returned no complete result",
	"remote_said":            "The command on the member failed: {detail}",
	"api":                    "An AWS response is unavailable or invalid",
	"bucket_region":          "The AWS region of bucket {bucket} is unknown or has changed",
	"rollback_refused":       "Rollback requires this transaction's consumed apply in Standby",
	"rollback_digest":        "The installed artifact does not match the recorded old or new digest",
	"unsupported":            "Unsupported operation",
	"divergence":             "The provider used a return hook. The member is held in Standby. Further rolls are blocked.",
	"replace":                "Drain one member, terminate it and let the group launch its replacement.",
	"remove":                 "Drain one member and terminate it without a replacement (scale-in).",
	"depart_transaction":     "Transaction ID to use. It may not start with - or probe-.",
	"rule_drain":             "Floor met: drain before the provider action (section 25).",
	"rule_dr4":               "Floor not met: DR-4's lock-free rule applies. Replace only lock-free members.",
	"floor_refused":          "The held-requests floor is not met, so this member cannot be drained. DR-4's lock-free rule applies.",
	"floor_config":           "The config has none of ha_floor, data_bucket, or data_prefix.",
	"floor_error":            "The held-requests floor could not be read, so the rule cannot be chosen. Nothing was changed.",
	"lock_sweep_missed":      "The lock sweep did not find the lock of moved host {host}",
	"data_bucket_mismatch":   "The member's edges file names data bucket {bucket}, not the configured data bucket.",
	"cancel_drain":           "End a failed drain of this member: drain --cancel on the box, which lifts the fence.",
	"cancel_refused":         "cancel-drain needs this member's transaction after a failed drain: closed, or stopped while its drain was still moving hosts",
	"cancel_failed":          "drain --cancel did not finish. The fence stays: {detail}",
	"cancelled":              "The drain was cancelled and the start fence removed.",
	"floor_box":              "Box {box} does not publish ha_handover: 1",
	"floor_fixed_missing":    "Fixed box {box} is in fixed_boxes but has no edges file",
	"floor_fixed_boxes":      "The config must list the deployment's fixed boxes in fixed_boxes, or set no_fixed_boxes to true if it has none",
	"floor_legacy":           "This transaction's floor was recorded by an older tool that did not count every edges file, so it cannot be resumed into a drain. Do not resume it: end it with abandon, return, cancel-drain or close-lost, whichever applies",
	"floor_population":       "This transaction's floor row has no valid list of the boxes it counted, so the drain cannot name them. Do not resume it: end it with abandon, return, cancel-drain or close-lost, whichever applies",
	"drain_peers_many":       "The floor counted {count} other boxes, more than the {max} one drain request can name",
	"floor_fixed_both":       "The config lists fixed_boxes and also sets no_fixed_boxes to true. Keep only one",
	"floor_unreadable":       "The edges file {key} cannot be read",
	"floor_template":         "The pinned launch template boots release {release}, below ha_floor",
	"floor_version":          "The roll's release {release} is below ha_floor",
	"floor_template_sha":     "The pinned launch template boots artifact {sha}, release {release}, below ha_floor",
	"floor_sha":              "Artifact {sha} cannot be mapped to its release: {why}",
	"release_key":            "the config has no release_public_key",
	"release_unreadable":     "the router pointer {key} cannot be read",
	"release_scoped":         "the router pointer {key} is signed by a scoped key, and router pointers take the root key only",
	"release_signature":      "the router pointer {key} does not verify under release_public_key",
	"release_invalid":        "the router pointer {key} is not a valid router pointer for channel {channel}",
	"release_cancelled":      "the router pointer {key} names no current release",
	"release_unknown":        "no release in channels {channels} has a {platform} artifact with this SHA256",
	"release_ambiguous":      "the SHA256 names more than one release: {versions}",
	"release_uncomparable":   "release {release} is not a vX.Y.Z version, so it cannot be compared",
	"release_mismatch":       "the member prepared release {prepared}, but the signed pointer says release {release}",
	"drain_failed":           "The drain failed. The member was returned to service, and the group shape was restored.",
	"drain_cancel":           "The member stays fenced and draining. To end the drain, run: carlos system group cancel-drain --config {config} --member {iid} --transaction {transaction}",
	"drain_reason":           "drain: {reason}",
	"drain_report":           "The drain printed no valid report for this transaction",
	"drain_moving":           "The member's agent may still be moving hosts for this transaction, so the member stays in Standby. Run carlos system group cancel-drain --config {config} --member {iid} --transaction {transaction}, then carlos system group return --config {config} --transaction {transaction}",
	"fence_missing":          "The start fence for this transaction is not in place.",
	"drain_void":             "The agent does not report a finished drain of this transaction",
	"incarnation":            "The member's agent restarted after the drain, so the drain no longer counts",
	"lock_held":              "A lock still names the member: {hosts}",
	"data_bucket":            "The member's edges file names no data bucket in this region",
	"edge_running":           "carlos-edge.service` is still running after the stop. The member is held in Standby.",
	"h4":                     "Only the member's EnterStandby with decrement may lower desired capacity.",
	"desired_changed":        "Desired capacity or membership changed when the member was terminated",
	"remove_minimum":         "A remove must leave at least 2 members.",
	"remove_pools":           "The survivors would leave pool {pool} with no server",
	"remove_pools_unknown":   "The member's served_pools are unknown",
	"watch_timeout":          "The replacement or the departure did not finish in time",
	"lock_held_after_stop":   "A lock still names the member after its edge stopped. The member is held in Standby",
	"terminate_failed":       "The member's termination failed, was cancelled or never arrived, and was retried. It stays in Standby with its edge stopped and its fence in place. Resolve the provider error, then run resume to try again",
	"terminate_left_standby": "The member left Standby without being terminated. Its edge is stopped and its fence is in place. Investigate before running resume or close-lost",
	"terminate_unsettled":    "The termination activity succeeded but the group still shows the member in Standby. Check the group, then run resume",
	"terminate_stuck":        "The termination activity is still running after 10 minutes. Check it in the console, then run resume",
	"terminate_status":       "The termination activity has an unknown status. Check it in the console, then run resume",
	"fence_moot":             "The member is gone, so its start fence went with it. No fence-clear is needed.",
	"replaced":               "Member replaced.",
	"removed":                "Member removed. Set box_count to {n} in the region's tofu and apply. The plan should show no instance change.",
	"probe_help":             "Probe an unchanged member through Auto Scaling Standby under the group lock.",
	"probe_probe":            "Observe an unchanged member leaving and returning without a lifecycle hook.",
	"probe_unchanged":        "The probe requires the original binary and edge process",
	"probe_read_only":        "The probe permits root status reads only",
	"root_refused":           "Run this as the deployment's operator account, not as root.",
	"on_box":                 "This command runs on an operator machine, never on a carlos box.",
	"windows":                "carlos system group does not run on Windows.",
	"profile_identity":       "Profile {profile} does not provide one caller identity on every resolution ({why}). Use static keys, an SSO profile, or an assume-role profile with role_session_name.",
	"plugin_missing":         "The Session Manager plugin (session-manager-plugin) is not on PATH.",
	"plugin_old":             "session-manager-plugin {version} is too old. Version {floor} or later is required.",
	"state_dir":              "The state directory {path} is missing, is not owned by you, or is not private (0700).",
	"usage_positional":       "carlos system group takes flags only, for example --member i-0abc. Unexpected argument: {arg}",
	"config_required":        "--config is required. Name the deployment's group config file.",
	"help_group":             "Attended maintenance of one member of a region's Auto Scaling group: roll it to a new release, replace it, or remove it, one transaction at a time. Run it from the deployment's operator account.",
	"help_probe":             "The Standby observation probe: park an unchanged member and return it to record that the group has no return hook.",
	"docs_cli_system_group":  "#### carlos system group: maintain one group member\n\nAttended maintenance of one member of a region's Auto Scaling group. It replaces\n`scripts/region-group-roll.py`. Run it from the deployment's operator account on\nthe operator machine named in the card. Never run it as root or on a box. It\nneeds the AWS profile named in the group config and the Session Manager plugin\non PATH. Every command takes flags only. `--config` names the group config file.\n\n```sh\ncarlos system group plan --config ie.json --member i-0abc --to-sha256 <sha>\ncarlos system group roll --config ie.json --member i-0abc --to-sha256 <sha>\ncarlos system group replace --config ie.json --member i-0abc\ncarlos system group remove --config ie.json --member i-0abc\ncarlos system group resume --config ie.json --transaction <id>\ncarlos system group status --config ie.json --transaction <id>\ncarlos system group cancel-drain --config ie.json --member i-0abc --transaction <id>\ncarlos system group probe start --config ie.json --member i-0abc\n```\n\nOne transaction runs per group at a time. A replace or remove drains the member\nfirst, so its hosts move to other members before the member stops. If a step\ncannot be proved, the command stops and keeps the transaction for `resume`. It\nnever guesses. `plan` changes nothing. `status` reads the saved transaction\nwithout contacting AWS.",

	// The enforced generations floor (Task 13, 2026-11-17). Copy approved by
	// delegated Luna pass, 2026-11-19.
	"floor_generations":              "The generations floor is not met. If the group changed before this check, the transaction stays open: review any replacement already in service before continuing.",
	"floor_generations_box":          "Box {box} does not publish replica-generations-1",
	"floor_generations_version":      "The roll's release {release} is below generations_floor",
	"floor_generations_template":     "The pinned launch template boots release {release}, below generations_floor",
	"floor_generations_template_sha": "The pinned launch template boots artifact {sha}, release {release}, below generations_floor",
}

var placeholder = regexp.MustCompile(`\{([a-z_]+)\}`)

// Text renders the string for key, filling each {name} placeholder from
// args, given as name, value pairs. An unknown key, an odd argument list, a
// placeholder without a value, or a value no placeholder takes is a
// programming error and panics; TestTextRendersEveryKey renders every key.
func Text(key string, args ...string) string {
	raw, ok := text[key]
	if !ok {
		panic(fmt.Sprintf("grouproll: unknown text key %q", key))
	}
	if len(args)%2 != 0 {
		panic(fmt.Sprintf("grouproll: text %q: odd argument list", key))
	}
	values := make(map[string]string, len(args)/2)
	for i := 0; i < len(args); i += 2 {
		values[args[i]] = args[i+1]
	}
	used := map[string]bool{}
	out := placeholder.ReplaceAllStringFunc(raw, func(m string) string {
		name := m[1 : len(m)-1]
		v, ok := values[name]
		if !ok {
			panic(fmt.Sprintf("grouproll: text %q: no value for {%s}", key, name))
		}
		used[name] = true
		return v
	})
	for name := range values {
		if !used[name] {
			panic(fmt.Sprintf("grouproll: text %q takes no {%s}", key, name))
		}
	}
	return out
}

// Refusal is a refused operation: the operator sees Text(Key, Args).
type Refusal struct {
	Key  string
	Args map[string]string
}

func (r Refusal) Error() string {
	names := make([]string, 0, len(r.Args))
	for name := range r.Args {
		names = append(names, name)
	}
	sort.Strings(names)
	args := make([]string, 0, 2*len(names))
	for _, name := range names {
		args = append(args, name, r.Args[name])
	}
	return Text(r.Key, args...)
}

// refuse returns the Refusal for key with name, value argument pairs.
func refuse(key string, args ...string) error {
	r := Refusal{Key: key}
	if len(args) > 0 {
		r.Args = make(map[string]string, len(args)/2)
		for i := 0; i+1 < len(args); i += 2 {
			r.Args[args[i]] = args[i+1]
		}
	}
	return r
}
