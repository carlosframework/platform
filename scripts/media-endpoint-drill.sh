#!/usr/bin/env bash
# scripts/media-endpoint-drill.sh: the media engine's endpoint drill
# (plan 3 Task 7, the one definition; plan 1 Task 4 Step 3 and rollout R3
# run it). An operator script: root never runs it.
#
#   media-endpoint-drill.sh run --profile <dev profile> --foreign-profile <profile>
#       --cluster <cluster arn> --task-definition <arn> --repository <name>
#       --bucket <drill bucket name> --subnets <subnet,...> --security-group <sg>
#       --engine-root <the deployment root that calls media-engine>
#   media-endpoint-drill.sh restore <run dir>
#
# It proves that credentials of an unrelated account cannot use any of
# the engine VPC's four endpoints (S3 gateway, ECR API, ECR Docker,
# Logs), by controls, never by error text: the same four requests from
# inside a media task are refused under the endpoints' real policies
# (phase A), succeed under AWS's full-access policy (phase B, which is
# what makes a refusal the policy's doing), and are refused again once
# the real policies are back (phase C).
#
# OpenTofu owns everything the drill changes, so this script keeps no
# record of its own:
#
#   - scripts/media-endpoint-drill/ is the fixture: the foreign user, its
#     log group, and the drill bucket with its object and policy. It is
#     copied into the run directory and applied with local state there.
#   - The engine root owns the endpoint and repository policies. Its
#     variable media_engine_drill (plan 3 Task 11) is null when the drill
#     is off; {endpoints_open = false, foreign_principal_arn = <user>}
#     keeps the real endpoint policies and admits the user to the
#     repository, so that only the endpoints differ between the phases;
#     endpoints_open = true opens them. Only the five policy resources are
#     targeted, so nothing else pending in that root is applied.
#
# The flow: apply the fixture; mint the user's key, the registry token and
# the presigned GET; pass A with the endpoints closed; open them; pass B;
# close them; pass C; print the verdict. A trap restores on every exit:
# the engine root is applied with the drill off and the fixture destroyed,
# which also deletes the key (force_destroy). `restore <run dir>` does the
# same again, for a SIGKILL or a lost machine, and can be repeated. Each
# item is reported "cleaned <item>" or "NOT CLEANED <item>" from what tofu
# answers; any NOT CLEANED makes the exit non-zero and keeps the run
# directory.
#
# Two things tofu cannot answer from a forced value are checked apart. The
# engine root's normal input (its tfvars and TF_VAR_media_engine_drill, with
# no override) must be null before the run and after the restore, or its
# next ordinary apply would reopen the drill. And a fixture whose first apply
# began but never exited 0 may have made a resource tofu did not save: the
# restore destroys what the state knows, names what to look for, and stays
# NOT CLEANED, because tofu cannot say that nothing was left.
#
# Secrets (the user's key, the registry token, the presigned URL) never
# reach tofu, its state or an argument list: the key goes to aws through
# its environment, exported inside a subshell, and the rest is written by
# builtins to files of the run directory. The script refuses to run with
# xtrace.
#
# Every call goes through ${AWS:-aws} and ${TOFU:-tofu}. MEDIA_DRILL_INTERVAL,
# MEDIA_DRILL_PASSES, MEDIA_DRILL_IAM_WAIT and MEDIA_DRILL_LOG_WAIT shorten
# the waits for tests. CARLOS_MEDIA is the command that runs carlos-media
# (default: carlos-media on PATH, else `go run` of cmd/carlos-media here).

# Tracing would print the secrets: refuse it before anything else.
case "$-" in
  *x*) echo "media-endpoint-drill: refusing to run with xtrace on: it would print the drill's secrets" >&2; exit 2 ;;
esac
if [ -n "${BASH_XTRACEFD:-}" ]; then
  echo "media-endpoint-drill: refusing to run with BASH_XTRACEFD set: it would print the drill's secrets" >&2
  exit 2
fi
set +x
set -uo pipefail
umask 077

