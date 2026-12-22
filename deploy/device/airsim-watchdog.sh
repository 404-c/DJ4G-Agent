#!/bin/sh
# 参考设备 cron 每两分钟运行。二进制修复由包内 airsim-integrity 单独负责。
LOG=/root/airsim-watchdog.log
STATE=/tmp/airsim-wd-fail
can_manage() {
	[ ! -e /tmp/airsim-integrity.pause ] && [ ! -e /run/suixinghao-mode ] &&
	[ "$(cat /opt/airsim/data/run-mode 2>/dev/null)" != "suixinghao" ] &&
	/etc/init.d/DJ4G-Agent enabled
}
idle() {
	can_manage && [ "$(curl -s -m 5 -o /dev/null -w '%{http_code}' http://127.0.0.1:8575/maintenance/idle)" = 204 ]
}
cellular() {
	curl -fsS -m 6 http://127.0.0.1:8575/api/status 2>/dev/null |
		jq -er 'if .ok==true then (.cellular_state // "unknown") else empty end' 2>/dev/null
}
reset() { echo 0 > "$STATE"; }
can_manage || exit 0
[ "$(cut -d. -f1 /proc/uptime)" -ge 180 ] || exit 0
exec 9>/var/run/airsim-watchdog.flock
flock -n 9 || exit 0

n_try=0
while ! state=$(cellular); do
	n_try=$((n_try+1))
	if [ "$n_try" -ge 3 ]; then
		reset
		can_manage || exit 0
		if ! pidof DJ4G-Agent >/dev/null; then
			/etc/init.d/DJ4G-Agent start
		elif idle; then
			echo "$(date '+%F %T') status failed 3x while idle, restarting service" >> "$LOG"
			/etc/init.d/DJ4G-Agent restart
		else
			echo "$(date '+%F %T') busy or unknown, skip restart" >> "$LOG"
		fi
		exit 0
	fi
	sleep 3
done
# 缺字段、搜索中、被拒绝均不能证明重启会有帮助。
[ "$state" = unregistered ] && idle || { reset; exit 0; }
n=$(cat "$STATE" 2>/dev/null)
case "$n" in 1|2) n=$((n+1));; *) n=1;; esac
echo "$n" > "$STATE"
echo "$(date '+%F %T') unregistered while idle ($n)" >> "$LOG"
if [ "$n" -ge 3 ]; then
	reset
	[ "$(cellular)" = unregistered ] && idle || exit 0
	echo "$(date '+%F %T') confirmed unregistered while idle, modem-restart" >> "$LOG"
	/root/modem-restart.sh >> "$LOG" 2>&1
fi
exit 0
