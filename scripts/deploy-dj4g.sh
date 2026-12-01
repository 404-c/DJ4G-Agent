#!/bin/sh
# DJ4G-Agent 一键构建 + 部署到 OpenWrt 路由器。
#
# 必需：
#   ROUTER=root@192.168.31.1       路由器 SSH 地址
# 常用可选：
#   ROUTER_PASS=...                SSH 密码（用 sshpass；不填则用密钥/免密）
#   ARCH=arm64                     目标架构
#   SERIAL=/dev/ttyUSB3            模块 AT 串口
#   INTERFACE=br-lan               mDNS/配对使用的接口
#   DATA_DIR=/opt/airsim/data      配对/推送/凭据目录
#   TLS_CERT=... TLS_KEY=...       设备上的证书路径（公网直连用）
#   GEN_CERT_CN=<域名或IP>          没有证书时本地生成自签证书并上传
#   RELAY_TLS_CERT/RELAY_TLS_KEY    Relay 用的证书（可选）
#   RELAY_PUBLIC_URL/RELAY_OUR_HOSTS/PHONE/AUDIO_BACKEND  透传为 AIRSIM_* 环境变量
#   RUNTIME_PROFILE=android-avf   云端 agent 运行配置（默认 android-avf）
#   SAMSUNG_PCM=<主机>:8582     云端语音后端 PCM 地址（默认取 ROUTER 的主机部分 + :8582）
#   VERSION=0.1.2-r6               注入 /status 的插件版本（默认 dev）
#   BINARY=/path/to/DJ4G-Agent     跳过构建，直接部署现成二进制
#   SSH_PORT=22
#
# 用法：
#   sudo ROUTER=root@192.168.31.1 ROUTER_PASS='***' GEN_CERT_CN=192.168.31.1 \
#        scripts/deploy-dj4g.sh
#
set -eu

: "${ROUTER:?set ROUTER=root@<路由器IP>}"
ARCH=${ARCH:-arm64}
SERIAL=${SERIAL:-/dev/ttyUSB3}
INTERFACE=${INTERFACE:-br-lan}
DATA_DIR=${DATA_DIR:-/opt/airsim/data}
SSH_PORT=${SSH_PORT:-22}

ROOT=$(cd "$(dirname "$0")/.." && pwd)
SSH_OPTS="-p $SSH_PORT -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=15"
SSH="ssh $SSH_OPTS"
SCP="scp -O -P $SSH_PORT -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
if [ -n "${ROUTER_PASS:-}" ]; then
	command -v sshpass >/dev/null 2>&1 || { echo "需要 sshpass（或改用 SSH 密钥）" >&2; exit 1; }
	export SSHPASS="$ROUTER_PASS"
	SSH="sshpass -e ssh $SSH_OPTS"
	SCP="sshpass -e scp -O -P $SSH_PORT -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
fi

say() { printf '\n== %s\n' "$*"; }
run() { "$@"; }

if [ -z "${TLS_CERT:-}" ] && [ -z "${GEN_CERT_CN:-}" ]; then
	echo "必须提供证书：TLS_CERT/TLS_KEY（设备上已有），或 GEN_CERT_CN=<域名/IP> 生成自签证书。" >&2
	echo "否则 TLS 前端会因找不到证书而启动失败。" >&2
	exit 1
fi

say "检查 SSH：$ROUTER"
$SSH "$ROUTER" true

say "构建（linux/$ARCH）"
BIN=${BINARY:-$ROOT/deploy/openwrt/DJ4G-Agent.build}
if [ -z "${BINARY:-}" ]; then
	( cd "$ROOT" && GOOS=linux GOARCH="$ARCH" CGO_ENABLED=0 \
		go build -mod=vendor -trimpath -buildvcs=false \
			-ldflags "-s -w -X airsim.local/dj4g/internal/gatewayd.version=${VERSION:-dev}" \
			-o "$BIN" ./cmd/airsim-integrated )
fi

