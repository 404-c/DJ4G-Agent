import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const read = name => readFileSync(new URL('../' + name, import.meta.url), 'utf8');
const buildVersion = read('VERSION').trim();
const version = read('PUBLISHED_VERSION').trim();
const pkg = 'dj4g-agent_' + version + '_aarch64_cortex-a53.ipk';
const base = 'https://github.com/404-c/DJ4G-Agent/releases/';
const readme = read('README.md');
const install = read('docs/dj4g-agent/INSTALL.md');

test('public IPK, release links and source examples use PUBLISHED_VERSION', () => {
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

test('C1 upgrade instructions point to the matching APK and its verification files', () => {
  const download = base + 'download/v' + version + '/';
  const apk = 'dj4g-agent-' + version + '.apk';
  for (const doc of [readme, install]) {
    assert.ok(doc.includes(download + apk));
    assert.ok(doc.includes('#c1)'));
  }
  assert.ok(install.includes('<a id="c1">'));
  for (const name of ['dj4g-agent-apk.pem', 'SHA256SUMS', 'SHA256SUMS.sig']) {
    assert.ok(install.includes(download + name + ')'), name);
  }
  assert.ok(install.includes('../../README.md#安装-ipk)'));
  assert.match(readme, /^###? 安装 IPK$/m);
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

test('a preview must have local instructions and no unpublished download links', () => {
  assert.match(version, /^\d+\.\d+(?:\.\d+-r\d+)?$/);
  if (version === buildVersion) return;
  if (/^\d+\.\d+$/.test(version)) {
    assert.match(buildVersion, /^\d+\.\d+$/);
    const [major, minor] = version.split('.').map(Number);
    const [nextMajor, nextMinor] = buildVersion.split('.').map(Number);
    assert.ok(nextMajor > major || (nextMajor === major && nextMinor > minor));
    const preview = 'V' + buildVersion + '.md';
    assert.ok(read('docs/dj4g-agent/' + preview).includes('本地测试'));
    for (const text of [readme, install, read('docs/dj4g-agent/BUILD.md')]) {
      assert.ok(text.includes(preview) && text.includes(buildVersion));
      assert.ok(!text.includes(base + 'tag/v' + buildVersion));
      assert.ok(!text.includes(base + 'download/v' + buildVersion));
    }
    return;
  }
  const suffix = buildVersion.split('-r').pop();
  // Consecutive local builds need not each become a public release.
  // Keep the public baseline pinned and require notes for every revision.
  const [series, published] = version.split('-r');
  assert.equal(buildVersion, series + '-r' + Number(suffix));
  assert.ok(Number.isSafeInteger(Number(suffix)) && Number(suffix) > Number(published));
  for (let rev = Number(published) + 1; rev <= Number(suffix); rev++) {
    const local = series + '-r' + rev;
    const notes = read('docs/dj4g-agent/R' + rev + '.md');
    assert.ok(notes.includes('dj4g-agent_' + local + '_aarch64_cortex-a53.ipk') && notes.includes('本地测试'));
    for (const text of [readme, install, read('docs/dj4g-agent/BUILD.md'), notes]) {
      assert.ok(!text.includes(base + 'tag/v' + local) && !text.includes(base + 'download/v' + local));
    }
  }
  const preview = 'R' + suffix + '.md';
  const doc = read('docs/dj4g-agent/' + preview);
  assert.ok(doc.includes('dj4g-agent_' + buildVersion + '_aarch64_cortex-a53.ipk'));
  for (const text of [readme, install, read('docs/dj4g-agent/BUILD.md')]) {
    assert.ok(text.includes(preview) && text.includes(buildVersion) && text.includes('本地测试'));
    assert.ok(!text.includes(base + 'tag/v' + buildVersion));
    assert.ok(!text.includes(base + 'download/v' + buildVersion));
  }
});

test('Q2 upgrades link to a separate package and matching installation section', () => {
  const q2 = base + 'download/v' + version + '/dj4g-agent-q2-' + version + '.apk';
  for (const doc of [readme, install]) assert.ok(doc.includes(q2 + ')'));
  assert.ok(readme.includes('INSTALL.md#q2)'));
  assert.ok(install.includes('<a id="q2">'));
});
