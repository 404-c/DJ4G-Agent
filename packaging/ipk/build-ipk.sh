#!/bin/sh
# 构建 DJ4G-Agent 的 OpenWrt ipk（无需 OpenWrt SDK）。
#
# 用法：
#   packaging/ipk/build-ipk.sh
# 可选环境变量：
#   VERSION=0.1.2-r55            包版本
#   ARCH_PKG=aarch64_cortex-a53 包的 Architecture 字段
#   GOARCH=arm64                交叉编译目标
#   BINARY=/path/to/DJ4G-Agent  用现成二进制，跳过编译
#   OUT=dist                    输出目录
#
# 产物：dist/dj4g-agent_<VERSION>_<ARCH_PKG>.ipk
set -eu

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
VERSION=${VERSION:-$(cat "$ROOT/VERSION")}
ARCH_PKG=${ARCH_PKG:-aarch64_cortex-a53}
GOARCH=${GOARCH:-arm64}
OUT=${OUT:-$ROOT/dist}
BINARY=${BINARY:-}
NAME=dj4g-agent
BUILD_SOURCE=local
if [ "${GITHUB_ACTIONS:-}" = true ] && [ "${GITHUB_REPOSITORY:-}" = 404-c/DJ4G-Agent ] && [ "${GITHUB_EVENT_NAME:-}" = push ] && [ "${GITHUB_REF:-}" = "refs/tags/v$VERSION" ]; then
 BUILD_SOURCE=github
fi

STAGE="$OUT/ipk-stage"
CTRL="$OUT/ipk-control"
rm -rf "$STAGE" "$CTRL"
mkdir -p "$STAGE" "$CTRL"

say() { printf '\n== %s\n' "$*"; }

say "准备文件树"
if [ -n "$BINARY" ]; then
	mkdir -p "$STAGE/usr/bin"
	cp "$BINARY" "$STAGE/usr/bin/DJ4G-Agent"
else
	mkdir -p "$STAGE/usr/bin"
	( cd "$ROOT" && GOOS=linux GOARCH="$GOARCH" CGO_ENABLED=0 \
		go build -mod=vendor -trimpath -buildvcs=false \
			-ldflags "-s -w -X airsim.local/dj4g/internal/gatewayd.version=$VERSION -X airsim.local/dj4g/internal/gatewayd.buildSource=$BUILD_SOURCE -X airsim.local/dj4g/internal/cloudagent.productVersion=$VERSION" \
			-o "$STAGE/usr/bin/DJ4G-Agent" ./cmd/airsim-integrated )
fi
chmod 755 "$STAGE/usr/bin/DJ4G-Agent"
# 固件升级可能丢失 alsa-utils（arecord/aplay）；随包携带到独立目录
# /opt/airsim/bin，避免与已安装 alsa-utils 包的文件冲突；代码优先用
# /usr/bin 下的系统版本，缺失时回退到这里。
mkdir -p "$STAGE/opt/airsim/bin"
cp "$ROOT/third_party/alsa-utils/arecord" "$STAGE/opt/airsim/bin/arecord"
cp "$ROOT/third_party/alsa-utils/aplay" "$STAGE/opt/airsim/bin/aplay"
chmod 755 "$STAGE/opt/airsim/bin/arecord" "$STAGE/opt/airsim/bin/aplay"
mkdir -p "$STAGE/usr/libexec"
( cd "$ROOT/cmd/suixinghao-check" && GOOS=linux GOARCH="$GOARCH" CGO_ENABLED=0 \
	go build -mod=vendor -trimpath -buildvcs=false -ldflags "-s -w" -o "$STAGE/usr/libexec/airsim-vendor-check" . )
chmod 755 "$STAGE/usr/libexec/airsim-vendor-check"
mkdir -p "$STAGE/usr/share/dj4g-agent/licenses"
cp "$ROOT/cmd/suixinghao-check/vendor/gopkg.in/yaml.v3/NOTICE" "$STAGE/usr/share/dj4g-agent/licenses/NOTICE.yaml"
cp "$ROOT/cmd/suixinghao-check/LICENSE.suixinghao" "$STAGE/usr/share/dj4g-agent/licenses/"
cp "$ROOT/cmd/suixinghao-check/vendor/gopkg.in/yaml.v3/LICENSE" "$STAGE/usr/share/dj4g-agent/licenses/LICENSE.yaml"
printf '%s\n' "$VERSION" > "$STAGE/usr/libexec/airsim-agent.version"
md5sum "$STAGE/usr/bin/DJ4G-Agent" | cut -d' ' -f1 > "$STAGE/usr/libexec/airsim-agent.md5"

