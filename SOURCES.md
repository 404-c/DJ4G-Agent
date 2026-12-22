# Release sources and reproducibility

## DJ4G-Agent for QDC507

Each [DJ4G-Agent release](https://github.com/404-c/DJ4G-Agent/releases) has a tagged
source snapshot, a router IPK, SHA256SUMS and its signature. Use the [integrated
build guide](docs/dj4g-agent/BUILD.md) for this target. The preserved source inputs,
local QMI changes and dependency notices are included in the snapshot. The older
MU300 APK, audio and recovery instructions below document their original targets.

## Historical MU300 source records

R27 preservation update (2026-11-24): fixed Agent baseline and exact Go
vendor sources are retained in `third_party/` with original notices and hash locks.
The default build no longer needs an upstream Git checkout or module proxy. Larger
audio/ALSA/DSP/kernel inputs are pinned in `third_party/recovery.lock.json` and
preserved in a separate dependency vault; they are not embedded in Git. The source
packager now also creates a versioned recovery companion asset and checksum.
The recovery companion is published alongside R28. See [offline recovery](docs/OFFLINE_RECOVERY.md).

R27 SMS compatibility contracts (2026-11-24): independently implemented
reader for `sprd-linux-devs/e5-linux@fb2d3fefaffe95eba9216d874b40bcd2a523701e`
`openwrt/overlay/usr/libexec/e5-sms-receive` JSON inbox v1; hash-pinned optional
runtime use of already-installed `sms`, `mu300-at` and `sms-pdu.awk` from
`dikeckaan/mu300-linux@833616a6c03a7c0245300c5946d98ec98b09bb94`.
These firmware sources/binaries are not newly vendored or installed by this change.
Authors retain their notices/licenses. See `docs/SMS_COMPAT_SNAPSHOT.md` for exact
hashes, source links, supported layouts and untested hardware boundaries.

R26 UI reference:
`shangjie1998/airsim-f50-openwrt@a9c5c66cd2ce3e386284fc8f394a5845c8547e09`.
Visual/interaction reference only, independently implemented here; no fork UI
source or binaries are vendored. See [UI adaptation review](docs/UI_ADAPTATION.md).

Applies to the `v0.1.0-r28` development preview. R28 adds cold-call identity continuity and CSQ observation timestamps, retaining R27 signal/SMS/caller URI compatibility and offline recovery. R26 removes the fixed pairing-count limit for admission,
reload and Watch authorization, retaining existing keys and confirmed single-client
removal. It retains the reorganized LuCI UI,
independent PCM gains, clock-skew-tolerant pairing-code display, device management,
and guarded manual kernel selection. It includes device-side Watch v2 identity and
terminal confirmation fixes plus SIP caller identity normalization. R23 Tailscale
and cloud buffer negotiation remain in place. U30 Air candidates passed installation
and basic checks; new call behavior, gain listening tests, U30L and new kernels are
not hardware-accepted. Audio remains 8 kHz PCM. Release assets:
<https://github.com/kai-wu-cortex/airsim-mu300/releases/tag/v0.1.0-r28>.
Download `airsim-mu300-0.1.0-r28-sources.tar.gz` alongside the binary package.
It contains plugin sources, the patched Agent and its notices, vendored Go sources,
audio driver/tool sources, ALSA sources, OpenWrt recipes and MU300 kernel build recipes.
No private signing keys, device state or user messages/audio are included. The source
archive does not contain the DSP binary; the APK's independent
firmware backup and its upstream license status are documented in
`docs/DSP_FIRMWARE_PROVENANCE.md`.

## Source map

| Component | Exact source / build information |
| --- | --- |
| Plugin / bridge | This repository's release tag; `go.mod`, `go.sum`, `scripts/`, `packaging/` |
| AirSIM Agent | `kai-wu-cortex/AirSIM` commit `fa53a1dbb3cd79232a30f18e6a4d3db2d85f7e71`（v0.9.12，2026-12-19，iOS 220 / Android 160；Linux Agent 仍 v0.4.7，module-agent 与 v0.9.10 一致）, plus `patches/AirSIM-mu300.patch` |
| MU300 Audio v1.0.5 | Preserved commit `ea03fba2e79684a729b16e4dc481316cf4ec2e39` in `kai-wu-cortex/mu300-audio`; includes full audio sources, patches, tools, Dockerfiles, `kernel/kits/kits.lock` |
| MU300 kernel build context | `dikeckaan/mu300-linux` `v2026.10.19.1`, commit `c760e49e28e872cc0a51a656f36206cecaaf091f`; kernel build/patch/config recipes used by the matching 5.4 kit |
| alsa-lib 1.2.11 | <https://www.alsa-project.org/files/pub/lib/alsa-lib-1.2.11.tar.bz2>, LGPL-2.1-or-later; COPYING retained |
| alsa-utils 1.2.11 | <https://www.alsa-project.org/files/pub/utils/alsa-utils-1.2.11.tar.bz2>, GPL-2.0-or-later; COPYING retained |
| OpenWrt package recipes | `openwrt/packages` commit `4f3530534ce198fdc90e7667502706e9ee179692`, `libs/alsa-lib/`, `sound/alsa-utils/` (version 1.2.11-r1) |
| Go libraries | Exact versions from each `go.mod` / `go.sum`; vendored source and upstream license/notice files included |

Archive hashes and URLs are pinned in `scripts/fetch-sources.sh`; binary dependency
hashes in `scripts/fetch-deps.sh`. The binary audio dependency is mirrored byte-for-byte
with its original checksum manifest because the original repository currently returns 404.

## Rebuilding the plugin

Follow README's build commands. There is no dependency on an unpublished sibling
`mu300-audio` or AirSIM checkout. Build from this repository's preserved Agent
baseline; the helper creates an isolated patched source tree. Custom builds must
use their own signing key and distribute its fingerprint separately. The private
release key is intentionally absent, so signed APK bytes are not reproducible.

The source bundle's `plugin/` and `AirSIM/` directories can be siblings. The bundled
AirSIM directory is a patched snapshot, not a Git repository. The ordinary build
script uses the preserved unmodified baseline in `plugin/third_party/`, or compile
the patched snapshot directly with `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build`
inside `module/module-agent`.
Use the vendored modules to avoid resolving different dependency versions.

## Rebuilding audio and ALSA dependencies

The R28 APK contains the bridge, Agent, isolated ALSA tools and the hash-pinned
`airsim-audio-0.1.0-r16.tar.gz` recovery payload: 24 rebuilt modules and static tools.
The installation workflow selects only its exact kernel/configuration profile,
backs up replaced files and continues preparation after an arranged boot when
needed. For missing DSP firmware, try the pinned upstream URL, then fall back to
the APK's verified offline copy from a locally preserved upstream repository.
Both paths require the same fixed SHA-256; existing device firmware is preserved.
This binary has no upstream license declaration and is not relicensed under the
plugin's license; see `docs/DSP_FIRMWARE_PROVENANCE.md`. The legacy kernel modules
are not used.

- Corresponding patched audio source and integration recipes are pinned by
  `scripts/fetch-sources.sh` and included as `dependencies/recovered-audio-r16-source.tar.gz`
  (the public `airsim-audio-0.1.0-r16-sources.tar.gz`); the plugin bundle includes legacy tool
  source for provenance. Pinned current sources, hashes and compiler/build steps
  are in `packaging/openwrt-audio/sources.json`, its README and the CI workflow.
- Kernel source: Enceka/ZTE commit `b50db5b6224c11db42a246e8fcdaad1e1d59f478`;
  current system recipe v2026.10.30.1; audio commit
  `53cbe6a7344b7fa175ff87a73630f05e5862f483` plus the two supplied patches.
  The kernel source's signing private key is excluded from extraction. No built
  kernel Image is distributed or installed. Build the matching full symbol table
  and audio modules using the isolated Docker workflow, then run the ABI audit.
- The completed kernel/module build is recorded by CI run 41300853446. All 24
  modules passed 978 import checks and comparison with 202 official modules.
  Short bidirectional calls were confirmed on one U30 Air; other targets remain
  unverified. The old v1.0.5 kernel modules are not used.
- ALSA: use the included tarballs plus the corresponding OpenWrt recipe directories
  in the OpenWrt 25.12.6 SDK for `aarch64_generic`, retaining recipe patches/options.
  They remain external executables/shared libraries below `/usr/lib/airsim/alsa/`,
  not statically linked into the noncommercial Go binaries. Modified compatible
  replacements may be built/installed without a plugin source-license restriction
  being applied to those separately licensed components.

The release does not supply the whole OpenWrt operating system or its toolchain.
System source and SDK provenance: <https://downloads.openwrt.org/releases/25.12.6/>.
Do not describe the entire firmware/toolchain as hermetic or bit-for-bit reproduced.

## Historical MU300 APK publishing discipline

Run tests, prepare the package, commit reviewed source, then run
`scripts/package-sources.sh` and publish its output together with the APK, public key,
installer and SHA256SUMS. Source archives remain available with the release, not
merely an offer to provide them later. Preserve every upstream notice and licence.
Never commit `backups/`, `out/`, an entire workspace, credentials or firmware to
the source tree. The maintainer requested the fixed DSP backup during R18 development, retained through R28. Its upstream
redistribution terms remain undocumented; this release decision is not a grant
of rights or a declaration that the independent binary is open-source.

The APK builder retains explicit parent directory records (`--compat 3.0.0_pre3`)
so the v3 package remains compatible with device apk-tools 3.0.5 and the stricter
archive extraction checks in apk-tools 3.0.8. Signature verification is unchanged.

## Kernel selection workflow reference (develop)

The read-only kernel/audio inventory and manual-command UI were independently
implemented with reference to shangjie1998/airsim-f50-openwrt commit
`4df1116997425ae4b91d44cd6121bb25c836162c`:
<https://github.com/shangjie1998/airsim-f50-openwrt/commit/4df1116997425ae4b91d44cd6121bb25c836162c>.
Credit to shangjie1998 for the F50 integration workflow. No downstream kernel
binaries, audio payloads, updater or CONFIG-bypass patch are incorporated.
See `docs/KERNEL_SELECTION.md` for the distinct support and validation boundaries.

The same pinned F50 integration also informed the develop branch pairing-list,
SMS command/receipt compatibility and operator/signal fallback workflows. The
implementation uses this project’s stable key fingerprints, durable revocation,
no-resend SMS policy and isolated Agent patch. See
`docs/DEVICE_COMPATIBILITY_DEVELOP.md`; no downstream service-restart deletion
script or whole Agent tree is incorporated.

### develop 设备维护流程参考

功能参考 [shangjie1998/airsim-f50-openwrt](https://github.com/shangjie1998/airsim-f50-openwrt/tree/4df1116997425ae4b91d44cd6121bb25c836162c)
的备份、联网、蓝牙、短信、通知、外观、自检及内核目录。感谢 shangjie1998。
本轮独立实现设备端管理代码，不复制其整棵 Agent、不分发其 6.18/7.3 模块或蓝牙二进制，
不继承放宽 ABI 检查的做法。源作者的既有版权及 NOTICE 保持不变。
本项目不是官方 MU300 Linux/Audio 发布，未知硬件没有被标记为已验证。


## develop 7.3 updater compatibility patch

`patches/mu300-update-7.3.patch` adapts the two dispatch additions documented by
shangjie1998/airsim-f50-openwrt at `53f4291117959157c78d48cc28c4f892ac8a85a2`.
The audited legacy updater is dikeckaan/mu300-linux
`c760e49e28e872cc0a51a656f36206cecaaf091f`; native 7.3 support is recognized at
`8aadd074673a23a7e1e37fc07cfd1dd3a7773917`. Full file hashes and behavior are in
`docs/KERNEL_SELECTION.md`. Only the isolated patch and original integration code
are shipped; runtime uses the device's byte-pinned updater copy with its existing
notices. Explicit apply backs up and atomically persists the legacy two-line patch
so future native updates continue to recognize a selected 7.3 kernel. Public upstream files used by tests are fetched into ignored `out/` by
`scripts/fetch-kernel-updater-fixtures.py`. No kernel, ramdisk, device firmware or
additional audio modules are included by this adaptation. This is not an official
MU300 update release or a verified U30 7.3 audio port.