AWS="${AWS:-aws}"
TOFU="${TOFU:-tofu}"
interval="${MEDIA_DRILL_INTERVAL:-60}"
passes="${MEDIA_DRILL_PASSES:-5}"
iam_wait="${MEDIA_DRILL_IAM_WAIT:-10}"
log_wait="${MEDIA_DRILL_LOG_WAIT:-5}"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
usage="usage: media-endpoint-drill.sh run --profile <p> --foreign-profile <p> --cluster <arn> --task-definition <arn> --repository <name> --bucket <name> --subnets <id,...> --security-group <id> --engine-root <dir> | restore <run dir>"
endpoints=(s3 ecr-api ecr-docker logs)
object_key="drill-object"
log_stream="drill"
# The five resources the engine root's drill input changes (plan 3 Task 11).
engine_targets=(
  -target=module.media_engine.aws_vpc_endpoint_policy.s3
  -target=module.media_engine.aws_vpc_endpoint_policy.ecr_api
  -target=module.media_engine.aws_vpc_endpoint_policy.ecr_dkr
  -target=module.media_engine.aws_vpc_endpoint_policy.logs
  -target=module.media_engine.aws_ecr_repository_policy.engine
)

bg_pid=""
current_task=""
restoring=""
changed=""
rundir=""

say() { printf 'media-endpoint-drill: %s\n' "$*" >&2; }
die() { say "$*"; exit 1; }

# carlos_media runs carlos-media with its arguments.
carlos_media() {
  if [ -n "${CARLOS_MEDIA:-}" ]; then
    # shellcheck disable=SC2086 # CARLOS_MEDIA may be a command with arguments
    $CARLOS_MEDIA "$@"
  elif command -v carlos-media >/dev/null 2>&1; then
    carlos-media "$@"
  else
    (cd "$here/.." && go run ./cmd/carlos-media "$@")
  fi
}

dev() { "$AWS" --profile "$profile" --region "$region" "$@"; }
foreign() { "$AWS" --profile "$foreign_profile" --region "$region" "$@"; }
# as_user runs aws with the drill user's key alone, outside the VPC. The
# key is exported inside this subshell, so it is in aws's environment and
# never in an argument list.
as_user() (
  unset AWS_PROFILE AWS_DEFAULT_PROFILE AWS_SESSION_TOKEN AWS_SECURITY_TOKEN
  export AWS_ACCESS_KEY_ID="$user_key_id"
  export AWS_SECRET_ACCESS_KEY="$user_secret"
  exec "$AWS" --region "$region" "$@"
)

# tf runs tofu in directory $1, its output to the run directory's log. In
# the background, so a signal is handled at once; the trap then stops it
# and waits for it before restoring.
tf() {
  local dir="$1" rc
  shift
  "$TOFU" "-chdir=$dir" "$@" -no-color >>"$rundir/tofu.log" 2>&1 &
  bg_pid=$!
  wait "$bg_pid"
  rc=$?
  bg_pid=""
  return "$rc"
}

# engine_tf is tf in the engine root, under the dev profile.
engine_tf() { AWS_PROFILE="$profile" tf "$engine_root" "$@"; }

# fixture_tf is tf in the run directory's copy of the fixture.
fixture_tf() { tf "$rundir/fixture" "$@"; }

# write_off writes the variable file that turns the drill off.
write_off() { printf '{"media_engine_drill":null}\n' >"$rundir/engine-off.tfvars.json"; }

# retry runs a command up to 6 times, iam_wait seconds apart (IAM's new
# users and keys take a few seconds to be usable everywhere).
retry() {
  local i
  for i in 1 2 3 4 5 6; do
    "$@" && return 0
    [ "$i" = 6 ] || pause "$iam_wait"
  done
  return 1
}

# pause sleeps in the background, so a signal is handled at once.
pause() {
  sleep "$1" &
  bg_pid=$!
  wait "$bg_pid"
  bg_pid=""
}

# The one definition of each value run accepts and restore reads back.
valid_profile() { [[ "$1" =~ ^[A-Za-z0-9._-]+$ ]]; }
valid_engine_root() { [[ "$1" =~ ^/[A-Za-z0-9._/+-]+$ ]]; }
valid_run_id() { [[ "$1" =~ ^[0-9a-f]{16}$ ]]; }
valid_bucket() { [[ "$1" =~ ^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$ ]]; }

