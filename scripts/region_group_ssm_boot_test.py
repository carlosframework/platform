import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

TEMPLATE = Path(__file__).resolve().parent.parent / 'infra/modules/region-host/group-init.sh.tftpl'
STAGING = '/var/lib/carlos-group-boot'


class SSMBootTests(unittest.TestCase):
    def test_install_order(self):
        source = TEMPLATE.read_text()
        steps = [
            'systemctl mask --now apt-daily.timer',
            "'/etc/systemd/system/carlos-edge.service.d/50-group.conf':",
            'apt-get -y -q install nftables chrony awscli iproute2 curl',
            'nft list table inet carlos_group_imds >/dev/null',
            '# install maintenance channel',
            'dpkg -i /var/lib/carlos-group-boot/amazon-ssm-agent.deb',
            'systemctl enable --now amazon-ssm-agent',
            'systemctl is-active --quiet amazon-ssm-agent',
            '# fetch verified bootstrap',
            'python3 -I /var/lib/carlos-group-boot/carlos_group_boot_verify.py',
            '( umask 022; exec /var/lib/carlos-group-boot/bootstrap system host-env write',
            'systemctl start carlos-edge.service',
        ]
        positions = [source.index(step) for step in steps]
        self.assertEqual(positions, sorted(positions))
        self.assertIn('https://s3.$AWS_REGION.amazonaws.com/amazon-ssm-$AWS_REGION/latest/debian_arm64/amazon-ssm-agent.deb', source)
        self.assertNotIn('AWS-UpdateSSMAgent', source)

    def test_install_without_tmpdir(self):
        with tempfile.TemporaryDirectory(dir=os.environ.get('TMPDIR')) as fallback:
            with mock.patch.dict(os.environ), mock.patch.object(tempfile, 'tempdir', fallback):
                os.environ.pop('TMPDIR', None)
                self.test_install_failures_stop_boot()

    def test_install_failures_stop_boot(self):
        source = TEMPLATE.read_text()
        block = source.split('# install maintenance channel\n', 1)[1].split('# configure chrony', 1)[0]
        with tempfile.TemporaryDirectory(dir=os.environ.get('TMPDIR')) as tmp:
            root = Path(tmp)
            for command in ('curl', 'dpkg', 'systemctl'):
                stub = root / command
                stub.write_text('#!/bin/sh\nprintf "%s %s %s\\n" "$(basename "$0")" "$(umask)" "$*" >> "$LOG"\n'
                                'test "$(basename "$0") $1" != "$FAIL_AT"\n')
                stub.chmod(0o700)
            for failure in ('', 'curl -fsSL', 'dpkg -i', 'systemctl enable', 'systemctl is-active'):
                with self.subTest(failure=failure):
                    log = root / 'log'
                    log.unlink(missing_ok=True)
                    env = dict(os.environ, PATH=str(root) + ':' + os.environ['PATH'],
                               AWS_REGION='eu-west-1', LOG=str(log), FAIL_AT=failure)
                    script = source.split('%{ for', 1)[0] + block.replace(STAGING, tmp)
                    script += '\nprintf "edge %s\\n" "$(umask)" >> "$LOG"\n'
                    result = subprocess.run(['sh', '-c', script], env=env, capture_output=True, text=True)
                    calls = log.read_text()
                    self.assertEqual(result.returncode == 0, not failure, result.stderr)
                    self.assertEqual('edge 0077' in calls, not failure)
                    if not failure:
                        self.assertIn('dpkg 0077 -i ', calls)
                        self.assertIn('systemctl 0077 enable --now amazon-ssm-agent', calls)
                        self.assertIn('systemctl 0077 is-active --quiet amazon-ssm-agent', calls)


if __name__ == '__main__':
    unittest.main()
