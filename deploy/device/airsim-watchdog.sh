#!/bin/sh
# DJ4G-Agent 看门狗（cron 每 2 分钟）：
#   1) HTTP 健康检查失败/非 ok → 重启服务（3 次重试，开机 3 分钟内不判活）
#   2) 模组连续 3 次未注册 → 模组重启（CFUN + USB 恢复）
LOG=/root/airsim-watchdog.log
# 随行号模式（/run/suixinghao-mode 存在）下不干预。
[ -f /run/suixinghao-mode ] && exit 0
STATE=/tmp/airsim-wd-fail

# 开机 3 分钟内服务可能尚未监听 8575，cron 抢跑会误判并重启正在启动的服务。
[ "$(cut -d. -f1 /proc/uptime)" -lt 180 ] && exit 0

st=""
n_try=0
while [ "$n_try" -lt 3 ]; do
  st=$(curl -s -m 6 http://127.0.0.1:8575/api/status 2>/dev/null)
  echo "$st" | grep -q '"ok":true' && break
  n_try=$((n_try+1))
  [ "$n_try" -lt 3 ] && sleep 3
done

if [ -z "$st" ] || ! echo "$st" | grep -q '"ok":true'; then
  echo "$(date "+%H:%M:%S") health check failed after 3 tries -> restart DJ4G-Agent" >> $LOG
  /etc/init.d/DJ4G-Agent restart
  sleep 8
  exit 0
fi

# 通话中绝不重启模组
if echo "$st" | grep -q '"active":{'; then
  echo 0 > $STATE
  exit 0
fi

if echo "$st" | grep -q '"cellular_state":"registered"'; then
  echo 0 > $STATE
  exit 0
fi

n=$(cat $STATE 2>/dev/null || echo 0)
n=$((n+1))
echo $n > $STATE
echo "$(date "+%H:%M:%S") not registered (count=$n)" >> $LOG
if [ "$n" -ge 3 ]; then
  echo "$(date "+%H:%M:%S") modem not registered 3x -> modem-restart" >> $LOG
  echo 0 > $STATE
  /root/modem-restart.sh >> $LOG 2>&1
fi
