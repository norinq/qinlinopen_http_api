#!/usr/bin/env python3
"""亲邻开门交互客户端；参考公开 5.2.6 协议，当前服务端兼容性待验证。"""
import argparse
import sys

# Also suppress bytecode caches for imported modules when run as a script.
sys.dont_write_bytecode = True

import getpass
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tempfile
import time
import uuid
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, build_opener, HTTPRedirectHandler, HTTPSHandler

BASE = 'https://mobileapi3.qinlinkeji.com/api'
SMS_URL = 'https://gateway2.qinlinkeji.com/member/sms/sendSecurityCode'
PROBE_URL = 'https://qapp2.qinlinkeji.com/app/v1/userConfig/getSysUserConfig'
AES_KEY = 'FBC213C4C7BEEBD2AA4EDBF0F681C41B'
SMS_APP_ID = 'gbDjIZQSOpCMX49P'
SMS_APP_SECRET = 'OKFoQ9MmNXQtcyXROo4PnaFkfDPTHuDg'
SCRIPT_DIR = Path(__file__).resolve().parent
DEFAULT_CONFIG = SCRIPT_DIR / 'session.json'


class ClientError(Exception):
    pass


class SessionExpired(ClientError):
    pass


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class LowercaseHTTPSConnection(http.client.HTTPSConnection):
    def putheader(self, header, *values):
        # The gateway rejects urllib's title-cased signing headers. Preserve
        # Dart-compatible lowercase names on the wire, including through proxies.
        return super().putheader(header.lower(), *values)


class LowercaseHTTPSHandler(HTTPSHandler):
    def https_open(self, request):
        return self.do_open(LowercaseHTTPSConnection, request, context=self._context)


def safe_message(value):
    text = str(value or '')
    text = re.sub(r'https?://\S+|app:[^\s\"\',}]+', '[已隐藏]', text)
    text = re.sub(r'(?i)(sessionid|token|sign|smscode)\s*[:=]\s*\S+', r'\1=[已隐藏]', text)
    text = re.sub(r'\d{7,}', '[数字已隐藏]', text)
    return ''.join(char for char in text if char.isprintable())[:240]


def normalize(value):
    if isinstance(value, str) and value.lstrip().startswith(('{', '[')):
        try:
            return json.loads(value)
        except ValueError:
            pass
    return value


def walk(value):
    value = normalize(value)
    if isinstance(value, dict):
        yield value
        for item in value.values():
            yield from walk(item)
    elif isinstance(value, list):
        for item in value:
            yield from walk(item)


def field(value, *keys):
    for item in walk(value):
        for key in keys:
            result = item.get(key)
            if result is not None and not isinstance(result, (list, dict)) and str(result).strip():
                return str(result)
    return None


def md5(text):
    return hashlib.md5(text.encode('utf-8')).hexdigest().upper()


def query(values):
    # Match public Kotlin implementation: sorted keys, quote_plus, ':' preserved.
    return urlencode(sorted(values.items()), safe=':')


def require_success(result):
    code = result.get('code')
    if result.get('success') is True or (type(code) is int and code == 0) or (
            isinstance(code, int) and not isinstance(code, bool) and 200 <= code < 300):
        return normalize(result.get('data'))
    message = str(result.get('message') or result.get('msg') or '')
    if code == 401 or re.search(
            r'未登录|未登陆|重新登[录陆]|登录.{0,8}(过期|失效|超时)|会话.{0,8}(过期|失效)|not logged|session.{0,12}(expired|invalid)',
            message, re.I):
        raise SessionExpired('登录会话已失效。')
    safe_code = str(code) if isinstance(code, (int, float)) else '未知'
    detail = safe_message(message)
    raise ClientError(f'服务端拒绝请求（code={safe_code}）：{detail or "未提供错误说明"}')


def check_config_path(path):
    path = Path(path)
    if path.is_symlink() or path.resolve() != DEFAULT_CONFIG:
        raise ClientError('会话文件必须是脚本同目录的 session.json，且不能使用符号链接。')
    return path


def load_config(path):
    path = check_config_path(path)
    if not path.exists():
        return {'deviceId': uuid.uuid4().hex}
    try:
        data = json.loads(path.read_text())
    except (OSError, ValueError):
        raise ClientError(f'无法读取会话文件：{path}。请检查或移走损坏文件后重试。')
    if not isinstance(data, dict):
        raise ClientError('会话文件必须是 JSON 对象。')
    data.setdefault('deviceId', uuid.uuid4().hex)
    if not isinstance(data['deviceId'], str):
        raise ClientError('会话文件中的 deviceId 格式错误。')
    return data