# safe is true when $1 can go inside a JSON string as it is: no quote,
# no backslash, no control character.
safe() { [[ -n "$1" && "$1" != *[\"\\]* && "$1" != *[[:cntrl:]]* ]]; }

# report_line prints "cleaned <item>" or "NOT CLEANED <item>".
report_line() {
  if [ "$1" = 0 ]; then
    printf 'cleaned %s\n' "$2"
    return 0
  fi
  printf 'NOT CLEANED %s\n' "$2"
  return 1
}

# normal_input_is_off is true when the engine root's normal drill input,
# with no override file, is null: nothing in its tfvars and no
# TF_VAR_media_engine_drill. Its next ordinary apply then keeps the drill off.
normal_input_is_off() {
  [ -z "${TF_VAR_media_engine_drill+set}" ] || return 1
  local answer
  answer="$(printf 'var.media_engine_drill == null\n' |
    AWS_PROFILE="$profile" "$TOFU" "-chdir=$engine_root" console -input=false 2>>"$rundir/tofu.log")" || return 1
  [ "$answer" = true ]
}

# normal_plan_is_clean is true when an ordinary plan of the five policy
# resources, with no override file, has nothing to change.
normal_plan_is_clean() {
  engine_tf plan -input=false -detailed-exitcode "${engine_targets[@]}"
}

# restore_engine applies the engine root with the drill off, then asks tofu
# what the root's normal input is and whether a normal plan has anything
# left to change.
restore_engine() {
  write_off || return 1
  engine_tf init -input=false || return 1
  engine_tf apply -input=false -auto-approve "-var-file=$rundir/engine-off.tfvars.json" "${engine_targets[@]}" || return 1
  if ! normal_input_is_off; then
    say "the engine root's normal media_engine_drill input is not null: its next ordinary apply would reopen the drill"
    return 1
  fi
  normal_plan_is_clean
}

# destroy_fixture destroys the fixture and asks tofu whether its state
# still holds anything.
destroy_fixture() {
  fixture_tf init -input=false || return 1
  fixture_tf destroy -input=false -auto-approve || return 1
  local left
  left="$("$TOFU" "-chdir=$rundir/fixture" state list 2>>"$rundir/tofu.log")" || return 1
  [ -z "$left" ]
}

# restore_fixture destroys what the state knows. A run that never began
# the first apply has nothing else. One that began it and has no record of
# it exiting 0 may have made a resource tofu never saved, so it cannot be
# called clean: the operator is told what to look for.
restore_fixture() {
  [ -f "$rundir/fixture/terraform.tfvars.json" ] || return 0
  local rc=0
  destroy_fixture || rc=1
  if [ -e "$rundir/fixture-apply.started" ] && [ ! -e "$rundir/fixture-apply.finished" ]; then
    say "the fixture's first apply did not finish, so a resource may exist that tofu never saved."
    say "look for the user carlos-media-drill-$run_id and the log group carlos-media-endpoint-drill-$run_id in the foreign account, and the bucket $bucket in dev"
    say "delete what you find, then remove $rundir"
    return 1
  fi
  return "$rc"
}

# restore puts everything back and reports each item: the engine's
# policies first (the fixture's user is named in them), then the fixture,
# whichever way the first went, so the foreign key never outlives a failed
# apply. False when any item is not clean.
restore() {
  local ok=0 rc
  rm -f -- "$rundir/input.json" "$rundir/overrides.json"
  restore_engine
  rc=$?
  report_line "$rc" engine-policies || ok=1
  restore_fixture
  rc=$?
  report_line "$rc" fixture || ok=1
  rc=0
  [ ! -e "$rundir/input.json" ] && [ ! -e "$rundir/overrides.json" ] || rc=1
  report_line "$rc" input || ok=1
  return "$ok"
}

# finish is the EXIT trap and the restore subcommand's end: stop what is
# in flight, restore, and set the exit. $1 is the status being left with.
finish() {
  local status="${1:-0}"
  [ -z "$restoring" ] || return
  restoring=1
  trap '' INT TERM HUP
  if [ -n "$bg_pid" ]; then
    kill -TERM "$bg_pid" 2>/dev/null
    wait "$bg_pid" 2>/dev/null
    bg_pid=""
  fi
  if [ -n "$current_task" ]; then
    dev ecs stop-task --cluster "$cluster" --task "$current_task" --reason "carlos media endpoint drill restore" >/dev/null 2>&1
  fi
  if [ -z "$changed" ]; then
    [ -z "$rundir" ] || rm -rf -- "$rundir"
    exit "$status"
  fi
  if restore; then
    rm -rf -- "$rundir"
    exit "$status"
  fi
  say "kept $rundir; finish with: $0 restore $rundir"
  [ "$status" != 0 ] || status=3
  exit "$status"
}

# write_conf records the values restore needs and reads them back.
# It is written once, before the first change.
write_conf() {
  local want="profile=$profile"$'\n'"engine_root=$engine_root"$'\n'"run_id=$run_id"$'\n'"bucket=$bucket"
  printf '%s\n' "$want" >"$rundir/drill.conf" || return 1
  [ "$(<"$rundir/drill.conf")" = "$want" ]
}

# read_conf reads drill.conf strictly: every value there, each of its shape.
read_conf() {
  local key value
  profile="" engine_root="" run_id="" bucket=""
  while IFS='=' read -r key value; do
    case "$key" in
      profile) valid_profile "$value" || return 1; profile="$value" ;;
      engine_root) valid_engine_root "$value" || return 1; engine_root="$value" ;;
      run_id) valid_run_id "$value" || return 1; run_id="$value" ;;
      bucket) valid_bucket "$value" || return 1; bucket="$value" ;;
      *) return 1 ;;
    esac
  done <"$rundir/drill.conf"
  [ -n "$profile" ] && [ -n "$engine_root" ] && [ -n "$run_id" ] && [ -n "$bucket" ]
}

