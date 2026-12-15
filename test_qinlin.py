import sys
sys.dont_write_bytecode = True

import contextlib
import importlib.util
import io
import json
from pathlib import Path
import stat
import tempfile
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

PROJECT_DIR = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('qinlin', PROJECT_DIR / 'qinlin-open.py')
app = importlib.util.module_from_spec(spec)
spec.loader.exec_module(app)


class InteractiveTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='.qinlin-test-', dir=PROJECT_DIR)
        self.path = Path(self.temp.name) / 'session.json'
        self.calls = []
        config_patch = patch.object(app, 'DEFAULT_CONFIG', self.path)
        config_patch.start()
        self.addCleanup(config_patch.stop)

    def tearDown(self):
        self.temp.cleanup()

    def fake_request(self, client, url, body=None, content_type='', extra=None):
        self.calls.append((url, body, content_type, extra))
        path = urlsplit(url).path
        if path.endswith('getSysUserConfig'):
            return {'code': 0, 'data': {}}
        if path.endswith('sendSecurityCode'):
            return {'code': 0}
        if path.endswith('/login'):
            payload = json.loads(body)
            self.assertNotEqual(payload['mobile'], '13800138000')
            self.assertEqual(len(payload['mobile']), 32)
            return {'code': 0, 'data': {'sessionId': 'app:NEW_TEST_SESSION'}}
        if path.endswith('communityInfo'):
            return {'code': 0, 'data': '[{"communityId":10001,"communityName":"测试小区"}]'}
        if path.endswith('queryUserDoorByCacheNew'):
            self.assertIn('multipart/form-data', content_type)
            return {'code': 0, 'data': {'list': [
                {'doorControlId': 123456, 'doorControlName': '测试门'},
                {'doorControlId': 123456, 'doorControlName': '测试门'}]}}
        if path.endswith('/open'):
            self.assertEqual(body, b'')
            params = parse_qs(urlsplit(url).query)
            self.assertEqual(params['doorControlId'], ['123456'])
            self.assertEqual(params['communityId'], ['10001'])
            self.assertIn('sign', params)
            self.assertNotIn('token', params)
            return {'code': 0, 'data': {'openDoorState': 1}}
        self.fail('Unexpected endpoint: ' + path)

    def execute(self, inputs):
        def request(client, *args, **kwargs):
            return self.fake_request(client, *args, **kwargs)
        with patch.object(app.Client, 'request', request), patch('builtins.input', side_effect=inputs), \
             patch.object(app.getpass, 'getpass', return_value='123456'), contextlib.redirect_stdout(io.StringIO()):
            return app.run(self.path)

    def test_first_login_saves_session_and_opens_selected_door_once(self):
        self.assertEqual(self.execute(['13800138000', '1']), 0)
        config = json.loads(self.path.read_text())
        self.assertEqual(config['sessionId'], 'app:NEW_TEST_SESSION')
        self.assertNotIn('mobile', config)
        self.assertNotIn('smsCode', config)
        self.assertEqual(stat.S_IMODE(self.path.stat().st_mode), 0o600)
        self.assertEqual(sum(urlsplit(c[0]).path.endswith('/open') for c in self.calls), 1)
        self.assertEqual(sum(urlsplit(c[0]).path.endswith('sendSecurityCode') for c in self.calls), 1)

    def test_existing_session_skips_sms_and_login(self):
        app.save_config(self.path, {'deviceId': 'TEST', 'sessionId': 'app:EXISTING'})
        self.assertEqual(self.execute(['1']), 0)
        self.assertFalse(any('/login' in c[0] or 'sendSecurityCode' in c[0] for c in self.calls))

    def test_cancel_door_selection_does_not_open(self):
        app.save_config(self.path, {'deviceId': 'TEST', 'sessionId': 'app:EXISTING'})
        self.assertEqual(self.execute(['999', 'q']), 0)
        self.assertFalse(any(urlsplit(c[0]).path.endswith('/open') for c in self.calls))

    def test_expired_session_requires_sms_login(self):
        app.save_config(self.path, {'deviceId': 'TEST', 'sessionId': 'OLD', 'expireTime_ms': 1})
        self.assertEqual(self.execute(['13800138000', 'q']), 0)
        self.assertTrue(any('sendSecurityCode' in c[0] for c in self.calls))
        self.assertFalse(any('getSysUserConfig' in c[0] for c in self.calls))

    def test_server_expiration_is_not_confused_with_general_failure(self):
        with self.assertRaises(app.SessionExpired):
            app.require_success({'code': 1001, 'message': '登录已过期'})
        with self.assertRaises(app.ClientError) as error:
            app.require_success({'code': 403, 'message': '没有权限'})
        self.assertNotIsInstance(error.exception, app.SessionExpired)

    def test_probe_network_failure_does_not_send_sms(self):
        app.save_config(self.path, {'deviceId': 'TEST', 'sessionId': 'app:EXISTING'})
        with patch.object(app.Client, 'request', side_effect=app.ClientError('network error')), \
             patch('builtins.input') as prompt, contextlib.redirect_stdout(io.StringIO()):
            with self.assertRaises(app.ClientError):
                app.run(self.path)
            prompt.assert_not_called()
        self.assertEqual(json.loads(self.path.read_text())['sessionId'], 'app:EXISTING')

    def test_each_login_requests_sms_even_with_recent_legacy_metadata(self):
        app.save_config(self.path, {
            'deviceId': 'TEST', 'lastSmsAttempt_ms': app.time.time_ns() // 1_000_000,
            'lastSmsAccepted_ms': app.time.time_ns() // 1_000_000,
            'lastSmsPhoneHash': 'legacy',
        })
        for _ in range(2):
            config = app.load_config(self.path)
            with patch.object(app.Client, 'request', return_value={'code': 0}) as request, \
                 patch('builtins.input', return_value='13800138000'), \
                 patch.object(app.getpass, 'getpass', return_value='q'), \
                 contextlib.redirect_stdout(io.StringIO()):
                with self.assertRaises(KeyboardInterrupt):
                    app.Client(config).login()
                request.assert_called_once()
                self.assertEqual(request.call_args.args[0], app.SMS_URL)


