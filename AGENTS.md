# Agent entry point

For any new Linux hardware or call/audio adaptation, read `HARDWARE_ADAPTATION.md`
completely before changing code or operating a device. Then read README.md for
the actual supported platform and known limitations.

- Keep AirSIM iOS/Android and the upstream working tree unchanged unless the user
  explicitly expands the task. Use the pinned source plus an isolated patch.
- Preserve user edits. Do not commit `out/`, `dist/`, `backups/`, credentials,
  device state, real phone numbers, SMS bodies, audio, or signing private keys.
- Real calls/SMS/recording require scoped authorization; do not infer it from a
  request to build or publish software. Never test with emergency numbers.
- Verify signaling and media separately; report untested hardware honestly.
- Before release, run Go race/vet, all Node tests, isolated Agent tests, package
  verification, source/license checks and non-mutating device preflight.
- Preserve the upstream authors' notices. Do not label this integration an
  official MU300 Linux/Audio release or a verified port to untested hardware.

## Publishing DJ4G-Agent

- For each authorized GitHub sync, review the README, installation and build guides,
  change notes, package version, release assets, links and repository description.
  Update all affected entries together. Separate local builds from signed releases.
- Before pushing, inspect the outgoing commit range, author and tag information,
  nested source archives, package metadata and binaries for personal numbers,
  private domains, local paths, credentials and device data. Keep audit inputs private.
- For a release, verify the tag against the reviewed commit and check the published
  IPK against the signed SHA256SUMS. Refresh download examples and hashes with the
  actual release values, then recheck the public pages, release notes and CI.
