"""Test the shipped rpcd routes with temporary paths and no services or hardware."""
import json
import pathlib
import subprocess
import tempfile
import unittest

root = pathlib.Path(__file__).resolve().parents[1]
source = (root/'packaging/openwrt/root/usr/libexec/rpcd/airsim').read_text()
source = source.replace('. /usr/share/libubox/jshn.sh', ':').replace('JQ=/usr/bin/jq', 'JQ=jq')
source = source.replace('/etc/airsim/', './').replace('/etc/init.d/DJ4G-Agent', './unexpected-restart')
valid = dict(downlink_gain_db=0, uplink_gain_db=-3, web_uplink_gain_db=-4)


class VolumeRPC(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = pathlib.Path(tmp.name)
        (self.path/'rpc').write_text(source)
        (self.path/'pcm-gain.conf').write_text('AIRSIM_DOWNLINK_GAIN_DB=0\nAIRSIM_UPLINK_GAIN_DB=0\n')

    def request(self, payload=None, confirm=True):
        action = dict(action='pcm_gain')
        if payload is not None:
            action.update(action='pcm_gain_save', confirm=confirm, payload=payload if isinstance(payload, str) else json.dumps(payload))
        data = json.dumps(dict(config=json.dumps(action), ubus_rpc_session="test"))
        result = subprocess.run(['sh', 'rpc', 'call', 'device_read' if payload is None else 'device_write'],
                                cwd=self.path, text=True, input=data+'\n', capture_output=True, check=True, timeout=5)
        self.assertFalse(result.stderr)
        return json.loads(result.stdout)

    def test_round_trip(self):
        self.assertEqual(self.request()['settings'], dict(valid, uplink_gain_db=0))
        for db in range(-5, 11):
            values = dict(downlink_gain_db=db, uplink_gain_db=5-db, web_uplink_gain_db=db)
            self.assertEqual(self.request(values)['settings'], values)
            self.assertEqual(self.request()['settings'], values)
        self.assertEqual((self.path/'call-volume.json').stat().st_mode & 0o777, 0o600)
        self.assertEqual(list(self.path.glob('call-volume.json.*')), [])

    def test_defaults_and_legacy_upper_bound(self):
        legacy = self.path/'pcm-gain.conf'
        legacy.unlink()
        self.assertEqual(self.request()['settings'], valid)
        old = 'AIRSIM_DOWNLINK_GAIN_DB=11\nAIRSIM_UPLINK_GAIN_DB=12\n'
        legacy.write_text(old)
        self.assertEqual(self.request()['settings'], dict(valid, downlink_gain_db=10, uplink_gain_db=10))
        self.assertEqual(self.request(valid)['settings'], valid)
        self.assertEqual(legacy.read_text(), old)

    def test_reject_without_overwrite(self):
        self.assertTrue(self.request(valid)['ok'])
        self.assertIn('error', self.request(valid, confirm=False))
        for value in [-6, 11, 0.5, '-5', None, True, {}, [1]]:
            for key in valid:
                self.assertIn('error', self.request({**valid, key:value}))
        for payload in [dict(valid, other=True), dict(uplink_gain_db=1, downlink_gain_db=0), '{}', 'null',
                        json.dumps(valid)+'\n'+json.dumps(valid), '$(exit 9)', '']:
            self.assertIn('error', self.request(payload))
        self.assertEqual(self.request()['settings'], valid)
        (self.path/'call-volume.json').write_text('bad')
        self.assertIn('error', self.request())


if __name__ == '__main__':
    unittest.main()
