#!/bin/sh
# One recovery owner for the reference router. No reset on unknown, locked,
# absent, searching, denied, busy or malformed states. Time is boot-relative.
LOG=/root/airsim-watchdog.log
STATE=/tmp/airsim-wd-r50
can_manage() {
	[ ! -e /tmp/airsim-integrity.pause ] && [ ! -e /run/suixinghao-mode ] &&
	[ "$(cat /opt/airsim/data/run-mode 2>/dev/null)" = airsim ] &&
	! pidof voice-web hideck-native-arm64 >/dev/null 2>&1 &&
	/etc/init.d/DJ4G-Agent enabled
}
idle() {
	can_manage && [ "$(curl -q --noproxy '*' -s -m 5 -o /dev/null -w '%{http_code}' http://127.0.0.1:8575/maintenance/idle)" = 204 ]
}
cellular() {
	curl -q --noproxy '*' -fsS -m 6 http://127.0.0.1:8575/api/status 2>/dev/null |
		jq -er 'if .ok!=true then empty
		elif .sim_state=="ready" and .sim_inserted==true and .cellular_state=="registered" then "healthy"
		elif .sim_state=="ready" and .sim_inserted==true and .cellular_state=="unregistered" then "offline"
		else "hold" end' 2>/dev/null
}
save_state() {
	printf '%s %s %s %s %s\n' "$streak" "$attempts" "$after" "$healthy" "$last" >"$STATE.new" &&
	mv "$STATE.new" "$STATE"
}
load_state() {
	streak=0 attempts=0 after=0 healthy=0 last=hold
	[ -r "$STATE" ] || return 0
	read -r streak attempts after healthy last <"$STATE" || return 1
	for field in "$streak" "$attempts" "$after" "$healthy"; do
		case "$field" in ''|*[!0-9]*) return 1 ;; esac
	done
	case "$last" in healthy|hold|offline|service) ;; *) return 1 ;; esac
}
observe() {
	# Both service and modem failures consume the SAME budget. A brief
	# successful response must not clear a recurring outage.
	case "$1" in
	healthy)
		streak=0 last=healthy
		[ "$healthy" -ge 3 ] || healthy=$((healthy+1))
		if [ "$healthy" -ge 3 ]; then attempts=0 after=0; fi ;;
	service|offline)
		healthy=0
		[ "$last" = "$1" ] || streak=0
		last=$1
		[ "$streak" -ge 3 ] || streak=$((streak+1)) ;;
	*) healthy=0 streak=0 last=hold ;;
	esac
}
take_attempt() {
	[ "$streak" -ge 3 ] && [ "$attempts" -lt 3 ] && [ "$now" -ge "$after" ] || return 1
	attempts=$((attempts+1))
	case "$attempts" in 1) wait_s=600 ;; 2) wait_s=1800 ;; *) wait_s=3600 ;; esac
	after=$((now+wait_s))
	streak=0
}
main_watchdog() {
	can_manage || exit 0
	now=$(cut -d. -f1 /proc/uptime)
	[ "$now" -ge 180 ] || exit 0
	exec 9>/var/run/airsim-service.flock
	# Both cron jobs start on even minutes. Queue behind the route check.
	flock -w 45 9 || exit 0
	can_manage && load_state || exit 0
	state=$(cellular) || state=service
	case "$state" in
	offline) idle || state=hold ;;
	service) if pidof DJ4G-Agent >/dev/null; then idle || state=hold; fi ;;
	esac
	observe "$state"
	save_state || exit 0
	[ "$streak" -ge 3 ] && [ "$now" -ge "$after" ] && [ "$attempts" -lt 3 ] || exit 0
	# Block new app jobs only for the actual maintenance, never on a
	# normal two-minute check. Never turn an unknown call state into idle.
	exec 8>/var/run/airsim-mode.flock
	flock -n 8 || exit 0
	can_manage || exit 0
	case "$state" in
	offline) [ "$(cellular)" = offline ] && idle && [ -x /root/modem-restart.sh ] || exit 0; action=modem ;;
	service)
		if cellular >/dev/null; then exit 0; fi
		if pidof DJ4G-Agent >/dev/null; then idle || exit 0; action=restart; else action=start; fi ;;
	*) exit 0 ;;
	esac
	take_attempt && save_state || exit 0
	echo "$(date '+%F %T') recovery=$action attempt=$attempts/3" >> "$LOG"
	case "$action" in
	modem) /root/modem-restart.sh 8>&- 9>&- >/dev/null 2>&1 ;;
	*) /etc/init.d/DJ4G-Agent "$action" 8>&- 9>&- >/dev/null 2>&1 ;;
	esac
}
main_watchdog
