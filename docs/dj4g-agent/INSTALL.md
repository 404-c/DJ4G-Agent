# 安装与配置（OpenWrt + 大疆 4G 模块）

本文以本次验证设备 **Xiaomi BE10000（Wi-Fi 7，ipq95xx，iStoreOS/QWRT 25.12.2，内核 5.4.213，aarch64）** 为参考写；
其他硬件请同时阅读上游仓库的 `HARDWARE_ADAPTATION.md`：能上网、能识别 USB 声卡都不等于能通话，信令、音频、VoLTE 要分别验证。

> 操作前先结束通话与短信任务，备份现有配置和可回退的软件包。安装、拨号、短信、录音都需要设备所有者的授权。

## 0. 前置条件

- OpenWrt 24.10+（`opkg` 或 `apk` 均可），root SSH；
- **大疆 4G 模块**（DJI Cellular）已 USB 枚举：出现 AT 串口（如 `/dev/ttyUSB3`）与 USB 音频声卡（通常是 card 0 `Baiwang`；Agent 内部的音频设备名是 `qdc507-usb-pcm`，不是声卡名）；
- 模块所在卡已开通 VoLTE，且路由器上能通过 QMI/AT 发起呼叫；
- iPhone 安装 **AirSIM 0.9.8 build 200**（本次验证的版本；其他版本未验证）；
- 可选：域名 + 证书（公网 TLS）、自建 Relay（无公网 IP 时）。

先在 SSH 里确认三件事：

```sh
# 1) 串口
ls -l /dev/ttyUSB* /dev/ttyACM* 2>/dev/null
# 2) USB 声卡
arecord -l 2>/dev/null; aplay -l 2>/dev/null
# 3) QMI/AT 是否可用（按你的平台工具名调整）
which atcmd qmicli sms 2>/dev/null
```

## 1. 安装 Agent

### 方式 A：ipk 包（推荐）

