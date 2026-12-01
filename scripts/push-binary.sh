#!/bin/sh
# 快速部署：只更新设备上已安装的二进制并重启（日常改代码用）。
# 通过 scripts/ssh-lib.sh 复用单条 SSH 连接，避免高频连接触发设备限速。
#
# 用法：
#   ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/push-binary.sh
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
. "$ROOT/scripts/ssh-lib.sh"

ARCH=${ARCH:-arm64}
BIN=${BINARY:-$ROOT/dist/DJ4G-Agent}

if [ -z "${BINARY:-}" ]; then
	mkdir -p "$ROOT/dist"
	GOOS=linux GOARCH="$ARCH" CGO_ENABLED=0 \
		go build -mod=vendor -trimpath -buildvcs=false -ldflags "-s -w" \
		-o "$BIN" ./cmd/airsim-integrated 2>/dev/null ||
		(cd "$ROOT" && GOOS=linux GOARCH="$ARCH" CGO_ENABLED=0 \
			go build -mod=vendor -trimpath -buildvcs=false -ldflags "-s -w" \
			-o "$BIN" ./cmd/airsim-integrated)
	echo "== $BIN ($(du -h "$BIN" | cut -f1))"
fi

dj4g_ssh_setup

echo "== 上传并重启"
dj4g_scp "$BIN" "$ROUTER:/tmp/DJ4G-Agent.new"
dj4g_ssh '
	if [ -x /usr/bin/DJ4G-Agent ]; then D=/usr/bin/DJ4G-Agent; else D=/root/DJ4G-Agent; fi
	cp -f "$D" "$D.bak" 2>/dev/null || true
	cp -f /tmp/DJ4G-Agent.new "$D" && chmod 755 "$D"
	echo "installed: $D"
	/etc/init.d/DJ4G-Agent restart
	sleep 10
	curl -s -m 3 -o /dev/null -w "status=%{http_code}\n" http://127.0.0.1:7581/status
'
