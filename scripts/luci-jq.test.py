"""Exercise the two guarded LuCI requests offline, including reduced OpenWrt jq builds."""
import json
from pathlib import Path
import re
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[1]
RPC = ROOT / 'packaging/openwrt/root/usr/libexec/rpcd/airsim'
VALID = '0123456789abcdef' * 2


def fixture(source):
    """Replace all transports before any test input is supplied."""
    assert source.count('. /usr/share/libubox/jshn.sh') == 1
    stub = source.replace('. /usr/share/libubox/jshn.sh', '''
curl() { cat; }
wget() {
    for arg do
        case "$arg" in --post-data=?*) body=${arg#--post-data=} ;; esac
        last=$arg
    done
    if [ "${body:-}" != '{}' ] && [ -n "${body:-}" ]; then printf '%s' "$body"
    else printf '%s' "$last"; fi
}
''')
    return stub.replace('JQ=/usr/bin/jq', 'JQ=jq').replace('http://127.0.0.1:', 'fixture://loopback:')


class MinimalJQ(unittest.TestCase):
    def request(self, method, body):
        self.assertIn(method, ('call_action', 'call_history_clear', 'updates', 'recordings_delete', 'recordings_delete_all'))
        return subprocess.run(['sh', '-c', fixture(RPC.read_text()), 'rpc', 'call', method],
                              input=body + '\n', text=True, capture_output=True,
                              check=True, timeout=4).stdout.strip()

    def test_update_and_recording_fields(self):
        for choice in (True,False):
            got = self.request('updates', json.dumps(dict(previews=choice, ubus_rpc_session='fixture')))
            self.assertEqual(json.loads(got), {'previews':choice})
        for all_groups in (True,False):
            item = 'call-120001.wav'
            got = self.request('recordings_delete_all' if all_groups else 'recordings_delete',
                               json.dumps(dict(revision=VALID, name=item, ubus_rpc_session='fixture')))
            self.assertEqual(json.loads(got), dict(revision=VALID, name='' if all_groups else item, all=all_groups))

    def test_no_optional_regex_calls(self):
        self.assertNotRegex(RPC.read_text(), re.compile(r'\b(?:test|match|capture|gsub|sub|scan|splits)\s*\('))

    def test_keypad(self):
        for key in list('1234567890*#') + ['A', '12', '', '1\n', '+', '１', None, 0]:
            with self.subTest(key=key):
                action = dict(action='dtmf', number=key, call_id='mu300-selected')
                req = dict(action, ubus_rpc_session='fixture', operation_id='')
                got = json.loads(self.request('call_action', json.dumps(req)))
                if isinstance(key, str) and len(key) == 1 and key in '1234567890*#':
                    self.assertEqual(got, action)
                else:
                    self.assertIn('error', got)

    def test_history_revision(self):
        for rev in [VALID, VALID.upper(), VALID[:-1], VALID+'0', VALID[:-1]+'\n',
                    VALID[:-1]+'/', VALID[:-1]+'０', None, [VALID], 123]:
            with self.subTest(rev=rev):
                payload = json.dumps(dict(revision=rev, ubus_rpc_session='fixture'))
                got = self.request('call_history_clear', payload)
                self.assertEqual(got, 'fixture://loopback:8575/maintenance/call-history/clear/'+VALID
                                 if rev == VALID else '{}')
        self.assertEqual(self.request('call_history_clear', '{} {"revision":"'+VALID+'"}'), '{}')


if __name__ == '__main__':
    unittest.main()
