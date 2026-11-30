#!/bin/sh
# 重启集成版 DJ4G-Agent（当前架构：单进程包含网关/agent/TLS/录音/云端/推送/守护）
/etc/init.d/DJ4G-Agent restart
sleep 6
echo "pid=$(pidof DJ4G-Agent)"
netstat -tln 2>/dev/null | grep -E ":(7577|8575|8576|8580|8581|8582|8593|8598|8681|8682|9543|9544|9545|19446) " | awk "{print \$4}" | sort
