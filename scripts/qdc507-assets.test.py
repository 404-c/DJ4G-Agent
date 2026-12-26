"""Verify the actual DJ4G IPK inputs independently of the optional AVF build."""
import hashlib
from pathlib import Path
import unittest

TOOLS = Path(__file__).resolve().parents[1] / 'third_party/qdc507-tools'


def manifest(path):
    records = {}
    for line in path.read_text().splitlines():
        digest, name = line.split('  ', 1)
        if name in records or Path(name).is_absolute() or '..' in Path(name).parts:
            raise ValueError('invalid asset path')
        records[name] = digest
    return records


class ModuleVoice(unittest.TestCase):
    def test_packaged_dependencies(self):
        files = manifest(TOOLS / 'SHA256SUMS')
        self.assertTrue({'scripts/module-route.sh', 'scripts/module-voice.SHA256SUMS',
                         'usb-audio/pcm', 'assets/mavo-pcm-bridge.armv7'} <= files.keys())
        for name, expected in files.items():
            with self.subTest(name=name):
                path = TOOLS / name
                self.assertFalse(path.is_symlink())
                self.assertEqual(hashlib.sha256(path.read_bytes()).hexdigest(), expected)

    def test_module_and_package_agree(self):
        files = manifest(TOOLS / 'SHA256SUMS')
        module = manifest(TOOLS / 'scripts/module-voice.SHA256SUMS')
        self.assertEqual(module.keys(), {'mavo-pcm-bridge.armv7', 'qdc507_aprv3.ko', 'qdc507_voice.ko'})
        for name, expected in module.items():
            self.assertEqual(files['assets/' + name], expected)


if __name__ == '__main__':
    unittest.main()
