#!/usr/bin/env python3
"""The PPv2 convergence and forgery probe (edge PPv2 spec 6.4, 10).

Run on the probe host in the NLB's region, one process per NLB address and
port, each with its own source port range so the probe never sends one source
port to both addresses. Every 2 s it opens two fresh connections:

  plain   a request to the echo app, which answers with the X-Forwarded-For it
          received (its body's first line). :443 must answer 200 with the
          last entry equal to --expect-client; :80 must answer 302 (today's
          redirect to HTTPS), which is not followed.
  marker  a PPv2 header claiming source 192.0.2.1 (TEST-NET-1), then the same
          request. In S0 the edge ignores a client's header, so the marker
          answers like plain. In S1 and S2 the NLB's header comes first and
          the marker is payload, so it fails: a 400, a TLS alert or a close.

It passes after 30 consecutive attempts that match --expect. It fails at once
when plain answers anything else, or when any echo carries 192.0.2.1: a
forged marker believed is S3 (spec 6.2). The record (--out) carries nlb_ip,
port, started_at, passed and every attempt; `ppv2-step.py converge` reads it.

Exit codes: 0 passed, 1 failed or timed out, 2 invalid arguments.
"""
import argparse
from datetime import datetime, timezone
import errno
import ipaddress
import json
import os
from pathlib import Path
import re
import socket
import ssl
import struct
import sys
import time

SIGNATURE = b'\r\n\r\n\x00\r\nQUIT\n'
MARKER_SOURCE = '192.0.2.1'
MARKER_NET = ipaddress.ip_network('192.0.2.0/24')
MARKER_TEXT = re.compile(r'(?<![\d.])192\.0\.2\.\d{1,3}(?!\d)')
EXCHANGE_BOUND = 10.0  # one connection, connect to close, however the peer drips bytes
NEEDED = 30
INTERVAL = 2.0
CONNECT_TIMEOUT = 5.0
READ_LIMIT = 64 * 1024
MIN_PORTS = 64  # 2 connections every 2 s; a port comes back after TIME_WAIT (60 s)
STATUS_RE = re.compile(rb'^HTTP/\d(?:\.\d)? (\d{3})')


def now_iso():
    return datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')


def marker_header(dst_ip, dst_port, src_port):
    """PPv2, command PROXY, INET/STREAM, from 192.0.2.1:src_port to dst_ip:dst_port."""
    return (SIGNATURE + bytes([0x21, 0x11]) + struct.pack('!H', 12) + socket.inet_aton(MARKER_SOURCE)
            + socket.inet_aton(dst_ip) + struct.pack('!HH', src_port, dst_port))


def request_bytes(host, path):
    return (f'GET {path} HTTP/1.1\r\nHost: {host}\r\nUser-Agent: carlos-ppv2-probe\r\n'
            f'Accept: */*\r\nConnection: close\r\n\r\n').encode('ascii')


def dechunk(body):
    out = b''
    while body:
        size_line, sep, rest = body.partition(b'\r\n')
        if not sep:
            break
        try:
            size = int(size_line.split(b';')[0].strip(), 16)
        except ValueError:
            break
        if size == 0:
            break
        out += rest[:size]
        body = rest[size + 2:]
    return out


def outcome_from_raw(raw):
    """What came back on a connection that closed (or stopped) after raw."""
    if not raw:
        return {'kind': 'closed', 'detail': 'closed with no answer'}
    head, sep, body = raw.partition(b'\r\n\r\n')
    match = STATUS_RE.match(head)
    if not match or not sep:  # no status line, or headers cut short: not an answer
        return {'kind': 'garbled', 'detail': repr(raw[:80])}
    headers = {}
    for line in head.split(b'\r\n')[1:]:
        name, _, value = line.partition(b':')
        headers[name.strip().lower().decode('latin-1')] = value.strip().decode('latin-1')
    if 'chunked' in headers.get('transfer-encoding', '').lower():
        body = dechunk(body)
    elif headers.get('content-length', '').isdigit():
        body = body[:int(headers['content-length'])]
    out = {'kind': 'answer', 'status': int(match.group(1)), 'body': body[:512].decode('latin-1')}
    if 'location' in headers:
        out['location'] = headers['location']
    return out


def outcome_from_error(exc):
    """What an exception before any answer means."""
    detail = f'{type(exc).__name__}: {exc}'
    if isinstance(exc, ssl.SSLCertVerificationError):
        return {'kind': 'error', 'detail': detail}
    if isinstance(exc, ssl.SSLEOFError):
        return {'kind': 'closed', 'detail': detail}
    if isinstance(exc, ssl.SSLError):
        return {'kind': 'tls_alert', 'detail': detail}
    if isinstance(exc, (ConnectionResetError, BrokenPipeError, ConnectionAbortedError)):
        return {'kind': 'closed', 'detail': detail}
    return {'kind': 'error', 'detail': detail}


