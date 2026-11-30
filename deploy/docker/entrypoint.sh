#!/bin/sh
# 容器入口：把助手工具摆到 Agent 预期的路径，然后启动 Agent。
set -eu

DATA_DIR=${AIRSIM_DATA_DIR:-/opt/airsim/data}
INTERFACE=${AIRSIM_INTERFACE:-eth0}
DL_GAIN=${AIRSIM_DOWNLINK_GAIN_DB:-0}
UL_GAIN=${AIRSIM_UPLINK_GAIN_DB:-8}
NATIVE=${AIRSIM_NATIVE_DIR:-/root/suixinghao/native}

mkdir -p "$DATA_DIR" /opt/airsim/recordings /root/dj4g

# 助手默认安装位置（与设备上的路径一致）；用环境变量可覆盖。
if [ ! -e /opt/qdc507pcm/bin/qdc507pcm ] && [ -d /opt/qdc507-tools/bin ]; then
  mkdir -p /opt/qdc507pcm
  ln -sfn /opt/qdc507-tools/bin /opt/qdc507pcm/bin
fi
if [ ! -e "$NATIVE/scripts/module-route.sh" ] && [ -d /opt/qdc507-tools/scripts ]; then
  mkdir -p /root/suixinghao
  ln -sfn /opt/qdc507-tools "$NATIVE"
fi

# adb 选择：优先显式配置，其次 hideck 定制版，最后系统 adb。
if [ -z "${AIRSIM_ADB:-}" ]; then
  if [ -x /usr/libexec/hideck/adb ]; then
    export AIRSIM_ADB=/usr/libexec/hideck/adb
  else
    export AIRSIM_ADB=/usr/bin/adb
  fi
fi

echo "dj4g-agent: iface=$INTERFACE data=$DATA_DIR adb=$AIRSIM_ADB profile=$AIRSIM_PROFILE"
exec /usr/local/bin/DJ4G-Agent \
  --interface "$INTERFACE" \
  --data "$DATA_DIR" \
  --pcm-downlink-gain-db "$DL_GAIN" \
  --pcm-uplink-gain-db "$UL_GAIN" \
  "$@"
