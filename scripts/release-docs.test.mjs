import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const read = name => readFileSync(new URL('../' + name, import.meta.url), 'utf8');
const version = read('VERSION').trim();
const pkg = 'dj4g-agent_' + version + '_aarch64_cortex-a53.ipk';
const base = 'https://github.com/404-c/DJ4G-Agent/releases/';
const readme = read('README.md');
const install = read('docs/dj4g-agent/INSTALL.md');

test('current IPK, release links and source examples use VERSION', () => {
  for (const [file, doc] of [['README', readme], ['INSTALL', install]]) {
    assert.ok(doc.includes(base + 'tag/v' + version), file + ' release link');
    assert.ok(doc.includes(pkg), file + ' package name');
    assert.ok(!doc.includes('releases/latest/download/'), file + ' mixes latest and a fixed filename');
  }
  assert.ok(readme.includes(base + 'download/v' + version));
  const build = read('docs/dj4g-agent/BUILD.md');
  assert.ok(build.includes('/archive/refs/tags/v' + version + '.tar.gz'));
  assert.ok(build.includes('dist/' + pkg));
});

test('online and offline install examples agree and fail closed before opkg', () => {
  const digests = [];
  for (const doc of [readme, install]) {
    const example = [...doc.matchAll(/```sh\n([\s\S]*?)\n```/g)]
      .map(match => match[1]).find(body => body.includes('opkg install '));
    assert.ok(example?.includes('set -e'));
    const before = example.slice(0, example.indexOf('opkg install '));
    assert.ok(before.includes('pkg=' + pkg));
    const hash = before.match(/\b[a-f0-9]{64}\b/)?.[0];
    if (hash) {
      assert.ok(before.includes('sha256sum -c -'));
    } else {
      assert.ok(before.includes('sha256sum "$pkg"') && before.includes('grep -Fqx "$actual" SHA256SUMS'));
    }
    digests.push(hash);
  }
  assert.equal(digests[0], digests[1]);
});