# init + 配置
mkdir -p "$STAGE/etc/init.d" "$STAGE/etc/airsim"
cp "$ROOT/packaging/ipk/files/etc/init.d/DJ4G-Agent" "$STAGE/etc/init.d/DJ4G-Agent"
cp "$ROOT/packaging/ipk/files/etc/airsim/agent.env" "$STAGE/etc/airsim/agent.env"
chmod 755 "$STAGE/etc/init.d/DJ4G-Agent"
chmod 644 "$STAGE/etc/airsim/agent.env"

# 可选的网页通话服务只监听本机 Unix 套接字。站点来源由管理员配置。
( cd "$ROOT" && GOOS=linux GOARCH="$GOARCH" CGO_ENABLED=0 \
	go build -mod=vendor -trimpath -buildvcs=false -ldflags "-s -w" \
		-o "$STAGE/usr/bin/airsim-webphone" ./cmd/airsim-webphone )
cp "$ROOT/deploy/webphone/airsim-webphone.init" "$STAGE/etc/init.d/airsim-webphone"
chmod 755 "$STAGE/usr/bin/airsim-webphone" "$STAGE/etc/init.d/airsim-webphone"
# 模板放在包的共享目录，避免覆盖用户已在使用的站点配置。
cp "$ROOT/deploy/webphone/airsim-webphone.locations" "$STAGE/usr/share/dj4g-agent/airsim-webphone.locations"
chmod 644 "$STAGE/usr/share/dj4g-agent/airsim-webphone.locations"

# LuCI
mkdir -p "$STAGE/www/luci-static/resources/view" \
	"$STAGE/usr/share/luci/menu.d" \
	"$STAGE/usr/share/rpcd/acl.d" \
	"$STAGE/usr/libexec/rpcd"
cp -R "$ROOT/packaging/openwrt/root/www/luci-static/resources/view/airsim" \
	"$STAGE/www/luci-static/resources/view/"
cp "$ROOT/packaging/openwrt/root/usr/share/luci/menu.d/luci-app-airsim.json" \
	"$STAGE/usr/share/luci/menu.d/luci-app-airsim.json"
cp "$ROOT/packaging/openwrt/root/usr/share/rpcd/acl.d/luci-app-airsim.json" \
	"$STAGE/usr/share/rpcd/acl.d/luci-app-airsim.json"
cp "$ROOT/packaging/openwrt/root/usr/libexec/rpcd/airsim" \
	"$STAGE/usr/libexec/rpcd/airsim"
chmod 755 "$STAGE/usr/libexec/rpcd/airsim"
cp "$ROOT/packaging/openwrt/root/usr/libexec/airsim-mode" \
	"$STAGE/usr/libexec/airsim-mode"
chmod 755 "$STAGE/usr/libexec/airsim-mode"
mkdir -p "$STAGE/etc/init.d"
cp "$ROOT/packaging/openwrt/root/etc/init.d/airsim-mode-boot" \
	"$STAGE/etc/init.d/airsim-mode-boot"
chmod 755 "$STAGE/etc/init.d/airsim-mode-boot"
cp "$ROOT/packaging/openwrt/root/etc/init.d/airsim-integrity" \
	"$STAGE/etc/init.d/airsim-integrity"
chmod 755 "$STAGE/etc/init.d/airsim-integrity"
find "$STAGE/www" -type f -name '*.js' -exec chmod 644 {} +
find "$STAGE/www" -type f -name '*.css' -exec chmod 644 {} +

# QDC507 助手
mkdir -p "$STAGE/opt/qdc507-tools"
cp -R "$ROOT/third_party/qdc507-tools/." "$STAGE/opt/qdc507-tools/"
chmod 755 "$STAGE/opt/qdc507-tools/bin/qdc507pcm" \
	"$STAGE/opt/qdc507-tools/bin/route.sh" \
	"$STAGE/opt/qdc507-tools/usb-audio/pcm" \
	"$STAGE/opt/qdc507-tools/usb-audio/arecord" \
	"$STAGE/opt/qdc507-tools/adb-wrapper.sh" \
	"$STAGE/opt/qdc507-tools/assets/mavo-pcm-bridge.armv7" 2>/dev/null || true
chmod 755 "$STAGE/opt/qdc507-tools/scripts/"*.sh
chmod 644 "$STAGE/opt/qdc507-tools/assets/"*.ko 2>/dev/null || true

