#!/bin/sh
# AirSIM 专用：模组语音路由常驻维护（cron 每 2 分钟）
# 与随行号 ensure-voice-route.sh 同思路，但判据改成 adb 在线态：
#   - adb 离线 = PCM/语音通路由 f_audio 占用，路由正在使用，直接退出，绝不打断通话
#   - adb 在线 = 没有音频会话在占用，路由已丢失 → 用官方 module-route.sh 重建

SOCK=localfilesystem:/root/hideck/data/modem-voice/adb/adb.sock
ADB=/root/suixinghao/native/adb-wrapper.sh
LOG=/root/airsim-voice-watchdog.log
LOCK=/var/run/airsim-ensure-voice-route.lock

# 同一套 ADB 由两个模式复用。先确认 AirSIM 空闲，真正重建前再次确认。
idle() {
	[ ! -e /tmp/airsim-integrity.pause ] && [ ! -e /run/suixinghao-mode ] &&
	[ "$(cat /opt/airsim/data/run-mode 2>/dev/null)" = "airsim" ] &&
	! pidof voice-web hideck-native-arm64 >/dev/null 2>&1 &&
	[ "$(curl -q --noproxy '*' -s -m 5 -o /dev/null -w '%{http_code}' http://127.0.0.1:8575/maintenance/idle)" = 204 ]
}
exec 8>/var/run/airsim-service.flock
# 两个巡检同一分钟启动，短时等待以免每轮都跳过。
flock -w 12 8 || exit 0
idle || exit 0
mkdir "$LOCK" 2>/dev/null || exit 0
trap 'rmdir "$LOCK" 2>/dev/null' EXIT

export ADB_LIBUSB=0 ADB_SERVER_SOCKET="$SOCK"

timeout 4 "$ADB" start-server 8>&- >/dev/null 2>&1
sleep 1
if ! timeout 4 "$ADB" devices 2>/dev/null | grep -q "	device$"; then
	exit 0
fi

# 路由已就绪就立即退出，绝不重复跑 start-route.sh：重复执行会把 mavo
# bridge 重起、重新校准，通话中被打断就是“突然没声音”的直接原因。
ok() {
	timeout 4 "$ADB" -s usb:1-1.2 shell '
		f=/run/suixinghao-voice-route.pid
		test -s "$f" || exit 1
		p=$(cut -d" " -f1 "$f")
		test -n "$p" && test -d "/proc/$p" || exit 1
		test "$(cat /sys/class/android_usb/f_audio/audio_enable 2>/dev/null)" = 1 || exit 1
		grep -q "state: RUNNING" /proc/asound/card0/pcm4c/sub0/status || exit 1
		grep -q "state: RUNNING" /proc/asound/card0/pcm4p/sub0/status || exit 1
		echo READY
	' 2>/dev/null | grep -q READY
}

ok && exit 0

# 只有确实要重建才阻止新呼叫，并在加锁后复核空闲。
exec 9>/var/run/airsim-mode.flock
flock -n 9 || exit 0
idle || exit 0
cd /root/suixinghao/native || exit 0
VOICE_WEB_ADB="$ADB" \
VOICE_WEB_ADB_SERIAL=usb:1-1.2 \
VOICE_WEB_MODULE_USB_DEVICE=/sys/bus/usb/devices/1-1.2 \
VOICE_WEB_DATA_DIR=/root/suixinghao/data \
VOICE_WEB_MODULE_ASSETS=/root/suixinghao/native/assets \
timeout 25 bash ./scripts/module-route.sh start 8>&- 9>&- >/dev/null 2>&1

if timeout 4 "$ADB" -s usb:1-1.2 shell 'test "$(cat /sys/class/android_usb/f_audio/audio_enable)" = 1 && grep -q "state: RUNNING" /proc/asound/card0/pcm4c/sub0/status && grep -q "state: RUNNING" /proc/asound/card0/pcm4p/sub0/status' >/dev/null 2>&1; then
	echo "$(date '+%F %T') airsim-ensure-voice-route: 模组语音路由已重建" >> "$LOG"
else
	echo "$(date '+%F %T') airsim-ensure-voice-route: 重建失败（adbd 被占用或模组未就绪）" >> "$LOG"
fi
exit 0