# all_lines is true when file $1 holds exactly one line per endpoint,
# each matching "<endpoint> $2".
all_lines() {
  local file="$1" want="$2" e
  [ "$(grep -c . "$file")" = 4 ] || return 1
  for e in "${endpoints[@]}"; do
    grep -Eqx "$e $want" "$file" || return 1
  done
}

# run_pass runs one pass of `carlos-media drill endpoints` in a media
# task and writes its output lines to $1.
run_pass() {
  local out="$1" arn task_id i input rc
  : >"$out"
  # The deadline container needs both values (preflight F25); the
  # codec container gets the drill's input. Builtins only: the input is
  # never an argument, and the overrides are never echoed.
  input="$(<"$rundir/input.json")"
  printf '{"containerOverrides":[{"name":"deadline","environment":[{"name":"CARLOS_MEDIA_DEADLINE_S","value":"300"},{"name":"CARLOS_MEDIA_GRANT_EXPIRY","value":"%s"}]},{"name":"codec","command":["drill","endpoints"],"environment":[{"name":"CARLOS_MEDIA_DRILL","value":"%s"}]}]}\n' \
    "$(($(date +%s) + 3600))" "${input//\"/\\\"}" >"$rundir/overrides.json"
  input=""
  arn="$(dev ecs run-task --cluster "$cluster" --task-definition "$task_definition" --launch-type FARGATE --count 1 \
    --network-configuration "awsvpcConfiguration={subnets=[$subnets],securityGroups=[$security_group],assignPublicIp=DISABLED}" \
    --overrides "file://$rundir/overrides.json" --query 'tasks[0].taskArn' --output text)"
  rc=$?
  rm -f -- "$rundir/overrides.json"
  [ "$rc" = 0 ] && [[ "$arn" =~ ^arn:aws:ecs:[a-z0-9-]+:[0-9]{12}:task/[A-Za-z0-9_/-]+$ ]] || { say "a drill task did not start"; return 1; }
  current_task="$arn"
  # In the background, and not through a function (that would be a
  # subshell), so a signal is handled at once and the trap can stop it.
  "$AWS" --profile "$profile" --region "$region" ecs wait tasks-stopped --cluster "$cluster" --tasks "$arn" &
  bg_pid=$!
  wait "$bg_pid" || say "the drill task did not stop in time"
  bg_pid=""
  current_task=""
  task_id="${arn##*/}"
  for i in 1 2 3 4 5; do
    dev logs get-log-events --log-group-name "$engine_log_group" --log-stream-name "$engine_log_prefix/codec/$task_id" \
      --start-from-head --query 'events[].[message]' --output text >"$out" 2>/dev/null || : >"$out"
    [ "$(grep -c . "$out")" -ge 4 ] && return 0
    pause "$log_wait"
  done
  say "the drill task's output is incomplete"
}