def save_config(path, config):
    path = check_config_path(path)
    fd, temporary = tempfile.mkstemp(prefix='.session-', dir=path.parent)
    try:
        with os.fdopen(fd, 'w') as stream:
            os.fchmod(stream.fileno(), 0o600)
            json.dump(config, stream, ensure_ascii=False, indent=2)
            stream.write('\n')
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


class Client:
    def __init__(self, config):
        self.config = config

    def request(self, url, body=None, content_type='application/json; charset=utf-8', extra=None):
        headers = {
            'Content-Type': content_type, 'openid': self.config['deviceId'],
            'User-Agent': 'Dart/3.8 (dart:io)',
            'qversioncode': os.environ.get('QINLIN_VERSION_CODE', '3146'),
            'qchannel': os.environ.get('QINLIN_CHANNEL', 'google'),
            'qplatform': '0', 'qvendor': os.environ.get('QINLIN_VENDOR', 'linux'),
        }
        headers.update(extra or {})
        request = Request(url, data=body, headers=headers, method='GET' if body is None else 'POST')
        try:
            with build_opener(NoRedirect(), LowercaseHTTPSHandler()).open(request, timeout=15) as response:
                result = json.loads(response.read(1024 * 1024).decode('utf-8'))
        except HTTPError as exc:
            if exc.code == 401:
                raise SessionExpired('服务端返回 HTTP 401，会话不可用。') from None
            try:
                error = json.loads(exc.read(8192).decode('utf-8'))
                message = safe_message(error.get('message') or error.get('msg')) if isinstance(error, dict) else ''
            except (ValueError, OSError):
                message = ''
            raise ClientError(f'HTTP {exc.code}：{message or "请求被拒绝"}；未自动重试。') from None
        except (URLError, OSError, TimeoutError, ValueError) as exc:
            raise ClientError(f'网络请求或响应处理失败（{type(exc).__name__}）。'
                              '未自动重试；若刚发送开门指令，请先确认门是否已开。') from None
        if not isinstance(result, dict):
            raise ClientError('服务端返回的 JSON 不是对象。')
        return result

    def signed_fields(self, values, session):
        values = dict(values)
        values.update(timestamp=time.time_ns() // 1_000_000,
                      nonce=f'{secrets.randbelow(100000):05d}',
                      version=os.environ.get('QINLIN_VERSION', '5.2.6'))
        sign = md5(query(dict(values, token=session)) + '&key=qiAnlPinP')
        return dict(values, sign=sign)

    def post(self, endpoint, values, session, multipart=False):
        values = self.signed_fields(values, session)
        url = BASE + '/' + endpoint + '?' + query({'sessionId': session})
        if multipart:
            boundary = 'qinlin-' + secrets.token_hex(12)
            body = ''.join(f'--{boundary}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'
                           for k, v in values.items()) + f'--{boundary}--\r\n'
            return self.request(url, body.encode(), 'multipart/form-data; boundary=' + boundary)
        return self.request(url, json.dumps(values).encode())

    def check_session(self):
        session = self.config.get('sessionId')
        if not session:
            return False
        if not isinstance(session, str):
            raise ClientError('会话文件中的 sessionId 格式错误。')
        expiry = self.config.get('expireTime_ms')
        if isinstance(expiry, (int, float)) and expiry <= time.time_ns() // 1_000_000:
            return False
        try:
            require_success(self.request(PROBE_URL + '?' + query({'sessionId': session})))
        except SessionExpired:
            return False
        return True

    def login(self):
        if not shutil.which('openssl'):
            raise ClientError('短信登录需要 openssl，请先安装：sudo apt install openssl')
        phone = input('请输入本人手机号（输入 q 退出）：').strip()
        if phone.lower() == 'q':
            raise KeyboardInterrupt
        if not re.fullmatch(r'1\d{10}', phone):
            raise ClientError('请输入 11 位中国大陆手机号。')
        # Verify local encryption BEFORE sending SMS. Phone is stdin, not argv.
        encrypted = subprocess.run(
            ['openssl', 'enc', '-aes-128-ecb', '-K', AES_KEY, '-nosalt'],
            input=phone.encode(), stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        if encrypted.returncode:
            raise ClientError('手机号加密失败，未发送验证码。')
        timestamp = str(time.time_ns() // 1_000_000)
        nonce = f'{secrets.randbelow(10000):04d}'
        sign = md5(f'appid={SMS_APP_ID}&mobile={phone}&nonce={nonce}'
                   f'&timestamp={timestamp}&version=v2&appsecret={SMS_APP_SECRET}')
        require_success(self.request(SMS_URL, json.dumps({'mobile': phone}).encode(), extra={
            'appid': SMS_APP_ID, 'version': 'v2', 'timestamp': timestamp, 'nonce': nonce, 'sign': sign}))
        print('验证码请求已提交，请查看手机短信。')
        for attempt in range(3):
            code = getpass.getpass('请输入短信验证码（不回显，输入 q 退出）：').strip()
            if code.lower() == 'q':
                raise KeyboardInterrupt
            if not re.fullmatch(r'\d{4,8}', code):
                print('验证码应为 4～8 位数字。')
                continue
            data = require_success(self.post('app/v1/login', {
                'mobile': encrypted.stdout.hex().upper(), 'smsCode': code, 'appChannel': 1}, ''))
            session = field(data, 'sessionId', 'sessionID', 'token')
            if not session:
                raise ClientError('登录响应中没有 sessionId，未保存会话。')
            self.config['sessionId'] = session
            self.config.pop('expireTime_ms', None)
            return
        raise ClientError('验证码输入格式错误次数过多，请重新运行。')

    def doors(self):
        session = self.config['sessionId']
        data = require_success(self.post('app/user/v2/communityInfo', {'method': 'communityInfo'}, session))
        communities = {}
        for item in walk(data):
            if item.get('communityId') is not None:
                communities.setdefault(str(item['communityId']), item.get('communityName') or item.get('name') or '')
        doors = {}
        for community_id, community_name in communities.items():
            data = require_success(self.post('app/user/v2/queryUserDoorByCacheNew', {
                'communityId': int(community_id) if community_id.isdecimal() else community_id}, session, multipart=True))
            for item in walk(data):
                if item.get('doorControlId') is None:
                    continue
                door_id = str(item['doorControlId'])
                actual_community = str(item.get('communityId') or community_id)
                doors[(actual_community, door_id)] = {
                    'communityId': actual_community, 'doorControlId': door_id,
                    'communityName': str(item.get('communityName') or community_name),
                    'doorName': str(item.get('doorControlName') or item.get('doorName') or item.get('name') or f'门禁 {door_id}'),
                }
        return sorted(doors.values(), key=lambda door: (door['communityName'], door['doorName']))

    def open_door(self, door):
        session = self.config['sessionId']
        values = self.signed_fields({
            'appChannel': 1, 'communityId': door['communityId'],
            'doorControlId': door['doorControlId']}, session)
        result = self.request(BASE + '/open/doorcontrol/v2/open?' + query(dict(values, sessionId=session)), b'')
        data = require_success(result)
        if isinstance(data, dict) and data.get('openDoorState') == 1:
            print('服务端报告开门成功，请确认实际门状态。')
            return 0
        print('服务端接受了请求，但未返回明确的开门成功状态；请先核实，勿立即重复发送。')
        return 1


def run(path):
    config = load_config(path)
    client = Client(config)
    print('正在检查本地会话……')
    if not client.check_session():
        print('没有有效会话，需要短信验证码登录。')
        config.pop('sessionId', None)
        config.pop('expireTime_ms', None)
        save_config(path, config)
        client.login()
        save_config(path, config)
        print('登录成功，会话已保存在本机。')
    else:
        print('会话有效。')
    print('正在获取账号已有门禁……')
    try:
        doors = client.doors()
    except SessionExpired:
        print('门禁接口报告会话失效，需要重新登录。')
        config.pop('sessionId', None)
        save_config(path, config)
        client.login()
        save_config(path, config)
        doors = client.doors()
    if not doors:
        print('未查到账号已有门禁。请先在官方 App 完成小区绑定和物业授权；也可能是响应格式已变化。')
        return 1
    for index, door in enumerate(doors, 1):
        print(f"{index}. {door['communityName']} / {door['doorName']}")
    while True:
        choice = input('输入要开的门序号，输入 q 退出：').strip()
        if choice.lower() == 'q':
            print('已退出，未发送开门请求。')
            return 0
        if choice.isdecimal() and 1 <= int(choice) <= len(doors):
            door = doors[int(choice) - 1]
            break
        print('请输入列表中的有效序号。')
    print(f"正在请求开启：{door['communityName']} / {door['doorName']}")
    return client.open_door(door)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.parse_args()
    path = DEFAULT_CONFIG
    try:
        return run(path)
    except (KeyboardInterrupt, EOFError):
        print('\n已取消。若取消发生在开门请求发送后，请确认实际门状态。')
        return 130
    except SessionExpired:
        print('会话失效，请重新运行并登录；未自动重发开门请求。', file=sys.stderr)
        try:
            config = load_config(path)
            config.pop('sessionId', None)
            save_config(path, config)
        except (ClientError, OSError):
            pass
        return 1
    except ClientError as exc:
        print(str(exc), file=sys.stderr)
        return 1
    except OSError:
        print('本地文件或进程操作失败，请检查会话文件权限和 OpenSSL。', file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
