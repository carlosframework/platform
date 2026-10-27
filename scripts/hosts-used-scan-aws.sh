#!/usr/bin/env bash
# scripts/hosts-used-scan-aws.sh --profile <aws-profile> --targets <coords.json> <roster.json> <scan.jsonl>
#
# The hostname history's AWS adapter (nearest-region never-reuse plan Task
# 11, spec §3b): scans every target on a `console hosts-used roster` file,
# read-only, and writes one TargetListing JSON line per target
# (internal/provision/hostsused_map.go) for `console hosts-used activate
# -roster <roster.json> -listings <scan.jsonl>`.
#
#   bucket:<name>  every current object key under the replica prefix,
#                  moves/ and seeds/ (s3api list-objects-v2, every page).
#   box:<name>     every path under the box's data directory to depth 3
#                  (find, run through `aws ssm send-command`), relative to
#                  that directory, as one find saw it.
#
# The roster is provider-neutral and names targets only, so their AWS
# coordinates come from the operator's coords file, keyed by roster target:
#
#   {"box:<name>":    {"instance": "i-...", "region": "eu-west-1", "data_dir": "/data"},
#    "bucket:<name>": {"prefix": "instances", "region": "eu-west-1"}}
#
# data_dir defaults to /data. prefix is required: it is the boxes'
# CARLOS_HIBERNATE_PREFIX as the box resolves it ("" puts replicas at the
# bucket's top level, and then the whole bucket is listed). A wrong prefix
# misses that bucket's replicas, so it is never defaulted, and it is taken
# only in plain form: segments of [A-Za-z0-9._-]+ joined by single slashes,
# none of them "." or "..", or "". Its first segment may not be moves or
# seeds: the mapper reads those roots before the replica prefix, so a
# replica under them would be taken for another host's move or seed data.
# Any other prefix stops the whole run before any AWS call. region is
# optional for a bucket.
#
# Any failure for a target (no coordinates, an AWS error, a command that
# failed or timed out, a find that failed) gives that target ok:false and
# the error, which activate refuses. SSM returns at most 24,000 characters
# of output, so a box's listing comes back in pages of HOSTS_SCAN_PAGE
# characters. A busy box's files come and go between commands (SQLite -wal
# and -shm files), so the box runs find ONCE (#444), with
# -ignore_readdir_race so a file that vanishes mid-walk is not an error,
# and keeps the result, gzipped and base64-encoded, in a scratch file made
# by mktemp in /run (root-only, tmpfs). Every page is cut from that file
# and carries the snapshot's sha256, length and line count, and the
# reassembled listing must match all three. Nothing is truncated silently.
# The scratch file is removed by its exact name once the box is paged,
# whether paging worked or not; a box whose snapshot command fails removes
# its own. Each snapshot also starts a detached timer that removes that
# same path after HOSTS_SCAN_EXPIRE seconds (900), so a file whose name
# never reached the scan (a lost or cut first response, an interrupted
# run) does not outlive it for long. A box paged slower than that fails
# cleanly: its next page finds the file gone.
#
# Read-only for platform data: the only AWS calls are s3api
# list-objects-v2, ssm send-command (running find, cut and rm of the
# scan's own scratch file) and ssm get-command-invocation. Exit 0 when
# every target is ok, 1 when any is not (the output file is still
# written), 2 on bad arguments, a prefix not in plain form, or an output
# file that could not be written. HOSTS_SCAN_POLL, HOSTS_SCAN_WAIT,
# HOSTS_SCAN_PAGE, HOSTS_SCAN_RUNDIR (the boxes' scratch directory, /run)
# and HOSTS_SCAN_EXPIRE exist for tests.
set -uo pipefail
export LC_ALL=C
usage() { echo "usage: hosts-used-scan-aws.sh --profile <aws-profile> --targets <coords.json> <roster.json> <scan.jsonl>" >&2; exit 2; }
profile="" coords=""
while [ $# -gt 0 ]; do
  case "$1" in
    --profile) [ $# -ge 2 ] || usage; profile="$2"; shift 2 ;;
    --targets) [ $# -ge 2 ] || usage; coords="$2"; shift 2 ;;
    --) shift; break ;;
    -*) usage ;;
    *) break ;;
  esac
