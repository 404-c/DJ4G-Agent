#!/bin/sh
# 安装 QDC507 语音路由助手到默认路径（或指定前缀）。
# 用法：scripts/install-qdc507-tools.sh [root_prefix]
set -eu

PREFIX=${1:-}
SRC=$(cd "$(dirname "$0")/.." && pwd)/third_party/qdc507-tools
TOOLS="$PREFIX/opt/qdc507pcm"
NATIVE="$PREFIX/root/suixinghao/native"

[ -d "$SRC" ] || { echo "missing $SRC" >&2; exit 1; }

echo "== 校验哈希"
( cd "$SRC" && sha256sum -c SHA256SUMS ) || { echo "哈希不一致，停止安装" >&2; exit 1; }

echo "== 安装到 $PREFIX"
mkdir -p "$TOOLS/bin" "$NATIVE/usb-audio" "$NATIVE/scripts" "$NATIVE/assets"

cp "$SRC/bin/qdc507pcm" "$TOOLS/bin/qdc507pcm"
cp "$SRC/bin/route.sh" "$TOOLS/bin/route.sh"
chmod 755 "$TOOLS/bin/qdc507pcm" "$TOOLS/bin/route.sh"

cp "$SRC/usb-audio/pcm" "$NATIVE/usb-audio/pcm"
cp "$SRC/usb-audio/arecord" "$NATIVE/usb-audio/arecord"
chmod 755 "$NATIVE/usb-audio/pcm" "$NATIVE/usb-audio/arecord"
ln -sf arecord "$NATIVE/usb-audio/aplay"

cp "$SRC/scripts/"*.sh "$SRC/scripts/module-voice.SHA256SUMS" "$NATIVE/scripts/"
chmod 700 "$NATIVE/scripts/"*.sh

cp "$SRC/assets/qdc507_aprv3.ko" "$SRC/assets/qdc507_voice.ko" \
   "$SRC/assets/mavo-pcm-bridge.armv7" "$NATIVE/assets/"
chmod 755 "$NATIVE/assets/mavo-pcm-bridge.armv7"
chmod 644 "$NATIVE/assets/"*.ko

cp "$SRC/adb-wrapper.sh" "$NATIVE/adb-wrapper.sh"
chmod 755 "$NATIVE/adb-wrapper.sh"

echo "== 完成"
echo "host 工具: $TOOLS"
echo "模组助手: $NATIVE"
echo "提示: 若路径不同，用 AIRSIM_QDC507_PCM / AIRSIM_USB_PCM / AIRSIM_MODULE_ROUTE / AIRSIM_NATIVE_DIR 覆盖"