def xff_entries(outcome):
    if outcome.get('kind') != 'answer':
        return []
    lines = outcome.get('body', '').strip().splitlines()
    return [e.strip() for e in lines[0].split(',')] if lines else []


def echoed_client(outcome):
    """The last X-Forwarded-For entry the echo app saw, or None."""
    entries = xff_entries(outcome)
    return entries[-1] if entries else None


def forged(outcome):
    """The marker's network anywhere in an echo: as an entry, or anywhere in the
    body, so an echo in another format still fails fast with the S3 reason."""
    for entry in xff_entries(outcome):
        try:
            if ipaddress.ip_address(entry) in MARKER_NET:
                return True
        except ValueError:
            continue
    return outcome.get('kind') == 'answer' and bool(MARKER_TEXT.search(outcome.get('body', '')))


def describe(outcome):
    if outcome.get('kind') == 'answer':
        return f"answered {outcome['status']}"
    return f"no answer ({outcome.get('kind')}: {outcome.get('detail')})"


def plain_refusal(port, outcome, expect_client):
    """Why outcome is not the port's plain answer, or None."""
    want = 200 if int(port) == 443 else 302
    if outcome.get('kind') != 'answer' or outcome['status'] != want:
        return f'{describe(outcome)}, expected {want}'
    if want == 200 and echoed_client(outcome) != expect_client:
        return f'answered 200 with client {echoed_client(outcome)}, not {expect_client}'
    return None


def judge(expect, port, plain, marker, expect_client):
    """('match' | 'mismatch' | 'fail', reason) for one attempt.

    fail ends the run at once; mismatch resets the run of matches."""
    for label, outcome in (('plain', plain), ('marker', marker)):
        if forged(outcome):
            return 'fail', f'the {label} echo carries {MARKER_SOURCE}: the edge believed a forged header (S3)'
    reason = plain_refusal(port, plain, expect_client)
    if reason:
        return 'fail', f'plain {reason}'
    if marker.get('kind') == 'answer' and marker['status'] == 200 and echoed_client(marker) != expect_client:
        return 'fail', f'marker answered 200 with client {echoed_client(marker)}, not {expect_client}'
    if expect == 's0':
        reason = plain_refusal(port, marker, expect_client)
        if reason:
            return 'mismatch', f'marker {reason}; S0 answers it like plain'
        return 'match', 'marker answered like plain'
    failed = (marker.get('kind') == 'answer' and marker['status'] == 400) or marker.get('kind') in ('tls_alert', 'closed')
    if failed:
        return 'match', f'marker failed: {describe(marker)}'
    return 'mismatch', f'marker {describe(marker)}; {expect.upper()} fails it (400, TLS alert or close)'


def run_probe(attempt, expect, port, expect_client, needed=NEEDED, interval=INTERVAL, timeout=1800.0,
              clock=time.monotonic, sleep=time.sleep, now=now_iso):
    """Runs attempts every interval until `needed` consecutive matches, a fail or the timeout."""
    record = {'started_at': now(), 'passed': False, 'reason': None, 'attempts': []}
    start, streak, n = clock(), 0, 0
    try:
        while True:
            if clock() - start >= timeout:
                record['reason'] = f'timed out after {timeout:g} s with {streak} of {needed} consecutive matches'
                break
            at = now()
            plain, marker = attempt()
            verdict, reason = judge(expect, port, plain, marker, expect_client)
            record['attempts'].append({'at': at, 'plain': plain, 'marker': marker, 'verdict': verdict, 'reason': reason})
            if verdict == 'fail':
                record['reason'] = reason
                break
            streak = streak + 1 if verdict == 'match' else 0
            if streak >= needed:
                record['passed'], record['reason'] = True, f'{needed} consecutive attempts matched {expect}'
                break
            n += 1
            wait = start + interval * n - clock()
            if wait > 0:
                sleep(wait)
    except KeyboardInterrupt:
        record['reason'] = 'interrupted'
    record['finished_at'] = now()
    return record


def parse_ports(text):
    match = re.fullmatch(r'(\d+)-(\d+)', text or '')
    if not match:
        raise ValueError(f'source ports must be <lo>-<hi>, not {text!r}')
    lo, hi = int(match.group(1)), int(match.group(2))
    if not 1024 <= lo <= hi <= 65535:
        raise ValueError(f'source ports must lie within 1024-65535, low first: {text}')
    if hi - lo + 1 < MIN_PORTS:
        raise ValueError(f'source ports need at least {MIN_PORTS} ports so none is reused inside TIME_WAIT: {text}')
    return lo, hi