done
[ $# -eq 2 ] && [ -n "$profile" ] && [ -n "$coords" ] || usage
roster="$1" out="$2"
poll="${HOSTS_SCAN_POLL:-2}"
wait_s="${HOSTS_SCAN_WAIT:-300}"
page="${HOSTS_SCAN_PAGE:-20000}"
case "$page" in ''|*[!0-9]*) echo "HOSTS_SCAN_PAGE must be a number" >&2; exit 2 ;; esac
# SSM keeps the first 24,000 characters of output; a page and its header
# line must fit.
[ "$page" -ge 1 ] && [ "$page" -le 23000 ] || { echo "HOSTS_SCAN_PAGE must be 1 to 23000" >&2; exit 2; }
rundir="${HOSTS_SCAN_RUNDIR:-/run}"
# It is written into the box's commands, so only a plain absolute path.
[[ "$rundir" =~ ^/[A-Za-z0-9._/-]*$ ]] || { echo "HOSTS_SCAN_RUNDIR must be a plain absolute path" >&2; exit 2; }
expire="${HOSTS_SCAN_EXPIRE:-900}"
[[ "$expire" =~ ^[1-9][0-9]{0,5}$ ]] || { echo "HOSTS_SCAN_EXPIRE must be a number of seconds" >&2; exit 2; }
command -v jq >/dev/null || { echo "hosts-used-scan: jq is required" >&2; exit 2; }
command -v aws >/dev/null || { echo "hosts-used-scan: the aws CLI is required" >&2; exit 2; }
targets="$(jq -r 'if (.targets|type) == "array" and all(.targets[]; type == "string") then .targets[] else error("no targets array") end' "$roster")" || {
  echo "hosts-used-scan: $roster is not a roster: it needs a targets array of strings" >&2; exit 2; }
jq -e 'type == "object"' "$coords" >/dev/null 2>&1 || { echo "hosts-used-scan: $coords is not a JSON object" >&2; exit 2; }
# Every bucket's prefix in plain form, checked on the JSON value itself (a
# shell capture would drop a trailing newline), before anything is listed.
notplain="$(jq -rn --slurpfile r "$roster" --slurpfile c "$coords" '
  def plain: . == "" or (split("/") | all(. != "" and . != "." and . != ".."
    and (explode | all(. as $x | ($x >= 48 and $x <= 57) or ($x >= 65 and $x <= 90) or ($x >= 97 and $x <= 122)
      or $x == 45 or $x == 46 or $x == 95))));
  $r[0].targets[] | select(startswith("bucket:")) as $t | $c[0][$t]
  | select(type == "object" and has("prefix")) | .prefix
  | if type != "string" or (plain|not) then "plain\t" + $t
    elif (split("/")[0]) == "moves" or (split("/")[0]) == "seeds" then "root\t" + $t
    else empty end')" || {
  echo "hosts-used-scan: could not check the prefixes in $coords" >&2; exit 2; }
if [ -n "$notplain" ]; then
  while IFS=$'\t' read -r why t; do
    if [ "$why" = root ]; then
      echo "hosts-used-scan: the prefix for $t in $coords starts with moves or seeds, where the platform keeps move and seed data, so its replicas cannot be told apart. a box with such a CARLOS_HIBERNATE_PREFIX cannot be scanned" >&2
      continue
    fi
    echo "hosts-used-scan: the prefix for $t in $coords is not in plain form. write it as the box resolves CARLOS_HIBERNATE_PREFIX: segments of letters, digits, '.', '_' and '-' joined by single slashes, with no '.' or '..' segment and no slash at either end, or \"\" for the top level" >&2
  done <<<"$notplain"
  exit 2
