#!/bin/sh
# Convert the trusted IPK payload to an upgrade for pre-integrated BE10000 systems.
# Run as root/fakeroot in a disposable Linux builder with apk-tools v3.
set -eu
umask 022
apktool="${APK:-apk}"
key="${APK_SIGN_KEY:?set APK_SIGN_KEY to a private signing key outside dist}"
out="${OUT:-dist}"
version="${VERSION:-$(cat VERSION)}"
[ "$(id -u)" = 0 ] || { echo "Use a root or fakeroot build environment" >&2;exit 1; }
printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+(\.[0-9]+-r[0-9]+)?$'
ipk="$out/dj4g-agent_${version}_aarch64_cortex-a53.ipk"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
root=$work/root
mkdir -m 755 "$root"
tar -xzOf "$ipk" ./data.tar.gz > "$work/data.tar.gz"
tar -xzf "$work/data.tar.gz" -C "$root"
[ "$(cat "$root/usr/libexec/airsim-agent.version")" = "$version" ]
[ "$(md5sum "$root/usr/bin/DJ4G-Agent" |cut -d' ' -f1)" = "$(cat "$root/usr/libexec/airsim-agent.md5")" ]
# C1 sleep only accepts whole seconds. Change only router-side waits,
# leaving the modem scripts and their independently pinned hashes intact.
(
 cd "$root/opt/qdc507-tools"
 sed -i 's/sleep [.]1$/usleep 100000 2>\/dev\/null || sleep .1 2>\/dev\/null || sleep 1/' scripts/module-route.sh
 sed -i 's/sleep [.]2$/usleep 200000 2>\/dev\/null || sleep .2 2>\/dev\/null || sleep 1/' bin/route.sh
 for f in scripts/module-route.sh bin/route.sh;do
  h=$(sha256sum "$f" | cut -d' ' -f1)
  sed -i "\\|  $f\$|s/^[0-9a-f]*/$h/" SHA256SUMS
 done
 sha256sum -c SHA256SUMS >/dev/null
)
deps="bash ca-bundle curl flock jq libc luci-base rpcd"
case "${APK_PROFILE:-standard}" in
 q2)
  # The stock Q2 package owns its modem payload and ALSA executables.
  # adb and the recovery mirror live outside its package ownership.
  suffix=q2-
  ;;
 standard)
  deps="adb alsa-lib alsa-utils $deps"
  suffix=
  # Firmware owns the ARMv7 modem-side modules. Never install them as router modules.
  for f in mavo-pcm-bridge.armv7 qdc507_aprv3.ko qdc507_voice.ko; do
   rm "$root/opt/qdc507-tools/assets/$f"
  done
  for tool in aplay arecord; do ln -sfn "/usr/bin/$tool" "$root/opt/airsim/bin/$tool"; done
  mkdir -p "$root/usr/libexec/hideck"
  ln -s /usr/bin/adb "$root/usr/libexec/hideck/adb"
  cp "$root/usr/bin/DJ4G-Agent" "$root/usr/libexec/airsim-agent.bin"
  chmod 700 "$root/usr/libexec/airsim-agent.bin"
  ;;
 *) echo "Unsupported APK profile" >&2;exit 1;;
esac
chown -Rh 0:0 "$root"
"$apktool" mkpkg --info "name:dj4g-agent" --info "version:$version" \
 --info "arch:aarch64_cortex-a53" --info "description:DJ4G-Agent for pre-integrated BE10000" \
 --info "depends:$deps" \
 --info "provides:dj4g-agent-any" --info "origin:feeds/base/devices/dj4g-agent" \
 --files "$root" --sign-key "$key" --output "$out/dj4g-agent-$suffix$version.apk"