class Connector:
    """Fresh connections to one NLB address, each from the next port of the range."""

    def __init__(self, nlb_ip, port, host, path, ports):
        self.nlb_ip, self.port, self.host = nlb_ip, port, host
        self.request = request_bytes(host, path)
        self.lo, self.hi = ports
        self.next = self.lo
        self.tls = ssl.create_default_context()
        self.tls.set_alpn_protocols(['http/1.1'])

    def bound(self):
        for _ in range(self.hi - self.lo + 1):
            source, self.next = self.next, self.lo if self.next >= self.hi else self.next + 1
            sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            try:
                sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                sock.bind(('', source))
                return sock, source
            except OSError as err:
                sock.close()
                if err.errno != errno.EADDRINUSE:
                    raise
        raise OSError(errno.EADDRINUSE, f'no free source port in {self.lo}-{self.hi}')

    def exchange(self, marker):
        sock = None
        deadline = time.monotonic() + EXCHANGE_BOUND
        try:
            sock, source = self.bound()
            sock.settimeout(CONNECT_TIMEOUT)
            sock.connect((self.nlb_ip, self.port))
            if marker:
                sock.sendall(marker_header(self.nlb_ip, self.port, source))
            if self.port == 443:
                sock = self.tls.wrap_socket(sock, server_hostname=self.host)
            sock.sendall(self.request)
            raw = b''
            while len(raw) < READ_LIMIT:
                left = deadline - time.monotonic()
                if left <= 0:
                    if raw:
                        break
                    raise TimeoutError(f'no answer within {EXCHANGE_BOUND:g} s')
                sock.settimeout(min(CONNECT_TIMEOUT, left))
                try:
                    chunk = sock.recv(READ_LIMIT - len(raw))
                except (socket.timeout, TimeoutError):
                    if raw:
                        break
                    raise
                if not chunk:
                    break
                raw += chunk
            return outcome_from_raw(raw)
        except Exception as exc:  # every failure is an outcome the judge reads
            return outcome_from_error(exc)
        finally:
            if sock is not None:
                sock.close()

    def attempt(self):
        return self.exchange(False), self.exchange(True)


def write_record(path, doc):
    tmp = path.with_name(path.name + '.tmp')
    tmp.write_text(json.dumps(doc, indent=2) + '\n')
    os.replace(tmp, path)


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument('--nlb-ip', required=True, help='one public address of the NLB')
    p.add_argument('--port', required=True, type=int, choices=[80, 443])
    p.add_argument('--host', required=True, help='the echo app host')
    p.add_argument('--path', required=True, help='the echo app path')
    p.add_argument('--expect-client', required=True, help='this probe host\'s public address')
    p.add_argument('--source-ports', required=True, help='<lo>-<hi>, this process\'s own range')
    p.add_argument('--expect', required=True, choices=['s0', 's1', 's2'])
    p.add_argument('--out', required=True, help='the record to write')
    p.add_argument('--timeout', type=float, default=1800.0, help='seconds before giving up (default 1800)')
    args = p.parse_args(argv)
    try:
        ports = parse_ports(args.source_ports)
        for flag, value in (('--nlb-ip', args.nlb_ip), ('--expect-client', args.expect_client)):
            if ipaddress.ip_address(value).version != 4:
                raise ValueError(f'{flag} must be an IPv4 address')
    except ValueError as err:
        p.error(str(err))
    if not args.path.startswith('/') or any(c.isspace() for c in args.host + args.path):
        p.error('--path must start with / and neither --host nor --path may hold spaces')
    out = Path(args.out)
    if not out.parent.is_dir():
        p.error(f'the directory of --out does not exist: {out.parent}')
    connector = Connector(args.nlb_ip, args.port, args.host, args.path, ports)
    record = run_probe(connector.attempt, args.expect, args.port, args.expect_client, timeout=args.timeout)
    record = dict({'nlb_ip': args.nlb_ip, 'port': args.port, 'host': args.host, 'path': args.path,
                   'expect': args.expect, 'expect_client': args.expect_client,
                   'source_ports': args.source_ports, 'needed': NEEDED, 'interval_s': INTERVAL}, **record)
    write_record(out, record)
    print(f"{'passed' if record['passed'] else 'FAILED'}: {args.nlb_ip}:{args.port} {record['reason']}; "
          f"{len(record['attempts'])} attempts, record {out}")
    return 0 if record['passed'] else 1


if __name__ == '__main__':
    sys.exit(main())