fi
export AWS_PAGER=""
work="$(mktemp -d "${TMPDIR:-/tmp}/hosts-used-scan.XXXXXX")" || exit 2
part="$(mktemp "$out.XXXXXX")" || { rm -rf "$work"; exit 2; }
# A box snapshot not yet removed ("<region> <instance> <path>"): removed on
# the way out too, so an interrupted run leaves nothing on a box.
pending=""
trap 'drop_pending; rm -rf "$work"; rm -f "$part"' EXIT
trap 'exit 130' INT TERM

awsp() { aws --profile "$profile" "$@" </dev/null; }
sha256() { if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi | cut -d' ' -f1; }
# oneline: an AWS error's text, on one line, short enough for a report.
oneline() { tr '\n' ' ' | sed 's/  */ /g; s/^ //; s/ $//' | cut -c1-400; }

# put <line>: append one line to the output, or stop: a scan whose output
# could not be written in full is never published.
put() { printf '%s\n' "$1" >>"$part" || { echo "hosts-used-scan: could not write $part" >&2; exit 2; }; }
fail=0
emit_fail() { # <target name> <kind> <error>
  local line
  line="$(jq -nc --arg t "$1" --arg k "$2" --arg e "$3" '{target:$t,kind:$k,ok:false,error:$e,entries:[]}')" || {
    echo "hosts-used-scan: could not report $2:$1" >&2; exit 2; }
  put "$line"
  echo "FAIL $2:$1: $3" >&2
  fail=1
}
coord() { # <roster target> <field>: the field, or exit 1 when absent
  jq -er --arg t "$1" --arg f "$2" '.[$t] | if type == "object" and has($f) and (.[$f]|type) == "string" then .[$f] else error("missing") end' "$coords" 2>/dev/null
}

