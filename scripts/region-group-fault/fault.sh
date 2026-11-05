#!/bin/sh
# Keep the edge start independent of Python and every harness failure.
if [ "${CARLOS_P3B2_FAULT_TEST_ROOT+x}" = x ] && [ "$(/usr/bin/id -u)" = 0 ]; then
    [ "${1-}" = prestart ] && exit 0
    exit 77
fi
if [ "${CARLOS_P3B2_FAULT_TEST_ROOT+x}" != x ]; then
    PATH=/usr/sbin:/usr/bin:/sbin:/bin
    export PATH
fi
LC_ALL=C
export LC_ALL
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd) || exit 0
if [ "${1-}" = prestart ]; then
    python3 -I -B "$here/fault.py" "$@"
    exit 0
fi
exec python3 -I -B "$here/fault.py" "$@"
