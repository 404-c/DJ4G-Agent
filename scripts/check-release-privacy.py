#!/usr/bin/env python3
"""Inspect the tracked source and release files, without printing matches or names."""
import hashlib
import io
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import zipfile

# Only the existing synthetic phone literals in the named test data are exempt.
# Compare the exact list, not all future content of a fixture or test file.
FIXTURES = {
    'components/dj4g-agent/README.md': 'cc0058bc7784ae0358acf0c091025c7a69d400e148d8688badfa029c9f8c686e',
    'deploy/docker/README.md': 'cc0058bc7784ae0358acf0c091025c7a69d400e148d8688badfa029c9f8c686e',
    'internal/cloudagent/agent_test.go': '57624b65349dcb19c8bc8e3b1ddd40152758c96b2f7ebc658634977c2afc5b2b',
    'internal/cloudagent/android_control_test.go': 'e567a17564febb18cd97ace0fc992da2db2aa0e8ef5291df6ddac171a799e789',
    'internal/cloudagent/heartbeat_local_test.go': 'c162f68761468694f2d94c07dcec8fab01e9a19b1e0a1c36d6cce0916e971704',
    'internal/gateway/gateway_test.go': 'bc85a3f30af1aada512c306e721cb21a132fe39684db7146b6b366d23df77deb',
    'internal/gateway/sms_test.go': '658371f56246191980bf8e09803d6aae1655ee2105c8ec39666d68955b64e96b',
    'internal/gatewayd/calls_test.go': 'c4f8df78f6cdcb00e13a40d1774edeaf882e25aa91de2bd608f46dfc4564f8a7',
    'internal/gatewayd/device_admin_test.go': 'bc85a3f30af1aada512c306e721cb21a132fe39684db7146b6b366d23df77deb',
    'internal/gatewayd/management_test.go': 'dab32e9320c3d849df39f927de17eba09bef0fbf5dc197cc2eadc720597eb48e',
    'patches/AirSIM-mu300.patch': 'de94440caa415e5e21ed7cdc549a6e42c7cf89b45aa5f7ee3f0401183ea9d30d',
    'scripts/overview.test.mjs': '7460b4569ebfc07f02e14f7663caa053735eb8d28ccd23e6ed5b824c5060cf62',
    'scripts/sms.test.mjs': '00786b5ce92df8efb643125f7511c1258886027440aa7ebfbabf0f289ab4d5bd',
    'third_party/airsim-agent-base.tar.gz!module/module-agent/agent_test.go': '57624b65349dcb19c8bc8e3b1ddd40152758c96b2f7ebc658634977c2afc5b2b',
    'third_party/airsim-agent-base.tar.gz!module/module-agent/android_control_test.go': 'e567a17564febb18cd97ace0fc992da2db2aa0e8ef5291df6ddac171a799e789',
    'third_party/quectel-qmi-go/README.md': 'ec61f3c620a98bdead8c1f1f0ae747abd1b62a0c2dba4fd4bc22cf0d1d8653e5',
    'third_party/quectel-qmi-go/pkg/manager/smsc_test.go': 'b4eddc9f7e8f4277e7d8b613481370683f5a06a1f201c9bc7901fe76e3310f08',
}
PHONE = re.compile(rb'(?<![\w])(?:\+?86[- ]?)?1[3-9][0-9]{9}(?![\w])')
KEY = re.compile(rb'-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----|(?:gh[pousr]_|github_pat_)[A-Za-z0-9_]{32,}|AKIA[A-Z0-9]{16}')
ADMIN = re.compile(rb'https?://(?:[a-z0-9-]+\.)+[a-z]{2,}:\d+/cgi-bin/luci', re.I)
LIMIT = 128 << 20


class Check:
    def __init__(self, patterns):
        self.remaining = 512 << 20
        self.count = 0
        self.patterns = [p.strip().lower().encode() for p in patterns.splitlines() if p.strip()]

    def scan(self, name, data, depth=0):
        self.remaining -= len(data)
        self.count += 1
        if depth > 6 or self.remaining < 0 or len(data) > LIMIT or self.count > 50000:
            raise ValueError('limit')
        path = os.fsencode(name)
        for buf in (path, data):
            if KEY.search(buf) or any(b'.invalid:' not in match.lower() for match in ADMIN.findall(buf)):
                raise ValueError('credentials or private admin URL')
            if self.patterns:
                lower = buf.lower()
                if any(p in lower for p in self.patterns):
                    raise ValueError('private literal')
            if PHONE.search(buf):
                numbers = b'\n'.join(PHONE.findall(buf))
                if buf is path or FIXTURES.get(name) != hashlib.sha256(numbers).hexdigest():
                    raise ValueError('phone')
        if name.endswith(('.ipk', '.tar', '.tgz', '.tar.gz', '.tar.xz', '.tar.bz2')) or data.startswith(b'\x1f\x8b'):
            with tarfile.open(fileobj=io.BytesIO(data), mode='r:*') as archive:
                for member in archive:
                    if member.isdir():
                        self.scan(name + '!' + member.name, b'', depth + 1)
                    elif member.isfile() and member.size <= LIMIT:
                        self.scan(name + '!' + member.name, archive.extractfile(member).read(LIMIT + 1), depth + 1)
                    else:
                        raise ValueError('archive member')
        elif name.endswith('.zip') or data.startswith(b'PK\x03\x04'):
            with zipfile.ZipFile(io.BytesIO(data)) as archive:
                for member in archive.infolist():
                    if member.file_size > LIMIT:
                        raise ValueError('archive member')
                    self.scan(name + '!' + member.filename, archive.read(member), depth + 1)

    def file(self, name):
        p = Path(name)
        if p.is_symlink() or not p.is_file() or p.stat().st_size > LIMIT:
            raise ValueError('input')
        self.scan(name, p.read_bytes())


def main():
    check = Check(os.getenv('DJ4G_PRIVATE_PATTERNS', ''))
    paths = subprocess.check_output(['git', 'ls-files', '-z']).split(b'\0')
    for path in paths:
        if path:
            check.file(os.fsdecode(path))
    check.scan('commit', subprocess.check_output(['git', 'log', '-1', '--format=%an%n%ae%n%B']))
    for arg in sys.argv[1:]:
        check.file(arg)
    print('Privacy scan passed for', check.count, 'items. Custom literals:', bool(check.patterns))


if __name__ == '__main__':
    try:
        main()
    except Exception as exc:
        reason = str(exc) if type(exc) is ValueError and str(exc) in (
            'phone', 'credentials or private admin URL', 'private literal') else 'unreadable or unsupported input'
        sys.exit('Release blocked by privacy check: ' + reason)
