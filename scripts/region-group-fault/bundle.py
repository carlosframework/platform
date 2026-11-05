import argparse
import hashlib
import io
import json
from pathlib import Path
import tarfile

TEXT = json.loads(Path(__file__).with_name('text.json').read_text())

MEMBERS = ('fault.py', 'fault.sh', 'text.json')


def build(directory=None):
    directory = Path(directory) if directory else Path(__file__).parent
    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode='w', format=tarfile.USTAR_FORMAT) as tar:
        for name in sorted(MEMBERS):
            data = (directory / name).read_bytes()
            entry = tarfile.TarInfo(name)
            entry.size = len(data)
            entry.mtime = entry.uid = entry.gid = 0
            entry.mode = 0o600
            tar.addfile(entry, io.BytesIO(data))
    value = out.getvalue()
    if len(value) > 45000:
        raise ValueError(TEXT['bundle_size'])
    return value


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    data = build()
    args.output.write_bytes(data)
    print(hashlib.sha256(data).hexdigest())
