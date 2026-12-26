"""Synthetic fixtures only. Exercise exactly the release job's scanner."""
import io
from pathlib import Path
import runpy
import tarfile
import unittest
import zipfile

Check = runpy.run_path(str(Path(__file__).with_name('check-release-privacy.py')))['Check']


class Privacy(unittest.TestCase):
    def test_credentials_and_mobile(self):
        for value in [b'ghp_' + b'x' * 40, b'-----BEGIN ' + b'PRIVATE KEY-----',
                      b'+86' + b'155' + b'0' * 8, b'https://' + b'router.example:8443/cgi-bin/luci']:
            with self.assertRaises(ValueError):
                Check('').scan('test.go', value)

    def test_bad_archive(self):
        with self.assertRaises(Exception):
            Check('').scan('test.ipk', b'invalid')

    def test_custom_literal_in_nested_archive(self):
        payload = io.BytesIO()
        with zipfile.ZipFile(payload, 'w') as z:
            z.writestr('assets/hello', b'mixed.CASE.invalid')
        blob = io.BytesIO()
        with tarfile.open(fileobj=blob, mode='w:gz') as f:
            z = tarfile.TarInfo('assets.zip')
            z.size = payload.tell()
            payload.seek(0)
            f.addfile(z, payload)
        Check('').scan('test.ipk', blob.getvalue())
        with self.assertRaisesRegex(ValueError, 'private literal'):
            Check('one.invalid\ncase.invalid').scan('test.ipk', blob.getvalue())

    def test_private_filename(self):
        with self.assertRaises(ValueError):
            Check('sample.invalid').scan('sample.invalid.txt', b'')


if __name__ == '__main__':
    unittest.main()