say "写 control"
cat > "$CTRL/control" <<EOF
Package: $NAME
Version: $VERSION
Depends: libc, luci-base, rpcd, ca-bundle, bash, adb, alsa-lib, curl, jq, flock
Section: utils
Priority: optional
Architecture: $ARCH_PKG
Installed-Size: $(du -sk "$STAGE" | cut -f1)
Maintainer: DJ4G-Agent contributors
Description: DJ4G-Agent - AirSIM telephony gateway for OpenWrt + DJI 4G module
EOF
cat > "$CTRL/preinst" <<'EOF'
#!/bin/sh
[ -n "${IPKG_INSTROOT:-}" ] && exit 0
# 安装/升级期间暂停完整性守护，避免它把正在替换的二进制/元数据当成外部覆盖。
touch /tmp/airsim-integrity.pause
exit 0
EOF
cat > "$CTRL/postinst" <<'EOF'
#!/bin/sh
[ -n "${IPKG_INSTROOT:-}" ] && exit 0
trap 'rm -f /tmp/airsim-integrity.pause' EXIT
# 原厂路由/adb 工具依赖 /usr/libexec/hideck/adb；固件升级可能丢失，补一个软链。
mkdir -p /usr/libexec/hideck
[ -e /usr/libexec/hideck/adb ] || ln -sf /usr/bin/adb /usr/libexec/hideck/adb
/etc/init.d/DJ4G-Agent enable 2>/dev/null
/etc/init.d/airsim-mode-boot enable 2>/dev/null
/etc/init.d/airsim-integrity enable 2>/dev/null
/etc/init.d/airsim-integrity restart 2>/dev/null
rm -f /tmp/airsim-integrity.pause
# 保存多份包内二进制：外部项目/手工 push 覆盖 /usr/bin 时，看门狗用它恢复。
cp /usr/bin/DJ4G-Agent /usr/libexec/airsim-agent.bin 2>/dev/null && chmod 700 /usr/libexec/airsim-agent.bin
mkdir -p /opt/airsim/data
cp /usr/bin/DJ4G-Agent /opt/airsim/data/.airsim-agent.bin 2>/dev/null && chmod 700 /opt/airsim/data/.airsim-agent.bin
cp /usr/libexec/airsim-agent.md5 /opt/airsim/data/.airsim-agent.md5 2>/dev/null
cp /usr/libexec/airsim-agent.version /opt/airsim/data/.airsim-agent.version 2>/dev/null
/etc/init.d/rpcd reload 2>/dev/null || /etc/init.d/rpcd restart 2>/dev/null
/etc/init.d/DJ4G-Agent restart 2>/dev/null
if [ -s /etc/airsim/webphone-origin ] && /etc/init.d/airsim-webphone enabled 2>/dev/null; then
	/etc/init.d/airsim-webphone restart || echo "Please check airsim-webphone configuration" >&2
fi
exit 0
EOF
cat > "$CTRL/prerm" <<'EOF'
#!/bin/sh
[ -n "${IPKG_INSTROOT:-}" ] && exit 0
touch /tmp/airsim-integrity.pause
/etc/init.d/airsim-webphone stop 2>/dev/null
if [ "$1" != upgrade ] && [ "${PKG_UPGRADE:-0}" != 1 ]; then
	/etc/init.d/airsim-webphone disable 2>/dev/null
fi
/etc/init.d/DJ4G-Agent stop 2>/dev/null
/etc/init.d/DJ4G-Agent disable 2>/dev/null
exit 0
EOF
printf '/etc/airsim/agent.env\n' > "$CTRL/conffiles"
chmod 755 "$CTRL/preinst" "$CTRL/postinst" "$CTRL/prerm"
chmod 644 "$CTRL/control" "$CTRL/conffiles"

say "打包"
# 固定三层归档的属主，避免把构建机用户名写进发布包。
pack_ipk_tar() {
	COPYFILE_DISABLE=1 tar --no-xattrs --numeric-owner --owner=0 --group=0 -czf "$@"
}
( cd "$STAGE" && pack_ipk_tar "$OUT/data.tar.gz" . )
( cd "$CTRL" && pack_ipk_tar "$OUT/control.tar.gz" . )
printf '2.0\n' > "$OUT/debian-binary"

# 参考设备（iStoreOS/QWRT 的 opkg）接受的容器是 gzip tar：
# ./debian-binary + ./control.tar.gz + ./data.tar.gz（不是 ar 归档）。
OUTER="$OUT/ipk-outer"
rm -rf "$OUTER"; mkdir -p "$OUTER"
cp "$OUT/debian-binary" "$OUT/control.tar.gz" "$OUT/data.tar.gz" "$OUTER/"
IPK="$OUT/${NAME}_${VERSION}_${ARCH_PKG}.ipk"
( cd "$OUTER" && pack_ipk_tar "$IPK" ./debian-binary ./control.tar.gz ./data.tar.gz )
echo
echo "完成：$IPK"
echo "安装：scp 到设备后 opkg install $(basename "$IPK")"
