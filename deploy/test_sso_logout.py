import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch, Mock, call


spec = importlib.util.spec_from_file_location('configure_sso', Path(__file__).with_name('configure-sso.py'))
sso = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sso)


class CentralExportTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.path = Path(directory.name) / 'oidc.json'
        self.config = dict(provider_id=20, client_id='test-id', client_secret='fixture',
                           issuer=sso.ISSUER, application_slug='cpa-helper',
                           subject='12345678-1234-1234-1234-123456789abc',
                           identity_username='nigulas', local_username='i-am-yimin')
        self.metadata = dict(issuer=sso.ISSUER, end_session_endpoint=sso.ISSUER + 'end-session/')
        for item in [patch.object(sso, 'DOCUMENT', self.path),
                     patch.object(sso, 'discovery', return_value=self.metadata)]:
            item.start()
            self.addCleanup(item.stop)

    def install(self, **changes):
        with patch('sys.stdin', io.StringIO(json.dumps(dict(self.config, **changes)))):
            sso.register()

    def test_idempotent_registration(self):
        self.install()
        self.install()
        sso.check_logout()
        self.assertEqual(json.loads(self.path.read_text()), self.config)

    def test_reject_changed_owner_provider_or_credential(self):
        self.install()
        for changed in [dict(provider_id=21), dict(client_id='other'),
                        dict(subject='22345678-1234-1234-1234-123456789abc'),
                        dict(client_secret='new')]:
            with self.assertRaises(RuntimeError):
                self.install(**changed)
        self.assertEqual(json.loads(self.path.read_text()), self.config)

    def test_reject_wrong_logout_endpoint(self):
        self.install()
        self.metadata['end_session_endpoint'] = 'https://invalid.example/'
        with self.assertRaises(RuntimeError):
            sso.check_logout()

    def test_no_administration_calls_on_fresh_install(self):
        with patch.object(sso, 'discovery') as discovery:
            sso.check_logout()
            discovery.assert_not_called()

    def test_reject_incomplete_export(self):
        with self.assertRaises(RuntimeError):
            self.install(client_secret='')

    def test_rotation_uses_only_local_settings(self):
        self.install()
        panel = Mock(side_effect=[dict(oidc_enabled=True, oidc_issuer=sso.ISSUER,
                                      oidc_client_id='test-id'), dict(oidc_client_secret_set=True), {}])
        new = dict(self.config, client_secret='replacement')
        with patch.object(sso, 'local_panel', return_value=panel), patch('sys.stdin', io.StringIO(json.dumps(new))):
            sso.sync_secret()
        self.assertEqual(json.loads(self.path.read_text()), new)
        self.assertEqual(panel.call_args_list, [call('GET', '/settings'),
                         call('PUT', '/settings', {'oidc_client_secret': 'replacement'}),
                         call('POST', '/auth/logout', {})])


if __name__ == '__main__':
    unittest.main()