# list_prefix <bucket> <region> <prefix>: append every page's keys, one JSON
# array per line, to $work/keys; on failure set $err and return 1.
list_prefix() {
  local b="$1" r="$2" p="$3" token="" resp pg trunc n=0
  while :; do
    set -- s3api list-objects-v2 --bucket "$b" --prefix "$p" --max-keys 1000 --no-paginate --output json
    [ -n "$r" ] && set -- "$@" --region "$r"
    [ -n "$token" ] && set -- "$@" --continuation-token "$token"
    resp="$(awsp "$@" 2>"$work/err")" || { err="list s3://$b/$p: $(oneline <"$work/err")"; return 1; }
    n=$((n + 1))
    # A reply is a page only when it is exactly one JSON object whose
    # Contents is absent or an array of objects, each with a non-empty
    # string Key under the prefix asked for; whose KeyCount counts them;
    # and whose IsTruncated is a boolean, true with a non-empty
    # NextContinuationToken and false with none. Anything else fails the
    # bucket, and never reads as no keys or as the last page.
    pg="$(jq -cse --arg p "$p" '
      if length == 1 and (.[0]|type) == "object" then .[0] else error("not one object") end
      | if has("Contents") and ((.Contents|type) != "array"
          or (all(.Contents[]; type == "object" and (.Key|type) == "string" and .Key != "" and (.Key|startswith($p))) | not))
        then error("contents") else . end
      | (if has("Contents") then .Contents else [] end) as $c
      | if (.IsTruncated|type) != "boolean" then error("truncated") else . end
      | if (.KeyCount|type) != "number" or .KeyCount != ($c|length) then error("count") else . end
      | if .IsTruncated then (if (.NextContinuationToken|type) == "string" and .NextContinuationToken != "" then . else error("token") end)
        elif has("NextContinuationToken") and .NextContinuationToken != null then error("token") else . end
      | [[$c[].Key], .IsTruncated, (.NextContinuationToken // "")]' <<<"$resp" 2>/dev/null)" || {
      err="list s3://$b/$p: page $n is not a well-formed listing"; return 1; }
    jq -c '.[0]' <<<"$pg" >>"$work/keys" || { err="list s3://$b/$p: could not keep page $n"; return 1; }
    trunc="$(jq -r '.[1]' <<<"$pg")"
    [ "$trunc" = true ] || return 0
    token="$(jq -r '.[2]' <<<"$pg")"
  done
}

scan_bucket() { # <roster target> <bucket>
  local t="$1" b="$2" prefix region p line
  prefix="$(coord "$t" prefix)" || { emit_fail "$b" bucket "no prefix for $t in $coords"; return; }
  region="$(coord "$t" region)" || region=""
  # The prefix is in plain form: checked for every bucket before the scan.
  : >"$work/keys"
  err=""
  if [ -z "$prefix" ]; then
    list_prefix "$b" "$region" "" || { emit_fail "$b" bucket "$err"; return; }
  else
    for p in "$prefix/" moves/ seeds/; do
      list_prefix "$b" "$region" "$p" || { emit_fail "$b" bucket "$err"; return; }
    done
  fi
  line="$(jq -cs --arg t "$b" --arg p "$prefix" '{target:$t,kind:"bucket",prefix:$p,ok:true,entries:(add // [] | unique)}' "$work/keys")" || {
    emit_fail "$b" bucket "could not assemble the listing"; return; }
  put "$line"
  echo "ok   bucket:$b: $(jq '.entries|length' <<<"$line") keys" >&2
}

# The box's commands, POSIX sh, as AWS-RunShellScript runs them (as root).
#
# snapshot_script <data dir>: run find once and keep the listing in a
# scratch file made by mktemp in $rundir, then print its first page. The
# file's first line is the header, "hosts-used-scan v2 <sha256> <length>
# <lines> <name>", where sha256 and the line count are of find's own
# checked output, length is that of the gzipped, base64-encoded listing on
# the second line, and name is the random part of the file's name. A
# failed or partial encoder can only make the reassembled listing disagree
# with them, which fails the box. Until the file is complete, an exit
# removes it. -ignore_readdir_race: a file that vanishes while find walks
# (a SQLite -wal or -shm file closing) is not an error; any other find
# error is.
snapshot_script() {
  cat <<EOF
export LC_ALL=C
umask 077
cd '$1' || { echo "cannot enter $1" >&2; exit 3; }
snap=\$(mktemp '$rundir/hosts-used-scan.XXXXXXXXXX') || { echo "cannot make a scratch file in $rundir" >&2; exit 7; }
trap 'rm -f "\$snap"' EXIT
# The bounded expiry: this exact path, whatever happens to this command's
# response. Detached and silent, so the command still returns at once.
if command -v setsid >/dev/null 2>&1; then
  setsid sh -c 'sleep $expire; rm -f -- "\$1"' sh "\$snap" </dev/null >/dev/null 2>&1 &
else
  sh -c 'sleep $expire; rm -f -- "\$1"' sh "\$snap" </dev/null >/dev/null 2>&1 &
fi
nl='
'
bad=\$(find . -maxdepth 3 -ignore_readdir_race -name "*\${nl}*" -print) || { echo "find failed under $1" >&2; exit 4; }
[ -z "\$bad" ] || { echo "a path under $1 has a newline in its name" >&2; exit 5; }
list=\$(find . -maxdepth 3 -ignore_readdir_race -print) || { echo "find failed under $1" >&2; exit 4; }
sum=\$(printf '%s\n' "\$list" | sha256sum | cut -d' ' -f1)
n=\$(printf '%s\n' "\$list" | wc -l | tr -d ' ')
blob=\$(printf '%s\n' "\$list" | gzip -n -c | base64 | tr -d '\n')
case "\$sum" in *[!0-9a-f]*|'') sum=bad ;; esac
case "\$n" in *[!0-9]*|'') n=bad ;; esac
[ "\${#sum}" -eq 64 ] && [ "\$n" != bad ] && [ -n "\$blob" ] || { echo "could not encode the listing of $1" >&2; exit 6; }
printf 'hosts-used-scan v2 %s %s %s %s\n%s\n' "\$sum" "\${#blob}" "\$n" "\${snap##*.}" "\$blob" >"\$snap" || { echo "could not write the scratch file in $rundir" >&2; exit 7; }
trap - EXIT
head -n 1 "\$snap"
sed -n '2p' "\$snap" | cut -c 1-$2
EOF
}

