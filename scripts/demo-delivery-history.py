#!/usr/bin/env python3
"""Historical local PostgreSQL + HTTP proxy demo (pre-SSRF-hardening binaries only)."""
import argparse
import contextlib
import http.server
import json
import os
import subprocess
import threading
import time
import urllib.error
import urllib.request
import urllib.parse
import uuid

KEY = 'signalbox-local-demo-key'
BASE = 'http://127.0.0.1:18080'
PROXY = 'http://127.0.0.1:18081'
DEST = 'http://192.0.2.123/signalbox-demo'
CLIENT = urllib.request.build_opener(urllib.request.ProxyHandler({}))


class Receiver(http.server.BaseHTTPRequestHandler):
    counts = {}
    lock = threading.Lock()

    def do_POST(self):
        payload = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        delivery = self.headers['X-SignalBox-Delivery-ID']
        with self.lock:
            attempt = self.counts.get(delivery, 0) + 1
            self.counts[delivery] = attempt
        retry = payload.get('type') == 'history.retry' and attempt == 1
        self.send_response(503 if retry else 200)
        if retry:
            self.send_header('Retry-After', '5')
        self.end_headers()
        self.wfile.write(b'private-receiver-marker')

    def log_message(self, *_):
        pass


def request(path, method='GET', data=None, key=KEY, expected=200):
    headers = {'Content-Type': 'application/json'}
    if key:
        headers['X-API-Key'] = key
    req = urllib.request.Request(BASE + path, method=method, headers=headers,
                                 data=json.dumps(data).encode() if data is not None else None)
    try:
        response = CLIENT.open(req, timeout=3)
    except urllib.error.HTTPError as exc:
        response = exc
    with response:
        assert response.status == expected, (path.split('/')[1], response.status, expected)
        return json.load(response)


def poll(fn, predicate, timeout=12, interval=1):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = fn()
        if predicate(value):
            return value
        time.sleep(interval)
    raise AssertionError('condition not met before timeout')


@contextlib.contextmanager
def app(binary):
    env = dict(os.environ, HTTP_ADDR='127.0.0.1:18080', ADMIN_API_KEY=KEY,
               DATABASE_URL=os.environ['SIGNALBOX_TEST_DATABASE_URL'], AUTO_MIGRATE='true',
               DELIVERY_WORKER_ENABLED='true', DELIVERY_WORKER_INTERVAL='250ms',
               TELEGRAM_BOT_TOKEN='', TELEGRAM_DEFAULT_CHAT_ID='', DELIVERY_MAX_ATTEMPTS='3',
               HTTP_PROXY=PROXY, http_proxy=PROXY, NO_PROXY='127.0.0.1,localhost',
               no_proxy='127.0.0.1,localhost')
    proc = subprocess.Popen([os.path.abspath(binary)], env=env, stdout=subprocess.DEVNULL,
                            stderr=subprocess.DEVNULL)
    try:
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            if proc.poll() is not None:
                raise RuntimeError(f'API exited: {proc.returncode}')
            try:
                request('/readyz')
                break
            except (OSError, AssertionError):
                time.sleep(.25)
        else:
            raise RuntimeError('API readiness timeout')
        yield
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def send(token, payload):
    return request('/v1/hooks/' + token, 'POST', payload, key=None, expected=202)


def history(event):
    return request('/v1/events/' + event['id'] + '/delivery-history')


def demo(base_bin, new_bin):
    with app(base_bin):
        source = request('/v1/sources', 'POST', {'name': 'history-demo-' + uuid.uuid4().hex,
                                                'forward_url': DEST}, expected=201)
        token = source['token']
        empty_source = request('/v1/sources', 'POST', {'name': 'history-empty-' + uuid.uuid4().hex}, expected=201)
        empty = send(empty_source['token'], {'type': 'history.empty', 'id': uuid.uuid4().hex})
        old = send(token, {'type': 'history.legacy', 'id': uuid.uuid4().hex})
        poll(lambda: request('/v1/deliveries?event_id=' + old['id']),
             lambda d: any(j['status'] == 'sent' for j in d['items']))
    with app(new_bin):
        no_history = history(empty)
        assert no_history['items'] == [] and no_history['attempt_count'] == 0 and no_history['delivery_count'] == 0
        legacy = history(old)
        assert legacy['attempt_count'] == 1
        old_rows = [x for x in legacy['items'] if x['kind'] == 'legacy_sent']
        assert len(old_rows) == 1 and not any(k in old_rows[0] for k in ('attempt', 'http_status', 'delivery_id'))
        payload = {'type': 'history.retry', 'id': uuid.uuid4().hex}
        event = send(token, payload)
        first = poll(lambda: history(event), lambda d: any(x['kind'] == 'retry_scheduled' for x in d['items']))
        failed = next(x for x in first['items'] if x['kind'] == 'retry_scheduled')
        assert failed['attempt'] == 1 and failed['http_status'] == 503 and failed['next_retry_at']
        duplicate = send(token, payload)
        dup = history(duplicate)
        assert dup['is_duplicate'] and dup['delivery_count'] == 0 and dup['attempt_count'] == 0
        final = poll(lambda: history(event), lambda d: any(x['kind'] == 'sent' for x in d['items']))
        attempts = [x for x in reversed(final['items']) if 'attempt' in x]
        assert [(x['attempt'], x['http_status'], x['kind']) for x in attempts] == [(1, 503, 'retry_scheduled'), (2, 200, 'sent')]
        assert len({x['delivery_id'] for x in attempts}) == 1
        assert 'next_retry_at' not in attempts[1]
        assert final['delivery_count'] == 1 and final['attempt_count'] == 2
        assert 'private-receiver-marker' not in json.dumps(final)
        assert history(event) == final
        request('/v1/events/' + event['id'] + '/delivery-history', key=None, expected=401)
        print('PASS: migration, legacy record, 503 -> 200, duplicate, repeated read, no key')
        print('Event ID:', event['id'])
    with app(new_bin):
        assert history(event) == final
        print('PASS: history persisted across API restart')
        request('/v1/events/' + event['id'] + '/replay', 'POST', expected=202)
        replay = history(event)
        assert replay['delivery_count'] == 2
        assert any(x['kind'] == 'replay_requested' for x in replay['items'])
        assert len({x['delivery_id'] for x in replay['items'] if x['kind'] == 'queued'}) == 2
        print('PASS: replay has a separate delivery')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--receiver', action='store_true')
    parser.add_argument('--legacy-proxy', action='store_true', help='explicitly acknowledge that both binaries predate hardened forwarding')
    parser.add_argument('--base-bin')
    parser.add_argument('--new-bin')
    args = parser.parse_args()
    if not args.receiver and not args.legacy_proxy:
        parser.error('proxy demo is legacy-only; pass --legacy-proxy for historical binaries, not hardened builds')
    with http.server.ThreadingHTTPServer(('127.0.0.1', 18081), Receiver) as server:
        if args.receiver:
            server.serve_forever()
        else:
            if not args.base_bin or not args.new_bin or not os.environ.get('SIGNALBOX_TEST_DATABASE_URL'):
                parser.error('set a disposable SIGNALBOX_TEST_DATABASE_URL and both binaries')
            database = urllib.parse.urlsplit(os.environ['SIGNALBOX_TEST_DATABASE_URL'])
            if database.hostname not in ('127.0.0.1', 'localhost', '::1') or database.path != '/signalbox_history_demo':
                parser.error('use a disposable local database named signalbox_history_demo')
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                demo(args.base_bin, args.new_bin)
            finally:
                server.shutdown()
                thread.join()


if __name__ == '__main__':
    main()
