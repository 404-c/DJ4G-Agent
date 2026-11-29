#!/bin/sh
# 把仓库里的 AirSIM LuCI 面板安装到设备（DJ4G-Agent 集成版适配）。
#
#   scripts/install-luci-panel.sh root@192.168.31.1
#
# 只复制面板文件并重启 rpcd；不改防火墙、不新增端口、不重启 DJ4G-Agent。
set -eu
TARGET=${1:?usage: install-luci-panel.sh root@HOST}
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
SRC="$ROOT/packaging/openwrt/root"

ssh "$TARGET" 'mkdir -p /www/luci-static/resources/view/airsim /usr/share/luci/menu.d /usr/share/rpcd/acl.d'
scp "$SRC"/www/luci-static/resources/view/airsim/*.js "$SRC"/www/luci-static/resources/view/airsim/*.css \
	"$TARGET":/www/luci-static/resources/view/airsim/
scp "$SRC"/usr/share/luci/menu.d/luci-app-airsim.json "$TARGET":/usr/share/luci/menu.d/
scp "$SRC"/usr/share/rpcd/acl.d/luci-app-airsim.json "$TARGET":/usr/share/rpcd/acl.d/
scp "$SRC"/usr/libexec/rpcd/airsim "$SRC"/usr/libexec/rpcd/mu300dash "$TARGET":/usr/libexec/rpcd/
ssh "$TARGET" 'chmod 755 /usr/libexec/rpcd/airsim /usr/libexec/rpcd/mu300dash; rm -rf /tmp/luci-indexcache /tmp/luci-modulecache; /etc/init.d/rpcd restart; sleep 1; ubus -v list airsim | head -3'
echo "installed. open https://<router>/cgi-bin/luci/admin/services/airsim"
