#!/bin/sh
# 给本机 ~/.ssh/config 写入一台设备的连接复用配置（目录/会话管理由 OpenSSH 负责）。
# 作用：之后直接 `ssh 192.168.31.1` 或 `ssh dj4g` 时，第一次输入密码建立主连接，
# 180 秒内再次连接会复用同一条 TCP 连接，不再新建连接、不再重复认证——
# 避免设备 dropbear 对高频新建连接的拒绝（Connection reset / Permission denied）。
#
# 用法：
#   scripts/install-ssh-config.sh                 # 默认 192.168.31.1 / root
#   HOST=10.0.0.2 USER_NAME=root scripts/install-ssh-config.sh
set -eu

HOST=${HOST:-192.168.31.1}
USER_NAME=${USER_NAME:-root}
ALIAS=${ALIAS:-dj4g}
SOCK=${DJ4G_SSH_SOCK:-/tmp/.dj4g-ssh.$(id -u).sock}
CFG=${SSH_CONFIG:-$HOME/.ssh/config}
MARK_BEGIN="# >>> dj4g-agent ssh reuse >>>"
MARK_END="# <<< dj4g-agent ssh reuse <<<"

mkdir -p "$(dirname "$CFG")"
chmod 700 "$(dirname "$CFG")" 2>/dev/null || true
[ -f "$CFG" ] || : > "$CFG"
chmod 600 "$CFG"

block="$MARK_BEGIN
Host $HOST $ALIAS
    HostName $HOST
    User $USER_NAME
    ControlMaster auto
    ControlPath $SOCK
    ControlPersist 180
    ServerAliveInterval 15
    ServerAliveCountMax 3
$MARK_END"

tmp=$(mktemp)
awk -v b="$MARK_BEGIN" -v e="$MARK_END" '
  $0==b {skip=1; next}
  $0==e {skip=0; next}
  !skip {print}
' "$CFG" > "$tmp"
printf '%s\n' "$block" >> "$tmp"
mv "$tmp" "$CFG"
chmod 600 "$CFG"

echo "已写入 $CFG"
echo
echo "用法："
echo "  ssh $ALIAS                 # 第一次输密码，之后 180s 内复用连接"
echo "  ssh $HOST                  # 等价"
echo
echo "验证复用："
echo "  ssh -O check $HOST   # 主连接存在时输出 Master running"
echo "  ssh -O exit  $HOST   # 手动关闭主连接"
