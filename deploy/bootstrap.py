#!/usr/bin/env python3
"""Initialize this installation without writing credentials to CI output."""
import http.cookiejar
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import urllib.request

from group_scheduler import core_request, prepare_scheduler, configure_scheduler, check_scheduler, probe_scheduler

ROOT = Path('/opt/ai-gateway')
SECRET = ROOT / 'secrets' / 'bootstrap.json'
BASE = 'http://127.0.0.1:18317/api'


def request(opener, method, path, payload=None):
    data = None if payload is None else json.dumps(payload).encode()
    req = urllib.request.Request(BASE + path, data=data, method=method,
                                 headers={'Content-Type': 'application/json'})
    with opener.open(req, timeout=30) as response:
        return json.load(response)


def ensure_login_vault_key(secret_path, value, env_path):
    if not value.get('login_vault_key'):
        value['login_vault_key'] = secrets.token_urlsafe(36)
        temporary = secret_path.with_suffix('.tmp')
        with temporary.open('w') as handle:
            json.dump(value, handle, indent=2)
        os.chmod(str(temporary), 0o600)
        os.replace(str(temporary), str(secret_path))
    if env_path.exists():
        lines = env_path.read_text().splitlines()
        if not any(line.startswith('CPA_HELPER_LOGIN_VAULT_KEY=') for line in lines):
            lines.append('CPA_HELPER_LOGIN_VAULT_KEY=' + value['login_vault_key'])
            temporary_env = env_path.with_suffix('.tmp')
            with temporary_env.open('w') as handle:
                handle.write('\n'.join(lines) + '\n')
            os.chmod(str(temporary_env), 0o600)
            os.replace(str(temporary_env), str(env_path))


ALERT_ENV_KEYS = (
    'CPA_HELPER_ALERT_BUSINESS_ENABLED', 'CPA_HELPER_ALERT_SMTP_ADDR',
    'CPA_HELPER_ALERT_SMTP_USER', 'CPA_HELPER_ALERT_SMTP_PASSWORD',
    'CPA_HELPER_ALERT_FROM', 'CPA_HELPER_ALERT_TO',
)


def ensure_alert_config(secret_path, env_path):
    """Copy only a narrowly scoped root-owned alert configuration each release."""
    if not secret_path.exists():
        return
    if secret_path.is_symlink() or not secret_path.is_file():
        raise ValueError('Invalid private alert configuration file')
    if os.name == 'posix' and (secret_path.stat().st_mode & 0o077 or secret_path.stat().st_uid != 0):
        raise ValueError('Private alert configuration must be root-only')
    value = json.loads(secret_path.read_text())
    if not isinstance(value, dict) or any(k not in ALERT_ENV_KEYS for k in value):
        raise ValueError('Invalid private alert configuration keys')
    # Restrict interpolation and injection. Supports Cloudflare API tokens and addresses.
    if any(not isinstance(v, str) or not v or not all(ord(c) < 128 and (c.isalnum() or c in '@.:_+-') for c in v) for v in value.values()):
        raise ValueError('Invalid private alert configuration values')
    enabled = value.get('CPA_HELPER_ALERT_BUSINESS_ENABLED', 'false')
    if enabled not in ('true', 'false'):
        raise ValueError('Invalid business alert switch')
    smtp = set(ALERT_ENV_KEYS[1:])
    if smtp.intersection(value) and not smtp.issubset(value):
        raise ValueError('Incomplete private SMTP configuration')
    lines = env_path.read_text().splitlines()
    lines = [line for line in lines if line.partition('=')[0] not in ALERT_ENV_KEYS]
    lines.extend(k + '=' + value[k] for k in ALERT_ENV_KEYS if k in value)
    temporary_env = env_path.with_suffix('.alerts.tmp')
    with temporary_env.open('w') as handle:
        os.chmod(str(temporary_env), 0o600)
        handle.write('\n'.join(lines) + '\n')
    os.replace(str(temporary_env), str(env_path))


def prepare():
    os.umask(0o077)
    for name in ('core', 'auths', 'logs', 'helper', 'secrets'):
        (ROOT / name).mkdir(parents=True, exist_ok=True)
    if not SECRET.exists():
        value = {'username': 'i-am-yimin', 'password': secrets.token_urlsafe(32),
                 'management_key': secrets.token_urlsafe(48),
                 'probe_api_key': 'sk-' + secrets.token_urlsafe(36)}
        with SECRET.open('x') as handle:
            json.dump(value, handle, indent=2)
        os.chmod(str(SECRET), 0o600)
    value = json.loads(SECRET.read_text())
    ensure_login_vault_key(SECRET, value, Path(__file__).resolve().parent.parent / '.env')
    ensure_alert_config(ROOT / 'secrets' / 'alerts.json', Path(__file__).resolve().parent.parent / '.env')
    config = ROOT / 'core' / 'config.yaml'
    if not config.exists():
        # JSON-quoted secrets are valid YAML scalars. No YAML dependency is needed.
        content = '''config-version: 8
server:
  host: "0.0.0.0"
  port: 8317
management:
  allow-remote: true
  secret-key: %s
  disable-control-panel: true
access:
  api-keys: [%s]
oauth:
  auth-dir: "/root/.cli-proxy-api"
observability:
  logs:
    logging-to-file: false
    request-log: false
    error-logs-max-files: 5
  usage:
    usage-statistics-enabled: true
    redis-usage-queue-retention-seconds: 3600
plugins:
  enabled: false
''' % (json.dumps(value['management_key']), json.dumps(value['probe_api_key']))
        with config.open('x') as handle:
            handle.write(content)
        os.chmod(str(config), 0o600)
    prepare_scheduler(ROOT, Path(__file__).resolve().parent, value['management_key'])
    print('Persistent directories and private configuration are ready.')