# page_script <name> <first char> <last char>: one page of a snapshot.
page_script() {
  cat <<EOF
export LC_ALL=C
snap='$rundir/hosts-used-scan.$1'
[ -f "\$snap" ] && [ ! -L "\$snap" ] || { echo "the scratch listing \$snap is gone" >&2; exit 8; }
head -n 1 "\$snap"
sed -n '2p' "\$snap" | cut -c $2-$3
EOF
}

# drop_snapshot <region> <instance> <name>: remove the box's scratch file by
# its exact name, and say so when that fails; the listing itself stands.
drop_snapshot() {
  local f="$rundir/hosts-used-scan.$3"
  if ssm_run "$1" "$2" "rm -f -- '$f' && [ ! -e '$f' ]"; then
    pending=""
  else
    echo "WARN box $2: could not remove the scratch listing $f ($err). remove it by hand" >&2
    pending=""
  fi
}
drop_pending() {
  [ -n "$pending" ] || return 0
  local r i n err=""
  read -r r i n <<<"$pending"
  drop_snapshot "$r" "$i" "$n"
}

# ssm_run <region> <instance> <script>: run it and leave its stdout in
# $work/stdout; on failure set $err and return 1.
ssm_run() {
  local r="$1" i="$2" id deadline resp status
  id="$(awsp ssm send-command --region "$r" --instance-ids "$i" --document-name AWS-RunShellScript \
    --comment "hosts-used scan: read-only find" --timeout-seconds 60 \
    --parameters "$(jq -nc --arg c "$3" '{commands:[$c],executionTimeout:["120"]}')" \
    --query Command.CommandId --output text 2>"$work/err")" || { err="ssm send-command to $i: $(oneline <"$work/err")"; return 1; }
  [ -n "$id" ] && [ "$id" != None ] || { err="ssm send-command to $i returned no command id"; return 1; }
  deadline=$((SECONDS + wait_s))
  while :; do
    sleep "$poll"
    if resp="$(awsp ssm get-command-invocation --region "$r" --command-id "$id" --instance-id "$i" --output json 2>"$work/err")"; then
      status="$(jq -r '.Status // empty' <<<"$resp")"
      case "$status" in
        Success)
          jq -r '.StandardOutputContent // empty' <<<"$resp" >"$work/stdout"; return 0 ;;
        Pending|InProgress|Delayed|"") ;;
        *)
          err="command $id on $i: $status (exit $(jq -r '.ResponseCode // "?"' <<<"$resp")): $(jq -r '.StandardErrorContent // empty' <<<"$resp" | oneline)"
          return 1 ;;
      esac
    elif ! grep -q InvocationDoesNotExist "$work/err"; then
      err="ssm get-command-invocation $id on $i: $(oneline <"$work/err")"; return 1
    fi
    [ "$SECONDS" -lt "$deadline" ] || { err="command $id on $i: no result after ${wait_s}s"; return 1; }
  done
}