# identities reads both profiles' accounts before anything is made: the
# dev profile must be the cluster's account, the foreign one another.
identities() {
  local dev_seen
  dev_seen="$(dev sts get-caller-identity --query Account --output text)" || die "the dev profile does not answer"
  [ "$dev_seen" = "$dev_account" ] || die "the dev profile is not the cluster's account"
  foreign_account="$(foreign sts get-caller-identity --query Account --output text)" || die "the foreign profile does not answer"
  [[ "$foreign_account" =~ ^[0-9]{12}$ ]] || die "the foreign profile has no account"
  [ "$foreign_account" != "$dev_account" ] || die "the foreign profile is the dev account: the drill needs an unrelated account"
}

# read_task_definition reads the codec's image and log stream.
read_task_definition() {
  local image
  image="$(dev ecs describe-task-definition --task-definition "$task_definition" \
    --query "taskDefinition.containerDefinitions[?name=='codec'].image | [0]" --output text)" || die "the task definition cannot be read"
  [[ "$image" =~ ^([a-z0-9.-]+)/([a-z0-9._/-]+)@(sha256:[0-9a-f]{64})$ ]] || die "the codec image is not pinned by digest"
  manifest_url="https://${BASH_REMATCH[1]}/v2/${BASH_REMATCH[2]}/manifests/${BASH_REMATCH[3]}"
  [ "${BASH_REMATCH[2]}" = "$repository" ] || die "the codec image is not from --repository"
  read -r engine_log_group engine_log_prefix < <(dev ecs describe-task-definition --task-definition "$task_definition" \
    --query "taskDefinition.containerDefinitions[?name=='codec'].logConfiguration.options | [0].[\"awslogs-group\",\"awslogs-stream-prefix\"]" --output text)
  [ -n "${engine_log_group:-}" ] && [ -n "${engine_log_prefix:-}" ] && [ "$engine_log_group" != None ] ||
    die "the codec container has no awslogs group and prefix"
}

