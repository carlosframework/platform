#!/usr/bin/env bash
# Deliver a copy to /run/g2-firstserve.sh during the approved drill window.
# systemd-run --unit=g2-firstserve --collect /bin/bash /run/g2-firstserve.sh --fixture <host>
# Do not pass --setenv or -E. PROC_ROOT and ID_CMD are only for offline tests.
# Record its sha256 in the window log. Only copies under /run remove themselves.
# The rehearsal must confirm that the logged host is the fixture name without a port.
# Read the stamp promptly. The ASG terminates the box and the stamp is lost.

set -u -o pipefail

PROC_ROOT=${PROC_ROOT:-/proc}
ID_CMD=${ID_CMD:-id}
fixture=''
stamp=/run/g2-firstserve.stamp
timeout=3600
journal_pid=''
matcher_pid=''

stop_journal() {
    if [[ -n "$journal_pid" ]]; then
        builtin kill -TERM "$journal_pid" 2>/dev/null || true
        wait "$journal_pid" 2>/dev/null || true
        journal_pid=''
    fi
    if [[ -n "$matcher_pid" ]]; then
        wait "$matcher_pid" 2>/dev/null || true
        matcher_pid=''
    fi
}

cleanup() {
    local status=$?
    trap - EXIT INT TERM
    stop_journal
    if [[ "$0" == /run/* && "$0" != */../* ]]; then
        rm -f -- "$0"
    fi
    printf 'First-service trigger stopped with status %s.\n' "$status"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

refuse() {
    printf '%s\n' "$1" >&2
    exit 1
}

while (( $# )); do
    case "$1" in
        --fixture|--stamp|--timeout)
            (( $# >= 2 )) || refuse "An option value is missing."
            case "$1" in
                --fixture) fixture=$2 ;;
                --stamp) stamp=$2 ;;
                --timeout) timeout=$2 ;;
            esac
            shift 2
            ;;
        *) refuse "Unknown option." ;;
    esac
done

dns_label='[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
[[ ${#fixture} -le 253 && "$fixture" =~ ^${dns_label}(\.${dns_label})+$ ]] || refuse "The fixture must be a lowercase DNS name with at least one dot."
[[ "$stamp" == /* && "$stamp" != *$'\n'* ]] || refuse "The stamp path must be absolute and contain no newline."
[[ "$timeout" =~ ^[1-9][0-9]*$ && ${#timeout} -le 10 ]] && (( timeout <= 2147483647 )) || refuse "The timeout must be a positive whole number of seconds up to 2147483647."
uid=$("$ID_CMD" -u) || refuse "Could not determine the current user."
[[ "$uid" == 0 ]] || refuse "Run this trigger as root."
systemctl is-active --quiet carlos-edge || refuse "The carlos-edge service is not active."
[[ ! -e "$stamp" && ! -L "$stamp" ]] || refuse "The stamp already exists."

printf 'Waiting for the first successful fixture response for %s.\n' "$fixture"
fixture_regex=${fixture//./\\.}
match="^g2fixture status=200 host=${fixture_regex} path=/"
# Separate descriptors keep a quiet journal from holding up timeout or cleanup.
# Use exec so the recorded child is journalctl itself, not a pipeline shell.
exec {journal_fd}< <(exec journalctl -u carlos-edge -f -n0 -o cat)
journal_pid=$!
exec {match_fd}< <(exec grep -E --line-buffered -m1 -- "$match" <&"$journal_fd")
matcher_pid=$!
IFS= read -r -t "$timeout" matched <&"$match_fd" || refuse "No matching response arrived before the journal ended or the timeout expired."
match_read_utc=$(date -u +%FT%T.%NZ) || refuse "Could not read the UTC time."
printf 'Matched the first successful fixture response for %s.\n' "$fixture"

pid=$(systemctl show -p MainPID --value carlos-edge) || refuse "Could not read the carlos-edge process ID."
[[ "$pid" =~ ^[1-9][0-9]*$ && "$pid" != 1 ]] || refuse "The carlos-edge process ID is not a process that can be suspended."
exe=$(readlink -- "$PROC_ROOT/$pid/exe") || refuse "Could not verify the carlos-edge executable."
[[ "$exe" == /opt/carlos/?* ]] || refuse "The carlos-edge executable is not under /opt/carlos."
[[ ! -e "$stamp" && ! -L "$stamp" ]] || refuse "The stamp already exists."
stop_utc=$(date -u +%FT%T.%NZ) || refuse "Could not read the UTC time."
env kill -STOP "$pid" || refuse "Could not suspend carlos-edge."
post_pid=$(systemctl show -p MainPID --value carlos-edge) || post_pid=''
post_exe=$(readlink -- "$PROC_ROOT/$pid/exe") || post_exe=''
if [[ "$post_pid" != "$pid" || "$post_exe" != "$exe" ]]; then
    printf 'Warning: The carlos-edge process ID or executable changed after STOP.\n' >&2
fi
if ! (set -o noclobber; printf 'match_read_utc=%s stop_utc=%s pid=%s\n' "$match_read_utc" "$stop_utc" "$pid" > "$stamp"); then
    refuse "The process was suspended, but its stamp could not be written."
fi
printf 'Recorded match read UTC %s and pre-STOP UTC %s for PID %s.\n' "$match_read_utc" "$stop_utc" "$pid"
stop_journal

while [[ -e "$PROC_ROOT/$pid/stat" ]]; do
    if ! IFS= read -r stat < "$PROC_ROOT/$pid/stat"; then
        [[ ! -e "$PROC_ROOT/$pid/stat" ]] && break
        refuse "Could not read the suspended process state."
    fi
    # comm can contain spaces and closing parentheses. State follows the last ).
    state=${stat##*) }
    [[ "$state" == "$stat" || ! "$state" =~ ^[A-Za-z][[:space:]] ]] && refuse "Could not parse the suspended process state."
    [[ ${state:0:1} == T ]] || break
    sleep 1 || refuse "Could not wait for the suspended process."
done
