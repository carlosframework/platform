import argparse
import base64
import hashlib
import json
from pathlib import Path
import re
import sys
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))
from scripts import region_group_frames as frames
from bundle import build

TEXT = dict(json.loads(Path(__file__).with_name('text.json').read_text()),
            session_cleanup=frames.roll.TEXT['session_cleanup'])


def command(verb, nonce, **fields):
    if verb == 'install':
        data = build()
        return frames.install_command(base64.b64encode(data).decode(), hashlib.sha256(data).hexdigest(), nonce)
    return frames.harness_command(verb, nonce, **fields)


def result(output, nonce):
    rows = re.findall(re.escape(nonce) + r':BEGIN\r?\n(.*?)\r?\n' +
                      re.escape(nonce) + r':END:([0-9]+)(?:\r?\n|$)', output, re.S)
    if len(rows) != 1 or rows[0][1] != '0' or len(rows[0][0].encode()) > 8192:
        raise RuntimeError(TEXT['remote'])
    return rows[0][0]


def send(config, target, verb, **fields):
    nonce = uuid.uuid4().hex
    cmd = command(verb, nonce, **fields)
    adapter = frames.roll.AWS(config)
    try:
        output = adapter.invoke('ssm', 'start-session', ['--target', target,
            '--document-name', config['document'], '--parameters', json.dumps({'command': [cmd]})],
            timeout=120, raw=True)
    except BaseException:
        if adapter.last_session_id:
            try:
                adapter.invoke('ssm', 'terminate-session', ['--session-id', adapter.last_session_id])
            except BaseException:
                try:
                    print(TEXT['session_cleanup'], file=sys.stderr)
                except OSError:
                    pass
        raise
    return result(output, nonce)


def main():
    p = argparse.ArgumentParser(description=TEXT['required'])
    for name in ('profile', 'region', 'document', 'target'):
        p.add_argument('--' + name, required=True)
    p.add_argument('verb', choices=['install', 'status', 'arm-fault', 'arm-pause', 'fault-now',
                                   'disarm', 'remove', 'uninstall'])
    for name in ('iid', 'boot', 'transaction', 'minutes'):
        p.add_argument('--' + name)
    p.add_argument('--dry-run', action='store_true')
    a = p.parse_args()
    fields = {key: getattr(a, key) for key in ('iid', 'boot', 'transaction', 'minutes')
              if getattr(a, key) is not None}
    if a.verb == 'install' and fields:
        p.error(TEXT['required'])
    if 'iid' in fields and fields['iid'] != a.target:
        p.error(TEXT['required'])
    if a.dry_run:
        print(command(a.verb, uuid.uuid4().hex, **fields))
    else:
        print(send(dict(profile=a.profile, region=a.region, document=a.document),
                   a.target, a.verb, **fields))


if __name__ == '__main__':
    main()