EXTRA_ENV="AIRSIM_RUNTIME_PROFILE=${RUNTIME_PROFILE:-android-avf}"
HOST_ONLY=${ROUTER#*@}; HOST_ONLY=${HOST_ONLY%%:*}
EXTRA_ENV="$EXTRA_ENV AIRSIM_SAMSUNG_PCM_ADDRESS=${SAMSUNG_PCM:-$HOST_ONLY:8582}"
if [ -n "${TLS_CERT:-}" ] && [ -n "${TLS_KEY:-}" ]; then
	EXTRA_ENV="$EXTRA_ENV AIRSIM_TLS_CERT=$TLS_CERT AIRSIM_TLS_KEY=$TLS_KEY"
fi
if [ -n "${GEN_CERT_CN:-}" ] && [ -z "${TLS_CERT:-}" ]; then
	command -v openssl >/dev/null 2>&1 || { echo "需要 openssl 生成自签证书" >&2; exit 1; }
	say "生成本地自签证书（CN=$GEN_CERT_CN）"
	tmp=$(mktemp -d)
	openssl req -x509 -newkey rsa:2048 -nodes -days 825 -subj "/CN=$GEN_CERT_CN" \
		-keyout "$tmp/key.pem" -out "$tmp/cert.pem" >/dev/null 2>&1
	$SCP "$tmp/cert.pem" "$ROUTER:/etc/ssl/acme/dj4g.crt"
	$SCP "$tmp/key.pem" "$ROUTER:/etc/ssl/acme/dj4g.key"
	rm -rf "$tmp"
	EXTRA_ENV="$EXTRA_ENV AIRSIM_TLS_CERT=/etc/ssl/acme/dj4g.crt AIRSIM_TLS_KEY=/etc/ssl/acme/dj4g.key"
fi
[ -n "${RELAY_TLS_CERT:-}" ] && EXTRA_ENV="$EXTRA_ENV AIRSIM_RELAY_TLS_CERT=$RELAY_TLS_CERT"
[ -n "${RELAY_TLS_KEY:-}" ] && EXTRA_ENV="$EXTRA_ENV AIRSIM_RELAY_TLS_KEY=$RELAY_TLS_KEY"
[ -n "${RELAY_PUBLIC_URL:-}" ] && EXTRA_ENV="$EXTRA_ENV AIRSIM_RELAY_PUBLIC_URL=$RELAY_PUBLIC_URL"
[ -n "${RELAY_OUR_HOSTS:-}" ] && EXTRA_ENV="$EXTRA_ENV AIRSIM_RELAY_OUR_HOSTS=$RELAY_OUR_HOSTS"
[ -n "${PHONE:-}" ] && EXTRA_ENV="$EXTRA_ENV AIRSIM_PHONE=$PHONE"
[ -n "${AUDIO_BACKEND:-}" ] && EXTRA_ENV="$EXTRA_ENV AIRSIM_AUDIO_BACKEND=$AUDIO_BACKEND"

say "部署 QDC507 助手到 /opt/qdc507-tools"
$SSH "$ROUTER" "mkdir -p /opt/qdc507-tools /opt/qdc507pcm /root/suixinghao"
$SCP -r "$ROOT/third_party/qdc507-tools/." "$ROUTER:/opt/qdc507-tools/"
$SSH "$ROUTER" "ln -sfn /opt/qdc507-tools/bin /opt/qdc507pcm/bin; ln -sfn /opt/qdc507-tools /root/suixinghao/native"

say "部署二进制（旧版本备份为 /root/DJ4G-Agent.bak）"
$SCP "$BIN" "$ROUTER:/tmp/DJ4G-Agent.new"
$SSH "$ROUTER" "test -f /root/DJ4G-Agent && cp -f /root/DJ4G-Agent /root/DJ4G-Agent.bak || true; cp -f /tmp/DJ4G-Agent.new /root/DJ4G-Agent; chmod 755 /root/DJ4G-Agent"

say "写入 init 脚本"
tmpl=$(mktemp)
sed -e "s#@INTERFACE@#$INTERFACE#g" \
    -e "s#@DATA_DIR@#$DATA_DIR#g" \
    -e "s#@SERIAL@#$SERIAL#g" \
    -e "s#@EXTRA_ENV@#$EXTRA_ENV#g" \
    "$ROOT/deploy/openwrt/DJ4G-Agent.init" > "$tmpl"
$SCP "$tmpl" "$ROUTER:/etc/init.d/DJ4G-Agent"
$SSH "$ROUTER" 'test -f /etc/init.d/DJ4G-Agent && cp -f /etc/init.d/DJ4G-Agent /etc/init.d/DJ4G-Agent.bak || true; chmod 755 /etc/init.d/DJ4G-Agent; /etc/init.d/DJ4G-Agent enable; /etc/init.d/DJ4G-Agent restart'
rm -f "$tmpl"

say "等待服务启动并检查"
sleep 12
$SSH "$ROUTER" 'curl -s -m 3 -o /dev/null -w "status=%{http_code}\n" http://127.0.0.1:7581/status; logread | grep -E "voice server listening|airsim-tls: HTTPS :9544|guard started" | tail -3' 

cat <<'TIP'

== 完成
- 下一步：AirSIM 里填路由器地址（局域网 8581 / 公网 9544），在 LuCI 或配对接口生成配对码；
- 如果 status 不是 200：先看 /etc/init.d/DJ4G-Agent 的 env 是否缺少证书路径（公网直连必须有 AIRSIM_TLS_CERT/KEY）；
- 回退：cp /root/DJ4G-Agent.bak /root/DJ4G-Agent && /etc/init.d/DJ4G-Agent restart
TIP