def configure():
    value = json.loads(SECRET.read_text())
    configure_scheduler(value['management_key'], Path(__file__).resolve().parent)
    subprocess.run([sys.executable, str(Path(__file__).with_name('configure-sso.py')),
                    'reconcile-logout'], check=True)
    marker = ROOT / 'secrets' / 'configured'
    if marker.exists():
        print('Existing administrator and settings retained.')
        return
    value = json.loads(SECRET.read_text())
    opener = urllib.request.build_opener(
        urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    state = request(opener, 'GET', '/auth/setup')
    credentials = {k: value[k] for k in ('username', 'password')}
    if state['setup_required']:
        request(opener, 'POST', '/auth/setup', dict(credentials, nickname='i-am-yimin'))
    else:
        request(opener, 'POST', '/auth/login', credentials)
    request(opener, 'PUT', '/settings', {
        'cliaproxy_url': 'http://cli-proxy-api:8317',
        'management_key': value['management_key'],
        'model_request_url': 'https://aigateway.nigulas.top/v1',
        'collector_enabled': True,
    })
    settings = request(opener, 'GET', '/settings')
    if not settings['management_key_set'] or not settings['collector_enabled']:
        raise RuntimeError('Panel integration was not persisted')
    if not value.get('helper_api_key'):
        key = request(opener, 'POST', '/api-keys', {'description': 'Initial API key'})
        value['helper_api_key'] = key['api_key']
        value['probe_api_key'] = key['api_key']
        temporary = SECRET.with_suffix('.tmp')
        with temporary.open('w') as handle:
            json.dump(value, handle, indent=2)
        os.chmod(str(temporary), 0o600)
        os.replace(str(temporary), str(SECRET))
    marker.touch(mode=0o600)
    print('Administrator initialized and CPA-Helper connected to CLIProxyAPI.')


def check_codex_capabilities(key):
    """Check V8 fields without starting a login, refreshing a token or sending a prompt."""
    try:
        data, _ = core_request(key, 'GET', '/credentials')
    except (OSError, ValueError):
        print('Codex V8 credentials: read unavailable')
        return
    if isinstance(data, dict):
        data = next((data[k] for k in ('files', 'credentials', 'items', 'data', 'value')
                     if isinstance(data.get(k), list)), None)
    if not isinstance(data, list):
        print('Codex V8 credentials: unexpected list format')
        return
    codex = [item for item in data if isinstance(item, dict)
             and str(item.get('type') or item.get('provider')).lower() == 'codex'
             and not item.get('runtime_only') and not item.get('use_siwc')
             and item.get('account_type') != 'api_key']
    if not codex:
        print('Codex V8 credentials: no eligible sample')
        return
    # Only emit field availability, never credentials, IDs, or account details.
    print('Codex V8 fields: target=%s, adoption=%s, renewal=%s' % (
        any(c.get('name') and c.get('id') and (c.get('auth_index') or c.get('authIndex'))
            and isinstance(c.get('disabled'), bool) for c in codex),
        any(isinstance(c.get('adopted'), bool) for c in codex),
        any('requires_sign_in' in c or 'renewal_state' in c for c in codex)))


def check():
    value = json.loads(SECRET.read_text())
    check_scheduler(value['management_key'])
    subprocess.run([sys.executable, str(Path(__file__).with_name('configure-sso.py')),
                    'check-logout'], check=True)
    req = urllib.request.Request('http://127.0.0.1:8317/v1/models', headers={
        'Authorization': 'Bearer ' + value['probe_api_key']})
    with urllib.request.urlopen(req, timeout=20) as response:
        models = json.load(response)
    req = urllib.request.Request('http://127.0.0.1:8317/v0/management/api-keys',
                                 headers={'Authorization': 'Bearer ' + value['management_key']})
    with urllib.request.urlopen(req, timeout=20) as response:
        json.load(response)
    print('Authenticated model endpoint and internal management endpoint passed; model count: %d'
          % len(models.get('data', [])))
    check_codex_capabilities(value['management_key'])
    probe_scheduler(ROOT, value['probe_api_key'], models)


if __name__ == '__main__':
    {'prepare': prepare, 'configure': configure, 'check': check}[sys.argv[1]]()
