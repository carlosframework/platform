#!/bin/bash
set -Eeuo pipefail

# Operator-facing output, collected here for the copy pass.
readonly PASS='Chrony checks passed.'
readonly ARGUMENT_FAILURE='Invalid arguments. Use no arguments or only --check.'
readonly PREFLIGHT_FAILURE='Run this script as root on a fixed box with /etc/carlos present.'
readonly CONFIG_FAILURE='Chrony configuration checks failed. Check the paths, fixed box settings and installed chrony package.'
readonly CLOCK_FAILURE='Chrony did not find an Amazon Time Sync source within 20 seconds. Check chrony sources and network access.'
readonly SERVICE_FAILURE='Chrony service checks failed. Enable chrony and confirm that systemd-timesyncd is inactive.'
readonly COMMAND_FAILURE='Command failed at line %s: %s. Check the command error and the current state below.\n'
readonly ROLLBACK='To restore the previous time service, run NEEDRESTART_MODE=l DEBIAN_FRONTEND=noninteractive apt-get -y -q -o DPkg::Lock::Timeout=120 install systemd-timesyncd. This removes chrony.'

readonly CONF='/etc/chrony/conf.d/carlos-fixed.conf'
readonly SOURCE='server 169.254.169.123 prefer iburst minpoll 4 maxpoll 4'
check=false
mutating=false
if (( $# == 1 )) && [[ $1 == --check ]]; then
    check=true
elif (( $# != 0 )); then
    printf '%s\n' "$ARGUMENT_FAILURE" >&2
    exit 1
fi
if [[ $(id -u) != 0 || ! -d /etc/carlos ]]; then
    printf '%s\n' "$PREFLIGHT_FAILURE" >&2
    exit 1
fi

failure() {
    trap - ERR
    printf '%s\n' "$1" >&2
    if "$mutating"; then
        printf '%s\n' 'Current package states.' >&2
        package_states >&2
        service_states >&2
        printf '%s\n' "$ROLLBACK" >&2
    fi
    exit 1
}
command_failure() {
    failure "$(printf "$COMMAND_FAILURE" "$1" "$2")"
}
trap 'command_failure "$LINENO" "$BASH_COMMAND"' ERR
check_paths() {
    # Check parent directories too, including dangling destination links.
    [[ ! -L /etc/chrony && ! -L /etc/chrony/conf.d && ! -L $CONF ]] || failure "$CONFIG_FAILURE"
    [[ ! -e $CONF || -f $CONF ]] || failure "$CONFIG_FAILURE"
}
service_states() {
    chrony_enabled=$(systemctl is-enabled chrony.service) || true
    chrony_active=$(systemctl is-active chrony.service) || true
    timesyncd_active=$(systemctl is-active systemd-timesyncd.service) || true
    printf 'Chrony service enablement is %s.\n' "${chrony_enabled:-unknown}"
    printf 'Chrony service activity is %s.\n' "${chrony_active:-unknown}"
    printf 'Systemd timesyncd service activity is %s.\n' "${timesyncd_active:-unknown}"
}
package_states() {
    # An absent package is useful evidence before installation, not a fatal error.
    dpkg-query -W -f='${binary:Package} ${Status}\n' chrony || true
    dpkg-query -W -f='${binary:Package} ${Status}\n' systemd-timesyncd || true
}

check_paths
states=$(package_states)
if "$check"; then
    printf '%s\n' 'Current package states.' "$states"
    service_states
    [[ $chrony_enabled == enabled && $timesyncd_active == inactive ]] || failure "$SERVICE_FAILURE"
    [[ $states == *'chrony install ok installed'* ]] || failure "$CONFIG_FAILURE"
    [[ -f $CONF ]] && cmp -s "$CONF" <(printf '%s\n' "$SOURCE") || failure "$CONFIG_FAILURE"
    cat "$CONF"
else
    printf '%s\n' 'Package states before installation.' "$states"
    restart=false
    [[ $states == *'chrony install ok installed'* ]] || restart=true
    mutating=true
    NEEDRESTART_MODE=l DEBIAN_FRONTEND=noninteractive apt-get -q -o DPkg::Lock::Timeout=120 update
    NEEDRESTART_MODE=l DEBIAN_FRONTEND=noninteractive apt-get -y -q -o DPkg::Lock::Timeout=120 \
        -o Dpkg::Options::=--force-confold install chrony
    printf '%s\n' 'Package states after installation.'
    package_states
    check_paths
    # mktemp uses the operator's on-disk TMPDIR, or /var/tmp when it is unset.
    staging=$(mktemp "${TMPDIR:-/var/tmp}/carlos-chrony.XXXXXXXX")
    trap 'rm -f -- "$staging"' EXIT
    printf '%s\n' "$SOURCE" > "$staging"
    if ! cmp -s "$staging" "$CONF"; then
        install -o root -g root -m 0644 "$staging" "$CONF"
        restart=true
    fi
    systemctl enable chrony.service
    if "$restart"; then
        systemctl restart chrony.service
    fi
fi

# Match the group bootstrap's selected/candidate source rule. Cap slow chronyc
# calls as well as the 20 one-second attempts so a stuck daemon cannot hang us.
deadline=$((SECONDS + 20))
synced=false
for ((attempt = 0; attempt < 20; attempt++)); do
    remaining=$((deadline - SECONDS))
    (( remaining > 0 )) || break
    limit=2
    (( remaining >= limit )) || limit=$remaining
    sources=$(timeout "$limit" chronyc -n sources) || sources=''
    if awk '$1 ~ /^\^[*+]$/ && $2 == "169.254.169.123" { found=1 } END { exit !found }' <<< "$sources"; then
        printf '%s\n' "$sources"
        synced=true
        break
    fi
    (( SECONDS < deadline )) || break
    sleep 1
done
"$synced" || failure "$CLOCK_FAILURE"
if ! "$check"; then
    chronyc waitsync 20 2
fi
systemd-run --wait --pipe --quiet --collect \
    -p RuntimeMaxSec=30 \
    -p User=carlos \
    -p NoNewPrivileges=yes \
    -p ProtectSystem=strict \
    -p RestrictAddressFamilies='AF_INET AF_INET6 AF_UNIX' \
    -p SystemCallFilter=@system-service \
    /usr/bin/chronyc -c tracking
printf '%s\n' "$PASS"
