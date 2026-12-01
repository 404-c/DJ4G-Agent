#!/bin/sh
# 供其它脚本 source 的 SSH 公共参数与重试封装。
#
# 目的：复用同一条 SSH 连接（ControlMaster/ControlPersist），避免短时间内
# 打开大量连接把设备的 dropbear 打到短暂限速（表现为 Connection reset /
# Permission denied，约 1 分钟后恢复）。
#
# 用法：
#   ROUTER=root@192.168.31.1 ROUTER_PASS='***' . scripts/ssh-lib.sh
#   dj4g_ssh 'uptime'
#   dj4g_scp ./file "$ROUTER:/tmp/file"

: "${ROUTER:?请设置 ROUTER=root@<设备IP>}"
SSH_PORT=${SSH_PORT:-22}
DJ4G_SSH_SOCK=${DJ4G_SSH_SOCK:-/tmp/.dj4g-ssh.$(id -u).sock}
DJ4G_SSH_OPTS="-p $SSH_PORT -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
-o ConnectTimeout=15 -o ServerAliveInterval=15 -o ControlMaster=auto \
-o ControlPath=$DJ4G_SSH_SOCK -o ControlPersist=180"
SCP_OPTS="-O -P $SSH_PORT -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
-o ControlMaster=auto -o ControlPath=$DJ4G_SSH_SOCK -o ControlPersist=180"

SSH="ssh $DJ4G_SSH_OPTS"
SCP="scp $SCP_OPTS"
if [ -n "${ROUTER_PASS:-}" ]; then
	command -v sshpass >/dev/null 2>&1 || { echo "需要 sshpass（或改用 SSH 密钥）" >&2; exit 1; }
	export SSHPASS="$ROUTER_PASS"
	SSH="sshpass -e $SSH"
	SCP="sshpass -e $SCP"
fi

# _dj4g_retry <描述> <命令...>：只对连接类错误重试（指数退避）。
_dj4g_retry() {
	desc=$1
	shift
	tries=${DJ4G_SSH_TRIES:-3}
	delay=${DJ4G_SSH_DELAY:-5}
	i=1
	while :; do
		out=$("$@" 2>&1) && { printf '%s\n' "$out"; return 0; }
		rc=$?
		case "$out" in
		*"Connection reset"*|*"Connection refused"*|*"Permission denied"*|*"Connection timed out"*|*"kex_exchange_identification"*)
			[ "$i" -ge "$tries" ] && { printf '%s\n' "$out" >&2; return "$rc"; }
			echo "SSH 失败（$desc，第 $i/$tries 次）：${out##*$'\n'} ；${delay}s 后重试" >&2
			sleep "$delay"
			i=$((i + 1))
			delay=$((delay * 2))
			;;
		*)
			printf '%s\n' "$out" >&2
			return "$rc"
			;;
		esac
	done
}

# 建立/复用主连接；socket 失效时清掉重来。
dj4g_ssh_setup() {
	if [ -S "$DJ4G_SSH_SOCK" ] && ! $SSH -O check "$ROUTER" >/dev/null 2>&1; then
		rm -f "$DJ4G_SSH_SOCK"
	fi
	_dj4g_retry "建立连接" $SSH -o BatchMode=no "$ROUTER" true >/dev/null
}

# 在设备上执行命令（自动重试）。
dj4g_ssh() {
	_dj4g_retry "ssh $*" $SSH "$ROUTER" "$@"
}

# 传文件（自动重试）。
dj4g_scp() {
	_dj4g_retry "scp $*" $SCP "$@"
}

# 关闭主连接（一般不用调；ControlPersist 会在 180s 空闲后自动关闭，
# 并发脚本共享同一个 master 时不要互相关闭）。
dj4g_ssh_close() {
	$SSH -O exit "$ROUTER" >/dev/null 2>&1 || true
	rm -f "$DJ4G_SSH_SOCK"
}