本仓库在 [Releases](https://github.com/404-c/DJ4G-Agent/releases) 发布 ipk（arm64）：

```sh
wget -O /tmp/dj4g-agent.ipk https://github.com/404-c/DJ4G-Agent/releases/latest/download/dj4g-agent_0.1.2-r30_aarch64_cortex-a53.ipk
opkg install /tmp/dj4g-agent.ipk
```

首次安装不需要证书：包默认 `AIRSIM_TLS_OPTIONAL=1`，只跑局域网；不需要云端时 Relay 自动关闭。
已在本参考设备实测：`opkg install` 成功，postinst 自动 enable+start，`/status` 返回 200；
如果设备上已有自定义 `/etc/airsim/agent.env`，会保留原文件，包内默认值落在 `agent.env-opkg`。

> 注意：上游 [AirSIM for MU300](https://github.com/kai-wu-cortex/airsim-mu300) 的 APK 是针对 **U30 Air** 的，
> **不要直接装到 Xiaomi BE10000 等其它机型**（音频扩展/内核钩子不匹配）。

1. 从对应发布页下载 `luci-app-airsim-*.apk`（或 `.ipk`）与校验清单，核对公钥与哈希；
2. LuCI → 系统 → 软件包 → 上传安装，或 SSH `apk add --allow-untrusted ./xxx.apk`；
3. 发布包的安装钩子会检查音频扩展/内核匹配；不匹配会停止准备，**不要忽略提示**（自己构建的二进制没有这一步）；
4. 完成后 LuCI 出现 **服务 → AirSIM**。

### 方式 B：一键脚本（最快）

在仓库根目录：

```sh
ROUTER=root@<路由器IP> ROUTER_PASS='<密码>' GEN_CERT_CN=<域名或IP> scripts/deploy-dj4g.sh
```

脚本会编译、上传助手与二进制、写 init、重启并检查 `/status`。参数见脚本头部注释。

### 方式 C：手动部署二进制

适合自己交叉编译（见 [BUILD.md](BUILD.md)）或调试：

```sh
# 本机
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=vendor -trimpath -buildvcs=false -ldflags "-s -w" \
  -o /tmp/DJ4G-Agent ./cmd/airsim-integrated

# 传到路由器
scp /tmp/DJ4G-Agent root@<router>:/tmp/DJ4G-Agent

# 路由器上
cp /tmp/DJ4G-Agent /root/DJ4G-Agent && chmod 755 /root/DJ4G-Agent
/etc/init.d/DJ4G-Agent restart   # 需先放好下面的 init 脚本
```


公网直连 / Relay 需要时，在同一个 `procd_set_param env` 里再加（按实际域名替换）：

```
AIRSIM_TLS_CERT=/etc/ssl/acme/<域名>.fullchain.crt
AIRSIM_TLS_KEY=/etc/ssl/acme/<域名>.key
AIRSIM_RELAY_TLS_CERT=/etc/acme/<域名>_ecc/fullchain.cer
AIRSIM_RELAY_TLS_KEY=/etc/acme/<域名>_ecc/<域名>.key
AIRSIM_RELAY_PUBLIC_URL=https://<域名>:19446
AIRSIM_RELAY_OUR_HOSTS=<域名>
```

不配这几项时，TLS 前端会使用代码里的示例域名证书路径并启动失败（日志 `certificate: stat ...`），
所以公网直连部署必须显式指定。

`/etc/init.d/DJ4G-Agent` 示例（按实际串口/端口/音频地址修改；最后两行 `AIRSIM_RUNTIME_PROFILE` / `AIRSIM_SAMSUNG_PCM_ADDRESS` 只在平台需要云端 agent 或 Android 侧语音后端时保留，纯本机模块部署可去掉）：

```sh
#!/bin/sh /etc/rc.common
START=90
USE_PROCD=1
start_service() {
  [ -f /etc/airsim/pcm-gain.conf ] && . /etc/airsim/pcm-gain.conf
  AIRSIM_DOWNLINK_GAIN_DB=${AIRSIM_DOWNLINK_GAIN_DB:-0}
  AIRSIM_UPLINK_GAIN_DB=${AIRSIM_UPLINK_GAIN_DB:-8}
  procd_open_instance
  procd_set_param command /root/DJ4G-Agent --interface br-lan --data /opt/airsim/data \
    --pcm-downlink-gain-db "$AIRSIM_DOWNLINK_GAIN_DB" --pcm-uplink-gain-db "$AIRSIM_UPLINK_GAIN_DB"
  procd_set_param env \
    AIRSIM_PROFILE=qdc507 \
    AIRSIM_QDC507_UAC=1 \
    AIRSIM_BIND_PORTS=8580,8681,8682 \
    AIRSIM_DATA_DIR=/opt/airsim/data \
    AIRSIM_AGENT_SERIAL=/dev/ttyUSB3 \
    AIRSIM_AT_PORT=/dev/null \
    AIRSIM_RUNTIME_PROFILE=android-avf \
    AIRSIM_SAMSUNG_PCM_ADDRESS=192.168.31.1:8582
  procd_set_param respawn 3600 5 5
  procd_set_param stdout 1
  procd_set_param stderr 1
  procd_close_instance
}
```

启动后确认：

```sh
curl -s http://127.0.0.1:7581/status | head -c 300
logread | grep -E "airsim|DJ4G" | tail -20
```

看到 `voice server listening on 127.0.0.1:8575`、`airsim-tls: HTTPS :9544 -> ...` 即表示主要服务起来了。

## 2. 配置

LuCI → **服务 → AirSIM**：

| 项 | 说明 |
| --- | --- |
| 模块串口 / AT 工具 | AT 口路径，或平台自带的 AT 工具 |
| 音频设备 | USB UAC 的采集/播放名，8 kHz 单声道 |
| 通话音量 | 下行（我听对方）/ 上行（对方听我），0～12 dB，默认 0/8 |
| 配对 | 生成六位配对码、查看已配对设备与指纹、移除设备 |
| 公网直连 | 证书路径、9543/9544/9545 是否启用 |
| 云端 | Relay 地址、设备 ID/密钥、媒体缓冲策略 |
| 音频后端 | 默认（厂商 adb/DSP 路由）；实验性「纯 UAC」用 `AIRSIM_AUDIO_BACKEND=uac` |
| 录音 | 开关、保留天数 |

配置文件位置：`/etc/config/airsim`（UCI）与 `/etc/airsim/`（PCM 增益等）。

## 3. 自动探测（换设备/换网段不用改代码）

启动时自动确定下面这些，日志里能看到结果：

| 项 | 规则 | 日志 |
| --- | --- | --- |
| 局域网 IP | `AIRSIM_LAN_IP` → `--interface`（默认 `br-lan`）的 IPv4 → 第一个非回环 IPv4 | `lan-ip: 192.168.x.x (br-lan)` |
| TLS 证书 | 未设 `AIRSIM_TLS_CERT` 时依次找 `/etc/ssl/acme/*.fullchain.crt`、`*.crt`、`/etc/acme/*/fullchain.cer` 及匹配私钥；找不到且 `AIRSIM_TLS_OPTIONAL=1` 就只跑局域网 | `tls: using certificate ...` 或 `tls: no certificate found` |
| 云端 Relay | 有证书且存在 `push.json`/`relay-upstream`（或设了 `AIRSIM_RELAY_UPSTREAM`）才启动；`AIRSIM_RELAY_DISABLE=1` 强制关闭 | `relay-shim listening` 或 `relay disabled` |

控制/媒体端口的监听地址、PCM 代理、录音服务、TLS 出站源地址都会跟着这个 LAN IP 走。

仍需手工确认的：**架构**（`ARCH_PKG`/`GOARCH`）、**AT 串口**（`AIRSIM_SERIAL`，如 `/dev/ttyUSB3`）、
模块驱动/VoLTE、以及音频后端（默认厂商路由）。这些无法可靠自动判断，文档不猜。

## 4. 配对 iPhone

1. AirSIM 里填写路由器地址（局域网 IP 或公网域名）与端口（默认 8581 / 9544）；
2. LuCI 生成六位配对码，在 App 输入；
3. 配对成功后，App 状态页应显示设备在线、运营商、信号；
4. 用另一部手机拨模块号码，验证：来电弹出、接听、双向声音、挂断。

## 5. 网络与安全

- **局域网**：放行 8581/8582（以及配对的 8580），不要把这些端口映射到公网；
- **公网直连**：只映射 9543/9544/9545，务必配好证书；TLS 前端只做代理，真正鉴权在 8581 的签名校验；
- **没有公网 IP**：用 Relay 或 Tailscale（Tailscale 只承载配对/管理流量，不替代媒体链路）；
- 控制 API 的签名窗口 ±30s、nonce 防重放；不要把设备密钥/证书私钥写进日志或工单。

## 6. 升级与回退

- 软件包升级：保留 `/etc/config/airsim` 与 `/opt/airsim/data`，升级后重启服务；
- 手动二进制：替换 `/root/DJ4G-Agent` 前先备份旧文件，`/etc/init.d/DJ4G-Agent restart`；
- 回退：换回备份二进制/旧包并重启；配对与历史在 `/opt/airsim/data`，不会被覆盖。

## 7. 卸载

```sh
/etc/init.d/DJ4G-Agent stop
/etc/init.d/DJ4G-Agent disable
rm -f /root/DJ4G-Agent /etc/init.d/DJ4G-Agent
# 按需删除 /opt/airsim 与 /etc/config/airsim（会清掉配对、录音与历史）
```


## 8. Docker / NAS（可选）

控制面（短信、推送、TLS、Relay、控制 API）可以跑在 arm64 Linux 容器里；通话音频仍依赖 QDC507 助手与模组 adb 通道。
设备端仓库的 `deploy/docker/` 提供镜像、入口脚本与 compose 示例。

```sh
# 仓库根目录
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=vendor -trimpath \
  -buildvcs=false -ldflags "-s -w" -o deploy/docker/DJ4G-Agent ./cmd/airsim-integrated
docker build -f deploy/docker/Dockerfile -t dj4g-agent:local .
docker run -d --name dj4g-agent --network host --privileged \
  -v /dev/bus/usb:/dev/bus/usb -v /dev/snd:/dev/snd \
  --device /dev/ttyUSB3:/dev/ttyUSB3 \
  -v "$PWD/data:/opt/airsim/data" -v "$PWD/recordings:/opt/airsim/recordings" \
  -e AIRSIM_INTERFACE=eth0 -e AIRSIM_MODULE_USB=/sys/bus/usb/devices/1-1.2 \
  dj4g-agent:local
```

限制（务必先看）：

- 宿主必须是 arm64，且内核已加载 `usbserial`/`option` 与 `snd-usb-audio`；容器不能代替内核驱动；
- QDC507 助手（`qdc507pcm`、`usb-audio/pcm`、模组 assets）目前只有 arm64/armv7 版本，x86 NAS 需重编 host 侧助手；
- 容器里没有 LuCI，用 `/status`、`/api/*` 与日志；
- 通话链路仍要在目标主机上按 [ARCHITECTURE.md](ARCHITECTURE.md) 逐项验收，未在容器内实测。

## 9. 下一步

- 装好但打不通：看 [TROUBLESHOOTING.md](TROUBLESHOOTING.md)；
- 想换硬件/换内核：先读上游 `HARDWARE_ADAPTATION.md`；本设备不依赖 U30 Air 的音频扩展，但换内核仍需重新验证 USB 声卡/串口枚举与通话；
- 想改协议/加能力：看 [ARCHITECTURE.md](ARCHITECTURE.md) 与 [BUILD.md](BUILD.md)。


## 依赖提示：bash

原厂路由脚本（`/opt/qdc507-tools/scripts/module-route.sh`、
`/root/suixinghao/native/scripts/module-route.sh`）使用 `#!/bin/bash`，ipk 已把
`bash` 声明为依赖；若设备上 bash 被移除，模组语音路由无法重建（表现为
`f_audio=0`、通话无声音）。设备上的 `/root/airsim-ensure-voice-route.sh`
还必须使用 hideck 的 adb socket：
`SOCK=localfilesystem:/root/hideck/data/modem-voice/adb/adb.sock`。

## 双模式（AirSIM / 随行号）

本机会安装 `airsim-mode`，用于在 **AirSIM（DJ4G-Agent）** 与 **随行号原厂后端
（hideck-native + voice-web）** 之间切换。两个后端互斥：都占用 `127.0.0.1:7581`
和模组语音路由，同一时间只能运行一个，切换会断开当前通话。

```sh
/usr/libexec/airsim-mode status           # airsim | suixinghao | unknown
/usr/libexec/airsim-mode set suixinghao   # 停 AirSIM，起 hideck-native + voice-web
/usr/libexec/airsim-mode set airsim       # 停随行号后端，起 DJ4G-Agent
```

LuCI「维护与更新」页也提供「运行模式」卡片（切换前会确认）。切换脚本会：

- 暂停/恢复两边的路由看门狗 cron（`airsim-ensure-voice-route.sh` ↔
  `suixinghao/ensure-voice-route.sh`），避免互相重建路由；
- **切换 USB 音频驱动归属**：随行号原生音频助手直接 claim USB 音频接口，AirSIM 用
  内核 `snd-usb-audio` + ALSA；切随行号时 unbind 接口 `1-1.2:1.6/1.7/1.8`，切回
  AirSIM 时 bind 回来并等 ALSA 声卡出现；
- 调整 init 的 enable/disable，使重启后保持当前模式；开机由 `/etc/init.d/airsim-mode-boot`
  按上次模式恢复 USB 音频归属；
- 目标模式起不来时自动回滚到切换前的模式。

随行号模式需要设备上已有原厂组件（`/etc/init.d/hideck-native`、
`/etc/init.d/suixinghao-native`）；没有时界面会禁用「切到随行号」并说明原因。


## 外网播放通话录音

录音由 agent 在 `192.168.31.1:8790` 提供（token 保护）。外网通过路由器域名
（nginx `8443`，LuCI 同一入口）播放时，需要在 nginx 的 `relay.example.test` server 块里
加一条反代（设备上已加）：

```nginx
location ^~ /airsim-recordings/ {
    limit_except GET HEAD { deny all; }
    proxy_pass http://192.168.31.1:8790/;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_buffering off;
    expires -1;
}
```

参考文件：`packaging/device/nginx/airsim-recordings.locations`。

LuCI 页面会自动选择播放地址：局域网 HTTP 用 `http://192.168.31.1:8790`，
HTTPS（外网 8443/443）用同源 `/airsim-recordings`，token 仍由 agent 校验。