class TransportTests(unittest.TestCase):
    def test_signing_headers_are_lowercase_on_wire(self):
        connection = app.LowercaseHTTPSConnection('example.invalid')
        connection.putrequest('POST', '/')
        connection.putheader('Appid', 'EXAMPLE')
        connection.putheader('Timestamp', '123')
        connection.putheader('Sign', 'EXAMPLE')
        data = b'\r\n'.join(connection._buffer)
        self.assertIn(b'appid: EXAMPLE', data)
        self.assertIn(b'timestamp: 123', data)
        self.assertIn(b'sign: EXAMPLE', data)
        self.assertNotIn(b'Appid:', data)

    def test_http_error_exposes_safe_business_reason(self):
        error = app.HTTPError('https://example.invalid', 403, 'Forbidden', {},
                              io.BytesIO('{"message":"验签失败，缺少必须的签名字段!"}'.encode()))
        with patch.object(app, 'build_opener') as build:
            build.return_value.open.side_effect = error
            with self.assertRaisesRegex(app.ClientError, 'HTTP 403.*缺少必须的签名字段'):
                app.Client({'deviceId': 'TEST'}).request('https://example.invalid', b'{}')

    def test_error_message_hides_credentials(self):
        self.assertNotIn('13545687521', app.safe_message('手机号13545687521'))
        self.assertNotIn('PRIVATE_TOKEN', app.safe_message('token=PRIVATE_TOKEN'))


class PathTests(unittest.TestCase):
    def test_default_session_is_next_to_script(self):
        self.assertEqual(app.DEFAULT_CONFIG, PROJECT_DIR / 'session.json')

    def test_other_directory_rejected_before_write(self):
        with patch.object(app.tempfile, 'mkstemp') as create:
            with self.assertRaises(app.ClientError):
                app.save_config(PROJECT_DIR.parent / 'session.json', {})
            create.assert_not_called()

    def test_symlink_session_is_rejected(self):
        with patch.object(Path, 'is_symlink', return_value=True):
            with self.assertRaises(app.ClientError):
                app.load_config(app.DEFAULT_CONFIG)


if __name__ == '__main__':
    unittest.main()