# check_engine_root refuses a root without the drill's variable, one whose
# normal input is not null (its next ordinary apply would reopen the drill),
# and one whose policies have changes pending: restore would apply those too.
check_engine_root() {
  grep -qs 'variable "media_engine_drill"' "$engine_root"/*.tf || die "the engine root declares no media_engine_drill variable"
  [ -z "${TF_VAR_media_engine_drill+set}" ] || die "TF_VAR_media_engine_drill is set; unset it first"
  engine_tf init -input=false || die "the engine root does not initialise"
  normal_input_is_off || die "the engine root's normal media_engine_drill input is not null; set it back first"
  normal_plan_is_clean || die "the engine root's policies have changes pending; apply or revert them first"
}

# prepare_fixture copies the fixture into the run directory and writes
# its variables: names and account ids only.
prepare_fixture() {
  mkdir "$rundir/fixture" || die "the run directory cannot be written"
  cp "$here/media-endpoint-drill/main.tf" "$here/media-endpoint-drill/variables.tf" "$rundir/fixture/" || die "the fixture cannot be copied"
  printf '{"run_id":"%s","region":"%s","dev_profile":"%s","foreign_profile":"%s","dev_account_id":"%s","foreign_account_id":"%s","bucket":"%s","repository_arn":"%s"}\n' \
    "$run_id" "$region" "$profile" "$foreign_profile" "$dev_account" "$foreign_account" "$bucket" \
    "arn:aws:ecr:$region:$dev_account:repository/$repository" >"$rundir/fixture/terraform.tfvars.json" || die "the fixture's variables cannot be written"
}

# apply_fixture applies the fixture and checks the user it made. The two
# markers tell restore whether the first apply began and whether it exited 0.
apply_fixture() {
  say "applying the fixture"
  fixture_tf init -input=false || die "the fixture does not initialise"
  : >"$rundir/fixture-apply.started" || die "the run directory cannot be written"
  fixture_tf apply -input=false -auto-approve || die "the fixture was not applied"
  : >"$rundir/fixture-apply.finished" || die "the run directory cannot be written"
  user_arn="$("$TOFU" "-chdir=$rundir/fixture" output -raw user_arn 2>>"$rundir/tofu.log")" || die "the fixture has no user"
  [ "$user_arn" = "arn:aws:iam::$foreign_account:user/$user" ] || die "the fixture's user is not the expected one"
}

# mint makes, outside the VPC, the user's key (with the CLI, so it never
# reaches tofu's state) and, with that key alone, the presigned GET, the
# registry token and the log stream, and writes input.json.
mint() {
  local keys s3_url token v
  keys="$(retry foreign iam create-access-key --user-name "$user" --query 'AccessKey.[AccessKeyId,SecretAccessKey]' --output text)" ||
    die "the user's key was not created"
  read -r user_key_id user_secret <<<"$keys"
  keys=""
  [[ "${user_key_id:-}" =~ ^AKIA[A-Z0-9]+$ ]] && [ -n "${user_secret:-}" ] || die "the user's key was not created"
  s3_url="$(retry as_user s3 presign "s3://$bucket/$object_key" --expires-in 3600)" || die "the GET was not presigned"
  token="$(retry as_user ecr get-authorization-token --query 'authorizationData[0].authorizationToken' --output text)" ||
    die "the registry token was not minted"
  retry as_user logs create-log-stream --log-group-name "$log_group" --log-stream-name "$log_stream" || die "the log stream was not created"
  for v in "$s3_url" "$token" "$user_key_id" "$user_secret"; do
    safe "$v" || die "a minted value cannot be written as JSON"
  done
  printf '{"s3_get_url":"%s","ecr_token":"%s","ecr_manifest_url":"%s","region":"%s","access_key_id":"%s","secret_access_key":"%s","log_group":"%s","log_stream":"%s"}\n' \
    "$s3_url" "$token" "$manifest_url" "$region" "$user_key_id" "$user_secret" "$log_group" "$log_stream" >"$rundir/input.json" ||
    die "the drill's input cannot be written"
  s3_url="" token="" user_secret=""
}

# set_endpoints applies the engine root with the user admitted to the
# repository and the endpoints open ($1 true) or under their real
# policies ($1 false).
set_endpoints() {
  printf '{"media_engine_drill":{"endpoints_open":%s,"foreign_principal_arn":"%s"}}\n' "$1" "$user_arn" >"$rundir/engine-drill.tfvars.json" ||
    die "the engine root's variables cannot be written"
  engine_tf apply -input=false -auto-approve "-var-file=$rundir/engine-drill.tfvars.json" "${engine_targets[@]}" ||
    die "the engine root was not applied"
}

# phases runs A, B and C and the verdict.
phases() {
  local n
  say "phase A: the endpoints' real policies"
  set_endpoints false
  run_pass "$rundir/A.out"
  : >"$rundir/B.out"
  : >"$rundir/C.out"
  if all_lines "$rundir/A.out" 'refused (conn|[0-9]{3})'; then
    say "phase B: the endpoints opened to full access"
    set_endpoints true
    for ((n = 1; n <= passes; n++)); do
      pause "$interval"
      run_pass "$rundir/B.out"
      all_lines "$rundir/B.out" ok && break
    done
    say "phase C: the endpoints' real policies again"
    set_endpoints false
    for ((n = 1; n <= passes; n++)); do
      pause "$interval"
      run_pass "$rundir/C.out"
      all_lines "$rundir/C.out" 'refused (conn|[0-9]{3})' && break
    done
  else
    say "phase A was not refused at every endpoint; the endpoints are not opened"
  fi
  carlos_media drill endpoints-verdict "$rundir/A.out" "$rundir/B.out" "$rundir/C.out"
}

main_run() {
  local profile_="" foreign_="" cluster_="" td_="" repo_="" bucket_="" subnets_="" sg_="" root_="" v
  while [ $# -gt 0 ]; do
    case "$1" in
      --profile) profile_="${2:-}" ;;
      --foreign-profile) foreign_="${2:-}" ;;
      --cluster) cluster_="${2:-}" ;;
      --task-definition) td_="${2:-}" ;;
      --repository) repo_="${2:-}" ;;
      --bucket) bucket_="${2:-}" ;;
      --subnets) subnets_="${2:-}" ;;
      --security-group) sg_="${2:-}" ;;
      --engine-root) root_="${2:-}" ;;
      *) echo "$usage" >&2; exit 2 ;;
    esac
    shift 2 || { echo "$usage" >&2; exit 2; }
  done
  for v in "$profile_" "$foreign_" "$cluster_" "$td_" "$repo_" "$bucket_" "$subnets_" "$sg_" "$root_"; do
    [ -n "$v" ] || { echo "$usage" >&2; exit 2; }
  done
  valid_profile "$profile_" && valid_profile "$foreign_" && valid_bucket "$bucket_" || { echo "$usage" >&2; exit 2; }
  [[ "$repo_" =~ ^[A-Za-z0-9._/-]+$ ]] || { echo "$usage" >&2; exit 2; }
  [[ "$subnets_" =~ ^subnet-[0-9a-z]+(,subnet-[0-9a-z]+)*$ ]] && [[ "$sg_" =~ ^sg-[0-9a-z]+$ ]] || { echo "$usage" >&2; exit 2; }
  [ -d "$root_" ] || die "--engine-root is not a directory"
  engine_root="$(cd "$root_" && pwd)"
  valid_engine_root "$engine_root" || die "--engine-root has characters the drill cannot record"
  [[ "$cluster_" =~ ^arn:aws:ecs:([a-z0-9-]+):([0-9]{12}):cluster/[A-Za-z0-9_-]+$ ]] || die "--cluster is not a cluster ARN"
  region="${BASH_REMATCH[1]}"
  dev_account="${BASH_REMATCH[2]}"
  profile="$profile_" foreign_profile="$foreign_" cluster="$cluster_" task_definition="$td_"
  repository="$repo_" bucket="$bucket_" subnets="$subnets_" security_group="$sg_"

  # Nothing is made before both identities are known to be right.
  identities
  read_task_definition

  rundir="$(mktemp -d "${TMPDIR:-/tmp}/media-endpoint-drill.XXXXXX")" || die "no run directory"
  trap 'finish $?' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  trap 'exit 129' HUP
  say "run directory $rundir"

  run_id="$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  valid_run_id "$run_id" || die "no run id"
  user="carlos-media-drill-$run_id"
  log_group="carlos-media-endpoint-drill-$run_id"

  check_engine_root
  prepare_fixture
  write_conf || die "the run directory cannot be written"

  # From here on, every exit restores.
  changed=1
  apply_fixture
  mint
  phases
}

case "${1:-}" in
  run)
    shift
    main_run "$@"
    ;;
  restore)
    [ $# = 2 ] && [ -d "$2" ] && [ -e "$2/drill.conf" ] || { echo "$usage" >&2; exit 2; }
    rundir="$(cd "$2" && pwd)"
    if ! read_conf; then
      say "$rundir/drill.conf is damaged; nothing was changed. Restore the engine root and destroy the fixture by hand."
      report_line 1 engine-policies
      report_line 1 fixture
      exit 3
    fi
    changed=1
    finish 0
    ;;
  *)
    echo "$usage" >&2
    exit 2
    ;;
esac
