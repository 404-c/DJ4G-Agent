#!/bin/sh
# QDC507 voice route control without adb serial coupling.
#
# The vendor module-route.sh pins VOICE_WEB_ADB_SERIAL to "usb:1-1.2" and
# validates it with `adb -s ... get-devpath`. After a USB re-enumeration the
# adb transport reports an empty serial, so that check fails even though the
# single attached device is the module. This wrapper performs the same guarded
# steps through the default transport and keeps the vendor assets authoritative.
set -eu

action=${1:-}
case "$action" in start|stop) ;; *) echo 'Usage: route.sh start|stop' >&2; exit 2 ;; esac

adb=${VOICE_WEB_ADB:-/usr/libexec/hideck/adb}
assets=${VOICE_WEB_MODULE_ASSETS:-/root/suixinghao/native/assets}
scripts=${VOICE_WEB_MODULE_ROUTE_SCRIPTS:-/root/suixinghao/native/scripts}
usb=${VOICE_WEB_MODULE_USB_DEVICE:-/sys/bus/usb/devices/1-1.2}

test -r "$usb/product" || { echo 'module not present' >&2; exit 1; }
test "$(cat "$usb/product")" = Baiwang || { echo 'unexpected USB product' >&2; exit 1; }

remote() { "$adb" shell "$1"; }

test "$(remote 'uname -r' | tr -d '\r')" = 3.18.44 || { echo 'unexpected module kernel' >&2; exit 1; }
test "$(remote 'id -u' | tr -d '\r')" = 0 || { echo 'module shell is not root' >&2; exit 1; }

if [ "$action" = stop ]; then
	remote 'if test -f /tmp/suixinghao-voice/stop-route.sh; then sh /tmp/suixinghao-voice/stop-route.sh; else test ! -e /sys/class/android_usb/f_audio/audio_enable || echo 0 > /sys/class/android_usb/f_audio/audio_enable; fi' >/dev/null
	exit 0
fi

(cd "$assets" && sha256sum -c "$scripts/module-voice.SHA256SUMS" >/dev/null)

remote 'mkdir -p /tmp/suixinghao-voice' >/dev/null
for file in qdc507_aprv3.ko qdc507_voice.ko mavo-pcm-bridge.armv7; do
	"$adb" push "$assets/$file" "/tmp/suixinghao-voice/$file" >/dev/null 2>&1
done
"$adb" push "$scripts/start-voice-route.sh" /tmp/suixinghao-voice/start-route.sh >/dev/null 2>&1
"$adb" push "$scripts/stop-voice-route.sh" /tmp/suixinghao-voice/stop-route.sh >/dev/null 2>&1

remote 'set -e; chmod 700 /tmp/suixinghao-voice/mavo-pcm-bridge.armv7; grep -q "^qdc507_aprv3 " /proc/modules || insmod /tmp/suixinghao-voice/qdc507_aprv3.ko; grep -q "^qdc507_voice " /proc/modules || insmod /tmp/suixinghao-voice/qdc507_voice.ko; n=0; while test ! -c /dev/snd/pcmC0D4c; do n=$((n+1)); test "$n" -lt 30 || exit 1; sleep .1; done; sh /tmp/suixinghao-voice/start-route.sh' >/dev/null

# Best effort: the audio function can take the USB composition away from adbd,
# in which case the readiness loop is simply skipped instead of failing a
# perfectly usable route.
n=0
while [ "$n" -lt 30 ]; do
	if remote 'test "$(cat /sys/class/android_usb/f_audio/audio_enable)" = 1 && grep -q "state: RUNNING" /proc/asound/card0/pcm4c/sub0/status && grep -q "state: RUNNING" /proc/asound/card0/pcm4p/sub0/status' >/dev/null 2>&1; then
		exit 0
	fi
	n=$((n + 1))
	sleep .2
done
exit 0
