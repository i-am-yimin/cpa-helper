import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import unittest

DEPLOY_DIR = str(Path(__file__).resolve().parent)
if DEPLOY_DIR not in sys.path:
    sys.path.insert(0, DEPLOY_DIR)

spec = importlib.util.spec_from_file_location('bootstrap', Path(__file__).with_name('bootstrap.py'))
bootstrap = importlib.util.module_from_spec(spec)
spec.loader.exec_module(bootstrap)


class BootstrapVaultKeyTests(unittest.TestCase):
    def test_ensure_login_vault_key_generates_and_is_idempotent(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            secret_path = root / 'bootstrap.json'
            env_path = root / '.env'
            value = {'username': 'admin'}
            secret_path.write_text(json.dumps(value))
            env_path.write_text('CPA_HELPER_IMAGE=example@sha256:abc\nCLI_PROXY_IMAGE=core@sha256:def\n')

            bootstrap.ensure_login_vault_key(secret_path, value, env_path)

            persisted = json.loads(secret_path.read_text())
            key = persisted.get('login_vault_key', '')
            self.assertGreaterEqual(len(key), 16)
            env_lines = env_path.read_text().splitlines()
            vault_lines = [line for line in env_lines if line.startswith('CPA_HELPER_LOGIN_VAULT_KEY=')]
            self.assertEqual(vault_lines, ['CPA_HELPER_LOGIN_VAULT_KEY=' + key])

            # Re-running must preserve the exact same key and not duplicate the .env line.
            bootstrap.ensure_login_vault_key(secret_path, persisted, env_path)
            persisted_again = json.loads(secret_path.read_text())
            self.assertEqual(persisted_again['login_vault_key'], key)
            env_lines_again = env_path.read_text().splitlines()
            vault_lines_again = [line for line in env_lines_again if line.startswith('CPA_HELPER_LOGIN_VAULT_KEY=')]
            self.assertEqual(vault_lines_again, ['CPA_HELPER_LOGIN_VAULT_KEY=' + key])


class BootstrapAlertConfigTests(unittest.TestCase):
    def test_no_file_no_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = root / '.env'
            env.write_text('IMAGE=example\n')
            bootstrap.ensure_alert_config(root / 'alerts.json', env)
            self.assertEqual(env.read_text(), 'IMAGE=example\n')

    def test_copy_only_allowed_keys_and_preserve_other_values(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            secret, env = root / 'alerts.json', root / '.env'
            env.write_text('IMAGE=example\nCPA_HELPER_ALERT_BUSINESS_ENABLED=false\n')
            secret.write_text(json.dumps({'CPA_HELPER_ALERT_BUSINESS_ENABLED': 'true'}))
            secret.chmod(0o600)
            from unittest.mock import patch
            with patch.object(bootstrap.os, 'name', 'nt'):
                bootstrap.ensure_alert_config(secret, env)
                bootstrap.ensure_alert_config(secret, env)
            self.assertEqual(env.read_text(), 'IMAGE=example\nCPA_HELPER_ALERT_BUSINESS_ENABLED=true\n')

    def test_invalid_and_incomplete_configuration_fail_closed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            secret, env = root / 'alerts.json', root / '.env'
            env.write_text('IMAGE=example\n')
            from unittest.mock import patch
            for value in ({'UNKNOWN': 'true'}, {'CPA_HELPER_ALERT_BUSINESS_ENABLED': 'true\nEVIL=1'},
                          {'CPA_HELPER_ALERT_SMTP_PASSWORD': 'fake-only'}):
                secret.write_text(json.dumps(value))
                secret.chmod(0o600)
                with patch.object(bootstrap.os, 'name', 'nt'):
                    with self.assertRaises(ValueError):
                        bootstrap.ensure_alert_config(secret, env)
                self.assertEqual(env.read_text(), 'IMAGE=example\n')


if __name__ == '__main__':
    unittest.main()
