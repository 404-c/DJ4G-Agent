#!/bin/sh
# 打开到设备的交互式 shell（或执行一条命令），复用同一条 SSH 连接。
# 用法：
#   ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/ssh-shell.sh
#   ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/ssh-shell.sh 'uptime'
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
ROUTER=${ROUTER:-root@192.168.31.1}
export ROUTER
. "$ROOT/scripts/ssh-lib.sh"
dj4g_ssh_setup
if [ $# -gt 0 ]; then
	exec $SSH -t "$ROUTER" "$@"
fi
exec $SSH -t "$ROUTER"
