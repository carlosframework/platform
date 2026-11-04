import os
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

TEMPLATE = Path(__file__).resolve().parent.parent / 'infra/modules/region-host/group-init.sh.tftpl'
STAGING = '/var/lib/carlos-group-boot'
HOSTENV = '( umask 022; exec ' + STAGING + '/bootstrap system host-env write --group --deployment "$CARLOS_DEPLOYMENT" --region "$CARLOS_REGION" --aws-region "$AWS_REGION" --install )'
HAIRPIN = STAGING + '/bootstrap instance-control --group-hairpin-install'
IDENTITY = "subprocess.check_call([work + 'bootstrap', 'instance-control', '--group-hairpin-verify-identity'], timeout=10)"
DROPIN = '/etc/systemd/system/carlos-instance-control.service.d'

STUB = textwrap.dedent('''\
    #!/bin/sh
    echo "$(umask) $*" >> "$STUB_LOG"
    mkdir "$STUB_DIR/implicit"
    : > "$STUB_DIR/implicit/file"
    exit "${STUB_EXIT:-0}"
''')


class UmaskTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.lines = TEMPLATE.read_text().split('\n')

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get('TMPDIR'))
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)
        self.stub = self.dir / 'stub'
        self.stub.write_text(STUB)
        self.stub.chmod(0o700)
        self.log = self.dir / 'log'
        self.env = dict(os.environ, STUB_LOG=str(self.log), CARLOS_DEPLOYMENT='d', CARLOS_REGION='r', AWS_REGION='a')

    def run_sh(self, line, exit_code):
        line = line.replace(STAGING + '/bootstrap', str(self.stub))
        self.assertIn(str(self.stub), line)
        work = self.dir / ('w%d' % exit_code)
        work.mkdir()
        env = dict(self.env, STUB_DIR=str(work), STUB_EXIT=str(exit_code))
        out = subprocess.run(['sh', '-c', 'umask 077\n' + line + '\nstatus=$?\necho "parent $(umask) $status"'], env=env, capture_output=True, text=True, check=True)
        return work, out.stdout.split()

    def child_umask(self):
        return self.log.read_text().split()[0]

    def test_template_has_exact_lines(self):
        for line in (HOSTENV, HAIRPIN, IDENTITY):
            self.assertEqual(self.lines.count(line), 1, line)
        self.assertEqual(self.lines[2], 'umask 077')
        self.assertEqual(sum('umask' in line for line in self.lines), 2)
        verify = 'python3 -I ' + STAGING + '/carlos_group_boot_verify.py'
        self.assertEqual(self.lines[self.lines.index(HOSTENV) - 1], verify)

    def test_hostenv_child_gets_022_and_parent_stays_077(self):
        for code in (0, 3):
            with self.subTest(exit=code):
                self.log.unlink(missing_ok=True)
                work, out = self.run_sh(HOSTENV, code)
                self.assertEqual(self.child_umask(), '0022')
                self.assertEqual(out, ['parent', '0077', str(code)])
                self.assertEqual(stat.S_IMODE((work / 'implicit').stat().st_mode), 0o755)
                self.assertEqual(stat.S_IMODE((work / 'implicit/file').stat().st_mode), 0o644)

    def test_hairpin_install_child_keeps_077(self):
        for code in (0, 3):
            with self.subTest(exit=code):
                self.log.unlink(missing_ok=True)
                work, out = self.run_sh(HAIRPIN, code)
                self.assertEqual(self.child_umask(), '0077')
                self.assertEqual(out, ['parent', '0077', str(code)])
                self.assertEqual(stat.S_IMODE((work / 'implicit').stat().st_mode), 0o700)
                self.assertEqual(stat.S_IMODE((work / 'implicit/file').stat().st_mode), 0o600)

    def test_python_identity_child_keeps_077(self):
        for code in (0, 3):
            with self.subTest(exit=code):
                self.log.unlink(missing_ok=True)
                work = self.dir / ('p%d' % code)
                work.mkdir()
                env = dict(self.env, STUB_DIR=str(work), STUB_EXIT=str(code))
                src = 'import os, subprocess\nos.umask(0o077)\nwork = %r\ntry:\n    %s\nexcept subprocess.CalledProcessError:\n    pass\nprint(oct(os.umask(0o077)))\n' % (str(self.dir) + '/', IDENTITY)
                src = src.replace("work + 'bootstrap'", repr(str(self.stub)))
                out = subprocess.run([sys.executable, '-I', '-c', src], env=env, capture_output=True, text=True, check=True)
                self.assertEqual(self.child_umask(), '0077')
                self.assertEqual(out.stdout.strip(), '0o77')
                self.assertEqual(stat.S_IMODE((work / 'implicit').stat().st_mode), 0o700)

    def test_template_writes_stay_explicit_modes(self):
        start = self.lines.index('def write(path, body, mode=0o644):')
        helper = '\n'.join(self.lines[start:start + 7])
        self.assertIn('os.fchmod(fd, mode)', helper)
        for mode in (0o600, 0o644):
            path = self.dir / ('f%o' % mode)
            code = 'import os\nos.umask(0o077)\n' + helper + '\nwrite(%r, b"x", %d)\n' % (str(path), mode)
            subprocess.run([sys.executable, '-I', '-c', code], check=True)
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), mode)
        self.assertIn("write(work + 'bootstrap.sha256', sha.encode(), 0o600)", self.lines)

    def test_dropin_directory_chmodded_after_mkdir(self):
        i = self.lines.index("os.mkdir('%s', 0o755)" % DROPIN)
        self.assertEqual(self.lines[i + 1], "os.chmod('%s', 0o755)" % DROPIN)
        root = self.dir / 'd'
        code = 'import os\nos.umask(0o077)\nos.mkdir(%r, 0o755)\n' % str(root)
        subprocess.run([sys.executable, '-I', '-c', code], check=True)
        self.assertEqual(stat.S_IMODE(root.stat().st_mode), 0o700)
        code += 'os.chmod(%r, 0o755)\n' % str(root)
        root.rmdir()
        subprocess.run([sys.executable, '-I', '-c', code], check=True)
        self.assertEqual(stat.S_IMODE(root.stat().st_mode), 0o755)


if __name__ == '__main__':
    unittest.main()