# box_listing <region> <instance> <data dir>: one snapshot, reassembled
# from pages, in $work/listing; on failure set $err and return 1 (2 when
# the snapshot's header changed between pages, which is worth a retry with
# a new snapshot). The box's scratch file is removed either way.
box_listing() {
  local r="$1" i="$2" d="$3" name="" rc
  box_pages "$r" "$i" "$d"; rc=$?
  [ -z "$name" ] || { local keep="$err"; drop_snapshot "$r" "$i" "$name"; err="$keep"; }
  return "$rc"
}
box_pages() {
  local r="$1" i="$2" d="$3" first=1 header="" total=1 got want h
  : >"$work/blob"
  while [ "$first" -le "$total" ]; do
    if [ -z "$header" ]; then
      ssm_run "$r" "$i" "$(snapshot_script "$d" "$page")" || return 1
    else
      ssm_run "$r" "$i" "$(page_script "$name" "$first" $((first + page - 1)))" || return 1
    fi
    h="$(head -n1 "$work/stdout")"
    case "$h" in "hosts-used-scan v2 "*) ;; *) err="$i: no listing header in the command's output"; return 1 ;; esac
    if [ -z "$header" ]; then
      # The name goes into the next commands, so only mktemp's own shape.
      name="$(cut -d' ' -f6 <<<"$h")"
      [[ "$name" =~ ^[A-Za-z0-9]{10}$ ]] || { name=""; err="$i: a bad listing header: $h"; return 1; }
      pending="$r $i $name"
      header="$h"
      total="$(cut -d' ' -f4 <<<"$h")"
      case "$total" in ''|*[!0-9]*) err="$i: a bad listing header: $h"; return 1 ;; esac
    elif [ "$h" != "$header" ]; then
      err="$i: the scratch listing under $rundir changed while it was paged"; return 2
    fi
    got="$(sed -n '2p' "$work/stdout" | tr -d '\r\n')"
    want=$((total - first + 1)); [ "$want" -gt "$page" ] && want="$page"
    [ "${#got}" -eq "$want" ] || { err="$i: page at $first has ${#got} characters, want $want: the output was cut short"; return 1; }
    printf '%s' "$got" >>"$work/blob"
    first=$((first + page))
  done
  base64 -d <"$work/blob" 2>/dev/null | gunzip -c >"$work/listing" 2>/dev/null || { err="$i: the listing does not decode"; return 1; }
  [ "$(sha256 <"$work/listing")" = "$(cut -d' ' -f3 <<<"$header")" ] || { err="$i: the listing's checksum does not match"; return 1; }
  [ "$(wc -l <"$work/listing" | tr -d ' ')" = "$(cut -d' ' -f5 <<<"$header")" ] || { err="$i: the listing's line count does not match"; return 1; }
}

scan_box() { # <roster target> <box>
  local t="$1" x="$2" inst region dir try rc line
  inst="$(coord "$t" instance)" || { emit_fail "$x" box "no instance for $t in $coords"; return; }
  region="$(coord "$t" region)" || { emit_fail "$x" box "no region for $t in $coords"; return; }
  dir="$(coord "$t" data_dir)" || dir=/data
  [[ "$inst" =~ ^m?i-[0-9a-f]+$ ]] || { emit_fail "$x" box "instance $inst is not an instance id"; return; }
  [[ "$region" =~ ^[a-z0-9-]+$ ]] || { emit_fail "$x" box "region $region is not a region"; return; }
  [[ "$dir" =~ ^/[A-Za-z0-9._/-]*$ ]] || { emit_fail "$x" box "data_dir $dir is not a plain absolute path"; return; }
  err=""
  for try in 1 2 3; do
    box_listing "$region" "$inst" "$dir"; rc=$?
    [ "$rc" -eq 2 ] || break
  done
  [ "$rc" -eq 0 ] || { emit_fail "$x" box "$err"; return; }
  # find's output names the directory itself and never an empty path;
  # anything else is not a listing of it.
  grep -qx '\.' "$work/listing" && ! grep -q '^$' "$work/listing" || { emit_fail "$x" box "$inst: the listing under $dir is not find's output"; return; }
  line="$(jq -Rnc --arg t "$x" '{target:$t,kind:"box",ok:true,entries:[inputs | select(. != ".") | sub("^\\./"; "")]}' <"$work/listing")" || {
    emit_fail "$x" box "could not assemble the listing"; return; }
  put "$line"
  echo "ok   box:$x: $(jq '.entries|length' <<<"$line") paths" >&2
}

while IFS= read -r t; do
  [ -n "$t" ] || continue
  case "$t" in
    bucket:*) scan_bucket "$t" "${t#bucket:}" ;;
    box:*) scan_box "$t" "${t#box:}" ;;
    *) emit_fail "${t#*:}" "${t%%:*}" "the scan does not know this kind of target" ;;
  esac
done <<<"$targets"
mv "$part" "$out" || exit 2
exit "$fail"
