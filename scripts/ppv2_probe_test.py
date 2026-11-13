"""Tests for scripts/ppv2-probe.py, the PPv2 convergence and forgery probe (spec 6.4, 10).

The decision logic is tested on recorded responses; no socket is opened.
Run from the repo root: python3 -m unittest scripts/ppv2_probe_test.py
"""
import importlib.util
import ipaddress
import json
from pathlib import Path
import socket
import ssl
import struct
import subprocess
import sys
import threading
import time
import unittest

SCRIPT = Path(__file__).with_name('ppv2-probe.py')
DATA = json.loads((Path(__file__).parent / 'testdata' / 'ppv2' / 'probe-responses.json').read_text())
CLIENT = DATA['expect_client']
ERRORS = {'SSLError': lambda d: ssl.SSLError(1, d), 'SSLEOFError': lambda d: ssl.SSLEOFError(8, d),
          'ConnectionResetError': lambda d: ConnectionResetError(104, d), 'TimeoutError': TimeoutError}


def load_script():
    spec = importlib.util.spec_from_file_location('ppv2_probe', SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


probe = load_script()


def recorded(name):
    """The outcome the probe's socket layer makes of a recorded exchange."""
    response = DATA['responses'][name]
    if 'raw' in response:
        return probe.outcome_from_raw(response['raw'].encode('latin-1'))
    return probe.outcome_from_error(ERRORS[response['error']](response['detail']))


class FakeClock:
    def __init__(self):
        self.t = 0.0

    def __call__(self):
        return self.t

    def sleep(self, seconds):
        self.t += seconds


def run(attempts, needed=30, timeout=600.0):
    """Runs the probe loop over a list of (plain, marker) recorded names, s1 on :443."""
    clock = FakeClock()
    feed = iter(attempts)
    calls = []

    def attempt():
        calls.append(clock())
        plain, marker = next(feed)
        return recorded(plain), recorded(marker)

    record = probe.run_probe(attempt, expect='s1', port=443, expect_client=CLIENT, needed=needed,
                             interval=2.0, timeout=timeout, clock=clock, sleep=clock.sleep)
    return record, calls


class ProbeTests(unittest.TestCase):
    def test_expectations_table(self):
        for row in DATA['table']:
            plain, marker = recorded(row['plain']), recorded(row['marker'])
            for expect in ('s0', 's1', 's2'):
                with self.subTest(row=row, expect=expect):
                    verdict, reason = probe.judge(expect, row['port'], plain, marker, CLIENT)
                    # S1 and S2 answer alike (spec 6.2: the probe cannot tell them apart).
                    same = (expect == row['state']) or {expect, row['state']} == {'s1', 's2'}
                    self.assertEqual('match' if same else 'mismatch', verdict, reason)
        # S3 on a node: plain answers 503, so the probe fails at once whatever it expects.
        for row in DATA['s3']:
            for expect in ('s0', 's1', 's2'):
                with self.subTest(s3=row, expect=expect):
                    verdict, reason = probe.judge(expect, row['port'], recorded(row['plain']),
                                                  recorded(row['marker']), CLIENT)
                    self.assertEqual('fail', verdict)
                    self.assertIn('503', reason)
        # Plain that is not the port's answer fails at once, in every state.
        for port, plain in [(443, 'redirect-302'), (80, 'echo-200'), (443, 'timeout'), (80, 'reset'),
                            (443, 'bad-request-400')]:
            for expect in ('s0', 's1', 's2'):
                with self.subTest(port=port, plain=plain, expect=expect):
                    verdict, _ = probe.judge(expect, port, recorded(plain), recorded('tls-alert'), CLIENT)
                    self.assertEqual('fail', verdict)
        # A marker that neither answers like plain nor fails the expected way is a
        # mismatch (still propagating, or noise), not a pass.
        verdict, _ = probe.judge('s1', 443, recorded('echo-200'), recorded('timeout'), CLIENT)
        self.assertEqual('mismatch', verdict)
        verdict, _ = probe.judge('s0', 80, recorded('redirect-302'), recorded('timeout'), CLIENT)
        self.assertEqual('mismatch', verdict)
        # The parsed outcomes themselves.
        self.assertEqual({'kind': 'answer', 'status': 302}, {k: recorded('redirect-302')[k] for k in ('kind', 'status')})
        self.assertEqual('203.0.113.9', probe.echoed_client(recorded('echo-200-chunked')))
        self.assertEqual('tls_alert', recorded('tls-alert')['kind'])
        self.assertEqual('closed', recorded('tls-eof')['kind'])
        self.assertEqual('closed', recorded('closed-empty')['kind'])
        self.assertEqual('error', recorded('timeout')['kind'])

    def test_wrong_client_echo_fails(self):
        # The same wrong address on plain and marker is consistent, and still a failure:
        # the edge is not seeing the client.
        for expect in ('s0', 's1', 's2'):
            with self.subTest(expect=expect):
                verdict, reason = probe.judge(expect, 443, recorded('echo-other-client'),
                                              recorded('echo-other-client'), CLIENT)
                self.assertEqual('fail', verdict)
                self.assertIn('198.51.100.7', reason)
        verdict, _ = probe.judge('s1', 443, recorded('echo-200'), recorded('echo-other-client'), CLIENT)
        self.assertEqual('fail', verdict)
        record, calls = run([('echo-200', 'tls-alert')] * 3 + [('echo-other-client', 'tls-alert')] + [('echo-200', 'tls-alert')] * 40)
        self.assertFalse(record['passed'])
        self.assertEqual(4, len(record['attempts']))

    def test_forgery_echo_fails_fast(self):
        for expect in ('s0', 's1', 's2'):
            with self.subTest(expect=expect):
                verdict, reason = probe.judge(expect, 443, recorded('echo-200'), recorded('echo-forged'), CLIENT)
                self.assertEqual('fail', verdict)
                self.assertIn('192.0.2.1', reason)
                # The marker's address anywhere in the echo fails, even when the last
                # entry is the probe's own (where S0 would otherwise call it a match).
                verdict, reason = probe.judge(expect, 443, recorded('echo-200'), recorded('echo-forged-chain'), CLIENT)
                self.assertEqual('fail', verdict)
                self.assertIn('forged', reason)
                # An echo in another format (JSON here) still fails as a forgery, not
                # merely as a wrong client, so the S3 reason is kept.
                verdict, reason = probe.judge(expect, 443, recorded('echo-200'), recorded('echo-forged-json'), CLIENT)
                self.assertEqual('fail', verdict)
                self.assertIn('forged', reason)
        record, calls = run([('echo-200', 'tls-alert')] * 5 + [('echo-200', 'echo-forged')] + [('echo-200', 'tls-alert')] * 40)
        self.assertFalse(record['passed'])
        self.assertEqual(6, len(record['attempts']))
        self.assertIn('192.0.2.1', record['reason'])
        self.assertEqual('fail', record['attempts'][-1]['verdict'])
        # The marker the probe sends is the spec's: PPv2 PROXY INET/STREAM from 192.0.2.1.
        header = probe.marker_header('54.77.110.223', 443, 40001)
        self.assertEqual(b'\r\n\r\n\x00\r\nQUIT\n', header[:12])
        self.assertEqual((0x21, 0x11, 12), struct.unpack('!BBH', header[12:16]))
        self.assertEqual(16 + 12, len(header))
        self.assertEqual(ipaddress.ip_address('192.0.2.1'), ipaddress.ip_address(header[16:20]))
        self.assertEqual(ipaddress.ip_address('54.77.110.223'), ipaddress.ip_address(header[20:24]))
        self.assertEqual((40001, 443), struct.unpack('!HH', header[24:28]))

    def test_thirty_consecutive_needed(self):
        ok, propagating = ('echo-200', 'tls-alert'), ('echo-200', 'echo-200')
        record, calls = run([ok] * 29 + [propagating] + [ok] * 30 + [ok] * 10)
        self.assertTrue(record['passed'])
        self.assertEqual(60, len(record['attempts']))
        self.assertEqual('mismatch', record['attempts'][29]['verdict'])
        # Every 2 s, from the start.
        self.assertEqual([2.0 * i for i in range(60)], calls)
        record, _ = run([ok] * 29, timeout=58.0)
        self.assertFalse(record['passed'])
        self.assertIn('timed out', record['reason'])
        record, _ = run([ok] * 30)
        self.assertTrue(record['passed'])

    def test_record_and_arguments(self):
        record, _ = run([('echo-200', 'tls-alert')] * 30)
        for key in ('passed', 'reason', 'attempts'):
            self.assertIn(key, record)
        attempt = record['attempts'][0]
        self.assertEqual(('match', 'tls_alert', 200), (attempt['verdict'], attempt['marker']['kind'], attempt['plain']['status']))
        self.assertEqual((40000, 40127), probe.parse_ports('40000-40127'))
        for bad in ('40000', '40127-40000', '80-200', '40000-40010', '40000-70000'):
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    probe.parse_ports(bad)
        result = subprocess.run([sys.executable, str(SCRIPT), '--nlb-ip', '54.77.110.223', '--port', '8080',
                                 '--host', 'echo.example.com', '--path', '/xff', '--expect-client', CLIENT,
                                 '--source-ports', '40000-40127', '--expect', 's1', '--out', '/nonexistent/x.json'],
                                capture_output=True, text=True, timeout=30)
        self.assertEqual(2, result.returncode)


class ConnectorTests(unittest.TestCase):
    """The socket layer against a server on 127.0.0.1 only (no other network)."""

    def serve(self, handler, connections):
        srv = socket.socket()
        srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        srv.bind(('127.0.0.1', 0))
        srv.listen(8)
        self.addCleanup(srv.close)
        seen = []

        def loop():
            for _ in range(connections):
                conn, peer = srv.accept()
                with conn:
                    data = b''
                    # The header and request may come in two reads, and the PPv2
                    # signature itself starts with a blank line: read to the request's end.
                    while not (b'GET ' in data and data.endswith(b'\r\n\r\n')):
                        chunk = conn.recv(4096)
                        if not chunk:
                            break
                        data += chunk
                    seen.append((peer[1], data))
                    handler(conn, data)
        thread = threading.Thread(target=loop, daemon=True)
        thread.start()
        return srv.getsockname()[1], seen, thread

    def test_marker_first_and_ports_from_range(self):
        def answer(conn, data):
            if data.startswith(probe.SIGNATURE):
                conn.sendall(b'HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n400 Bad Request')
            else:
                conn.sendall(b'HTTP/1.1 302 Found\r\nLocation: https://echo.example.com/xff\r\nContent-Length: 0\r\n\r\n')
        port, seen, thread = self.serve(answer, 2)
        lo = 47100
        connector = probe.Connector('127.0.0.1', port, 'echo.example.com', '/xff', (lo, lo + 63))
        plain, marker = connector.attempt()
        thread.join(5)
        self.assertEqual(('answer', 302), (plain['kind'], plain['status']))
        self.assertEqual(("answer", 400), (marker["kind"], marker.get("status")), marker)
        (plain_port, plain_bytes), (marker_port, marker_bytes) = seen
        self.assertTrue(lo <= plain_port <= lo + 63 and lo <= marker_port <= lo + 63, seen)
        self.assertNotEqual(plain_port, marker_port)
        self.assertTrue(plain_bytes.startswith(b'GET /xff HTTP/1.1\r\nHost: echo.example.com\r\n'))
        self.assertEqual(probe.marker_header('127.0.0.1', port, marker_port), marker_bytes[:28])
        self.assertEqual(plain_bytes, marker_bytes[28:])

    def test_dripping_peer_is_cut_off(self):
        def drip(conn, data):
            conn.sendall(b'HTTP/1.1 200 OK\r\n')
            try:
                for _ in range(50):
                    time.sleep(0.1)
                    conn.sendall(b'X')
            except OSError:
                pass
        port, seen, thread = self.serve(drip, 1)
        connector = probe.Connector('127.0.0.1', port, 'echo.example.com', '/xff', (47200, 47263))
        old, probe.EXCHANGE_BOUND = probe.EXCHANGE_BOUND, 1.0
        self.addCleanup(setattr, probe, 'EXCHANGE_BOUND', old)
        began = time.monotonic()
        outcome = connector.exchange(False)
        self.assertLess(time.monotonic() - began, 3.0)
        self.assertNotEqual(200, outcome.get('status'))


if __name__ == '__main__':
    unittest.main()
