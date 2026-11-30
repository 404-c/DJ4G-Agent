#!/bin/sh
# 切回 AirSIM 模式：停随行号 + hideck，启动 DJ4G-Agent。
# 用法: /root/switch-to-airsim.sh
set -e

echo "== 1) 停止随行号容器 =="
/etc/init.d/suixinghao stop 2>/dev/null || true
/etc/init.d/suixinghao disable 2>/dev/null || true
docker compose -f /root/suixinghao/docker-compose.yml down --remove-orphans 2>/dev/null || true

echo "== 2) 停止 hideck =="
/etc/init.d/hideck-native stop 2>/dev/null || true
/etc/init.d/hideck-native disable 2>/dev/null || true
sleep 2

echo "== 3) 恢复 AirSIM 看门狗 =="
rm -f /run/suixinghao-mode

echo "== 4) 启动 DJ4G-Agent =="
/etc/init.d/DJ4G-Agent enable 2>/dev/null || true
/etc/init.d/DJ4G-Agent start
sleep 8

echo "== 状态 =="
pidof DJ4G-Agent >/dev/null && echo "DJ4G-Agent pid=$(pidof DJ4G-Agent)" || echo "!! DJ4G-Agent 未运行"
curl -s -m 6 http://127.0.0.1:8575/api/status | grep -q "\"cellular_state\":\"registered\"" && echo "蜂窝: registered" || echo "!! 蜂窝未注册"
echo "完成。App 用 AirSIM 连接。"
