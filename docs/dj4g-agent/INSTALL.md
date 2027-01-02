# 安装与配置（OpenWrt + 大疆 4G 模块）

[1.3 变更与验证范围](V1.3.md) · [从旧版升级或回退](#6-升级与回退) · [离线构建](BUILD.md)

<a id="c1"></a>
## BE10000 C1 / C3 预装版升级

适用于使用 apk-tools v3、已预装 DJ4G-Agent、ADB、ALSA 和模块语音文件的 C1 或 C3 系统。该 [APK](https://github.com/404-c/DJ4G-Agent/releases/download/v1.3/dj4g-agent-1.3.apk) 是 OpenWrt 路由器升级包。请勿把它用于 Android 手机、MU300 或其他未适配的固件。

1. 在 AirSIM 模式下，保留当前固件的原版 APK、配置、配对和数据盘挂载设置。确认没有通话、音频、短信提交或其他维护任务。更新会短暂中断电话服务。
2. 从旧版首次升级请先看[手动升级说明](#v13)。已安装 1.3 的 C1 / C3 设备可打开 **服务 → AirSIM → 维护与更新 → 检查更新**。确认标有 APK，选择与固件匹配的 GitHub 发布构建。设备会核验签名清单、临时公钥、APK 签名、版本、架构及依赖。更新不会把临时公钥写进系统信任目录。
3. r56 的内置更新器只支持 opkg。首次迁移请通过固件维护流程装入支持 APK 的版本。请勿强制安装 IPK 或关闭验签。维护者应先用[内置 Ed25519 公钥](../../internal/gatewayd/signing.go)验证 [清单](https://github.com/404-c/DJ4G-Agent/releases/download/v1.3/SHA256SUMS) 和 [签名](https://github.com/404-c/DJ4G-Agent/releases/download/v1.3/SHA256SUMS.sig)，核对 APK 及[本次 APK 公钥](https://github.com/404-c/DJ4G-Agent/releases/download/v1.3/dj4g-agent-apk.pem)的摘要，再用独立密钥目录验签并模拟升级。
4. 刷新页面，确认来源为 GitHub 发布构建，核对 SIM 注册、录音容量、配对和通话音量。回退须使用原固件可信的匹配 APK 和挂载配置。请保留现有数据。下文 opkg 操作仅限 IPK 系统。

C3 的启动和存储检查由固件提供。请保留现有启动脚本和挂载配置，不要用 C1 的脚本覆盖。C3 的历史验证见 [r58](R58.md#验证范围)。

<a id="q2"></a>
## BE10000 Q2 预装版升级

Q2 使用 [Q2 专用 APK](https://github.com/404-c/DJ4G-Agent/releases/download/v1.3/dj4g-agent-q2-1.3.apk)。检查固件型号和 `/usr/libexec/q2-record-target` 标记。Q2 包带有模块端文件和音频工具，不能与 C1 / C3 包互换。首次迁移请走固件维护流程，旧版更新器可能会选错包。先检查数据盘挂载、可用空间、系统 ADB 和 ALSA，备份配置与原包，确认空闲。

使用衍生固件时，请先确认仍采用 Q2 的包文件归属与录音挂载方式，勿仅凭路由器型号选包。

从旧版首次升级请看[手动升级说明](#v13)。支持两段式版本号的 Q2 更新器可在「维护与更新」选择对应的 GitHub 构建。升级前会核验用于回退的安装包，缺失时中止。使用本地构建的设备需提前准备[本地回退材料](R59.md)。安装失败时更新器会尝试恢复原包，完成后请核对版本、服务、蜂窝注册、配对、音量与录音目录。网页电话依赖已有的 HTTPS 站点及登录验证，见 [Q2 配置示例](R59.md#q2-固件的独立-https-入口)。

<a id="sha256"></a>
## 1.3 发布文件校验

请核对 [SHA256SUMS](https://github.com/404-c/DJ4G-Agent/releases/download/v1.3/SHA256SUMS) 中对应安装包与 APK 公钥的摘要。清单签名与公钥验证方式见 [APK 升级条件](#c1)。

以下摘要已与签名清单核对，仅适用于本次发布的文件。

```text
9c8490ec6fcdb1d1ca3b43d54fae8bd6ef597ac3741ea19ab0c7666d41de72d0  dj4g-agent_1.3_aarch64_cortex-a53.ipk
f3d1796753b642a73cd26d287d025b1a757d998396f58977bb764bb61128b9f3  dj4g-agent-1.3.apk
1e54c799c79213b4103b1b47017a0165aed8ffd1e5b8ee620562df9a040f62bb  dj4g-agent-q2-1.3.apk
b1833a305251c7a843625c47a827ca8bfc8e282d4404a37ed2a1fa6ee439d6d3  dj4g-agent-apk.pem
```

## IPK 安装范围

以下步骤适用于 [DJ4G-Agent v1.3](https://github.com/404-c/DJ4G-Agent/releases/tag/v1.3) 的 IPK。参考设备为 Xiaomi BE10000（ipq95xx、iStoreOS/QWRT 25.12.2、Linux 5.4.213、aarch64）和大疆一代 QDC507。其他设备请先阅读[硬件适配指南](../../HARDWARE_ADAPTATION.md)。

> 安装会重启 rpcd 和电话服务。请先结束通话和短信任务，备份现有配置与可回退的软件包。拨号、发送短信和录音前请取得相应授权。

## 0. 安装前检查

在路由器上通过 SSH 检查包管理器、架构、串口和声卡。

```sh
command -v opkg
opkg print-architecture
ls -l /dev/ttyUSB* /dev/ttyACM* 2>/dev/null
cat /proc/asound/cards 2>/dev/null || cat /sys/class/sound/card*/id
ls -l /dev/snd/pcm*
df -h /tmp /overlay
```

- `opkg print-architecture` 需要包含 `aarch64_cortex-a53`。仅有 APK 的设备请跳过 IPK 步骤，参阅 [APK 升级条件](#c1)。不要通过改后缀或强制忽略架构检查来安装此包。
- 需要 `libc`、`luci-base`、`rpcd`、`ca-bundle`、`bash`、`adb`、`alsa-lib`、`curl`、`jq` 和 `flock`。包内附带备用 `arecord` 和 `aplay`，内核仍需提供 USB 音频驱动。
- 确认模组 AT 口（示例 `/dev/ttyUSB3`）、QMI 和运营商 VoLTE 可用。AirSIM 模式下应能看到 `Baiwang` 声卡。随行号模式可能已将音频接口交给原厂助手，此时 ALSA 列表可能为空。
- 已有双模式环境时，先执行 `/usr/libexec/airsim-mode status`。显示 `suixinghao` 时，请在空闲时通过 LuCI 切回 AirSIM 再升级。显示 `unknown` 时先核实哪个进程占用模组。首次安装前如已有独立的原厂服务，也须先安排停机，避免两个后端同时启动。

## 1. 安装 Agent

### 方式 A　安装发布包（推荐）

从[本仓库的 1.3 发布页](https://github.com/404-c/DJ4G-Agent/releases/tag/v1.3)获取 `dj4g-agent_1.3_aarch64_cortex-a53.ipk`、`SHA256SUMS` 和 `SHA256SUMS.sig`。路由器能访问 GitHub 时，可直接使用[首页的下载、校验和安装命令](../../README.md#安装-ipk)。

路由器无法访问 GitHub 时，可在电脑下载，并通过可信的管理连接将 IPK 上传至路由器的 `/tmp`。在路由器上执行下列命令，校验失败即停止。

```sh
(
  set -e
  cd /tmp
  pkg=dj4g-agent_1.3_aarch64_cortex-a53.ipk
  echo "9c8490ec6fcdb1d1ca3b43d54fae8bd6ef597ac3741ea19ab0c7666d41de72d0  $pkg" | sha256sum -c -
  opkg install "/tmp/$pkg"
)
```

上述 SHA-256 来自 [1.3 的校验清单](https://github.com/404-c/DJ4G-Agent/releases/download/v1.3/SHA256SUMS)。手动安装仅比对文件摘要。使用 LuCI 内置更新时，程序还会用[内置公钥](../../internal/gatewayd/signing.go)验证校验清单的签名。离线安装前请确保路由器已具备所有运行依赖。

安装后刷新 LuCI，打开 **服务 → AirSIM → 设备概览**。确认已选择 AirSIM 模式，再在路由器上检查以下项目。

```sh
opkg status dj4g-agent | grep -E '^(Version|Status|Architecture):'
/usr/libexec/airsim-mode status
/etc/init.d/DJ4G-Agent status
curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:7581/status
```

最后一条需要 `curl`。HTTP 200 表示管理接口可达，接打电话和双向声音还要单独验证。若显示随行号模式，先在 LuCI 核对运行模式，避免手动启动两套服务。

### 方式 B　自行构建 IPK

按[离线构建说明](BUILD.md)生成 `dist/dj4g-agent_*.ipk`，在构建机上另算 SHA-256，传输后核对自建包的摘要再安装。无需从原 MU300 地址下载任何安装脚本。`scripts/install.sh` 和 U30 Air 音频扩展不适用于此流程。

### 开发调试用的独立部署

[部署脚本](../../scripts/deploy-dj4g.sh)面向单独部署二进制和助手的环境。它会改写 init、操作 `/root/suixinghao/native` 路径并重启服务，且要求提供 `TLS_CERT` 与 `TLS_KEY` 或 `GEN_CERT_CN`。已有 IPK 或随行号原厂组件的设备应继续使用包管理器，避免覆盖已有文件。单独复制二进制也不会安装 LuCI 和完整的依赖。

## 2. 配置

通过 **LuCI → 服务 → AirSIM** 查看设备、管理客户端和查阅短信与录音。IPK 的服务配置在 `/etc/airsim/agent.env`。改动前先备份，在 AirSIM 模式且无通话时重启服务使配置生效。

| 设置 | 核对方法 |
| --- | --- |
| 接口和串口 | `AIRSIM_INTERFACE` 默认 `br-lan`，`AIRSIM_SERIAL` 默认 `/dev/ttyUSB3`。根据实际网桥和模组枚举调整 |
| 音频地址 | 核实 `AIRSIM_SAMSUNG_PCM` 中的地址与当前网段一致，默认配置可能保留参考路由器地址 |
| 音量 | [通话音量](R52.md#调整音量)在设备概览中设置。保存后使用 `/etc/airsim/call-volume.json`，旧版 `pcm-gain.conf` 保留供回退使用 |
| 上行缓冲 | 默认关闭。对端听到断续时，可试用 `AIRSIM_UPLINK_JITTER=1` |
| 下行缓冲 | 默认关闭。手机播放断续时，可试用 `AIRSIM_DOWNLINK_PACER=1` 与 `AIRSIM_PACER_TARGET=2`。见 [r50 参数与诊断](R50.md#声音断续和接通延迟) |
| 公网 TLS | 使用 `AIRSIM_TLS_CERT` 和 `AIRSIM_TLS_KEY` 指向路由器上的证书链和匹配的私钥。仅局域网使用时可保留 `AIRSIM_TLS_OPTIONAL=1` |
| Relay | 核对[配置模板](../../packaging/ipk/files/etc/airsim/agent.env)和证书。使用转发时请明确配置可信的 HTTPS 上游，避免依赖重定向。不要将令牌或私钥贴到公开工单 |

### 可选的浏览器通话

按[网页语音配置](R51.md#可选配置)将服务接入现有 LuCI HTTPS 站点。保持 **设备概览** 打开，来电时点 **接听** 或 **挂断**。短信收发和回复统一在 **短信与录音**。只用手机的用户可跳过本节。

## 3. 自动探测与连接

启动日志可帮助核对地址、证书和中继配置。

| 项 | 规则 | 日志 |
| --- | --- | --- |
| 局域网 IP | `AIRSIM_LAN_IP` → `--interface`（默认 `br-lan`）的 IPv4 → 第一个非回环 IPv4 | `lan-ip: 192.168.x.x (br-lan)` |
| TLS 证书 | 未设 `AIRSIM_TLS_CERT` 时依次找 `/etc/ssl/acme/*.fullchain.crt`、`*.crt`、`/etc/acme/*/fullchain.cer` 及匹配私钥；找不到且 `AIRSIM_TLS_OPTIONAL=1` 时跳过 TLS 前端 | `tls: using certificate ...` 或 `tls: no certificate found` |
| 本地 Relay 转发服务 | 有证书和转发配置时检查上游，需在 `relay-upstream` 或 `AIRSIM_RELAY_UPSTREAM` 明确给出可信 HTTPS 地址；`AIRSIM_RELAY_DISABLE=1` 可关闭此转发服务 | `relay-shim listening` 或 `relay disabled` |

自动探测不会覆盖所有手动指定的地址。更换网段后请复查 PCM 地址、域名、证书和防火墙。手机通过局域网或 TLS 直连时，网关仍可能为云端命令或推送维持中继连接。

使用自建中继时，集成版可从 `/opt/airsim/data/relay-upstream` 读取上游地址。请同时核对客户端登记的推送地址，详见[中继配置逻辑](../../cmd/airsim-integrated/relay_config.go)。关闭本地转发服务不保证所有云端连接都会停止。

## 4. 配对 iPhone

1. 用 iPhone 加入可信局域网，在 **设备概览** 点击 **获取配对码**，同时开启 Bonjour 发现。
2. 在 AirSIM 的 **添加设备** 中选择自动发现的网关，输入有效期内的配对码。跨网段无法发现时，先确认私网连通性及配对端口。
3. 在 LuCI **客户端** 页核对已配对设备。客户端来自 [AirSIM](https://github.com/kai-wu-cortex/AirSIM/releases)，本项目只发布路由器端软件。
4. 分别测试来电、接听、双向声音、挂断和短信。需要远程使用时，关闭 Wi-Fi 再测公网直连或 Relay，另测锁屏来电和推送。

## 5. 网络与安全

- **局域网**：放行 8581/8582（以及配对的 8580），不要把这些端口映射到公网；
- **公网直连**：只映射 9543/9544/9545，务必配好证书；TLS 前端只做代理，真正鉴权在 8581 的签名校验；
- **没有公网 IP**：用 Relay 或 Tailscale（Tailscale 只承载配对/管理流量，不替代媒体链路）；
- 控制 API 的签名窗口 ±30s、nonce 防重放；不要把设备密钥/证书私钥写进日志或工单。

## 6. 升级与回退

<a id="v13"></a>
### 从旧版升级到 1.3

旧版更新器仅识别形如 `v0.1.2-r63` 的标签，可能查不到 `v1.3`。请备份原包和配置，确认空闲后按设备类型手动升级。

- opkg 设备按上文所述的方式 A校验匹配的 IPK 并在维护窗口安装。
- 预装版 BE10000 请先核对固件的 APK 配置和恢复机制，使用固件支持的离线升级流程，或等待固件集成 1.3。C1/C3 与 Q2 包不可混用。带压缩恢复副本的固件还需要同步更新副本和校验文件。无法确认时请勿强制覆盖。
- 安装 1.3 后，LuCI 同时支持两段式版本和旧版标签。改配过自建中继的设备，在回退旧版前先用 App 恢复原中继。


**r56 起的短信保护**　在「短信与录音」回复新短信时，网关会核对来源设备和原卡。换卡后请换回原卡，或点「改为新短信」并重新核对收件人。旧短信没有原卡信息，需要单独确认。展开「通知详情」可查看推送结果和重试计划。通知重试不会重新发送运营商短信。[查看兼容范围](R56.md#原版客户端兼容范围)

**录音与网页通话**　网关、网页语音服务和 LuCI 需配套更新。首次使用请查看[录音保留规则](R55.md#存储策略)。自动清理仅处理 r55 起成功导出并标记的录音，升级前已有的录音会保留。网页通话沿用已有 HTTPS 和麦克风配置。启用录音后，在「短信与录音 → 通话记录」查看与新通话关联的录音。通话记录最多保留最近 200 条，备份时请保护其中的号码和时间信息。

旧配对会沿用原短信通知格式，中继可能看到发件人和正文。请在「短信与录音 → 短信通知与隐私」检查配对加密状态，或选择「改为仅提醒」。**回退前先关闭云端短信推送**，r53 及更早版本不识别这些隐私选项。详见 [r54 短信同步与隐私](R54.md#短信同步与隐私)。

旧版的“打开项目 Release”可能指向 MU300 仓库。请直接访问 [DJ4G-Agent 发布列表](https://github.com/404-c/DJ4G-Agent/releases) 或使用“检查更新”。r53 修正了页面链接，保留原有更新源和签名验证。

升级前备份 `/etc/airsim/pcm-gain.conf` 和 `/etc/airsim/call-volume.json`（如有）。旧版 +11 或 +12 dB 按 +10 dB 使用。退回 r51 时，新版的三项音量不会自动转换为旧版的两项设置，需重新核对。

从 r50 升级时，如曾单独部署网页语音，请先备份 `/etc/airsim/webphone-origin` 和管理站点的 Nginx 配置。从 r51 开始，发布包已包含网页服务和前端，原有反代路径可继续使用。回退至 [r50](R50.md) 或卸载前，先按[停用说明](R51.md#升级和回退)移除网页服务的站点引用。

从 r55 起，「维护与更新」会显示构建来源。本地测试版可在检查更新后手动安装同版本的 GitHub 签名包。更新成功后，版本号可能不变，请核对构建来源已变为 GitHub 发布版。已安装的发布版不会再次提示安装相同版本。已有的独立维护脚本需按[部署说明](../../deploy/device/README.md)另行核对。

1. **先备份**。保存当前版本的安装包、校验清单和签名。另行加密备份 `/etc/airsim/`、`/opt/airsim/data/`、`/root/dj4g/sms.json` 和存在时的 `/root/dj4g/sms.json.pending`、实际使用的证书和私钥、存在时的 `/etc/config/airsim`。如需保留录音，另存 `/opt/airsim/recordings/`。这些目录可能含配对凭据和个人信息。
2. **核对来源**。LuCI 的 **维护与更新** 从 [DJ4G-Agent Releases](https://github.com/404-c/DJ4G-Agent/releases) 检查更新。旧 MU300 仓库不可访问时，无需换到第三方更新源。若设备版本比公开版新，请先核对本地改动，避免覆盖。
3. **空闲时升级**。确认运行模式为 AirSIM。已运行 r49 至 r67 时可通过本机 `GET http://127.0.0.1:8575/maintenance/idle` 复查，仅 HTTP 204 表示本次确认空闲。请按上方[版本迁移说明](#v13)选择更新方式。包管理器将 `agent.env` 作为配置文件处理，升级后仍需核对本地修改和新默认值。
4. **验证或回退**。复查包版本、模式、服务、配对和双向声音。若需回退，先保存故障现场与新数据，再在维护窗口内用匹配的旧包和备份恢复。不要只替换 `/usr/bin/DJ4G-Agent`，完整性守护可能将它恢复为包内版本。回退至 [r49](R49.md) 前先等分段短信收齐。r49 不处理 r50 的待收分段文件，请保留最新配对、配置和短信库。

## 7. 卸载

IPK 安装的版本由 `opkg` 管理。确认已备份、当前无通话并安排好模组归属后，执行 `opkg remove dj4g-agent`。另外部署的脚本、定时任务、私有配置和录音需要单独核对。原厂随行号服务也须单独确认运行状态。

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
- 想换硬件/换内核：先读[硬件适配指南](../../HARDWARE_ADAPTATION.md)；本设备不依赖 U30 Air 的音频扩展，但换内核仍需重新验证 USB 声卡/串口枚举与通话；
- 想改协议/加能力：看 [ARCHITECTURE.md](ARCHITECTURE.md) 与 [BUILD.md](BUILD.md)。


## 依赖提示：bash

原厂路由脚本（`/opt/qdc507-tools/scripts/module-route.sh`、
`/root/suixinghao/native/scripts/module-route.sh`）使用 `#!/bin/bash`，ipk 已把
`bash` 声明为依赖；若设备上 bash 被移除，模组语音路由无法重建（表现为
`f_audio=0`、通话无声音）。设备上的 `/root/airsim-ensure-voice-route.sh`
还必须使用 hideck 的 adb socket：
`SOCK=localfilesystem:/root/hideck/data/modem-voice/adb/adb.sock`。

## 双模式（AirSIM / 随行号）

IPK 会安装 `airsim-mode`，用于在 **AirSIM（DJ4G-Agent）** 与 **随行号原厂后端
（hideck-native + voice-web）** 之间切换。两个后端互斥：都占用 `127.0.0.1:7581`
和模组语音路由，同一时间只能运行一个，切换会断开当前通话。

```sh
/usr/libexec/airsim-mode status           # airsim | suixinghao | unknown
/usr/libexec/airsim-mode set suixinghao   # 停 AirSIM，起 hideck-native + voice-web
/usr/libexec/airsim-mode set airsim       # 停随行号后端，起 DJ4G-Agent
```

切换脚本使用参考设备的 USB 拓扑 `1-1.2`，换设备或 USB 接口时须先核对[脚本中的设备路径](../../packaging/openwrt/root/usr/libexec/airsim-mode)和两套服务。LuCI「维护与更新」页也提供「运行模式」卡片（切换前会确认）。切换脚本会：

- 暂停/恢复两边的路由看门狗 cron（`airsim-ensure-voice-route.sh` ↔
  `suixinghao/ensure-voice-route.sh`），避免互相重建路由；
- **切换 USB 音频驱动归属**：随行号原生音频助手直接 claim USB 音频接口，AirSIM 用
  内核 `snd-usb-audio` + ALSA；切随行号时 unbind 接口 `1-1.2:1.6/1.7/1.8`，切回
  AirSIM 时 bind 回来并等 ALSA 声卡出现；
- 调整 init 的 enable/disable，使重启后保持当前模式；开机由 `/etc/init.d/airsim-mode-boot`
  按上次模式恢复 USB 音频归属；
- 目标模式启动失败时尝试回滚。切换后请复查所选模式和实际服务状态。

随行号模式需要设备上已有原厂组件（`/etc/init.d/hideck-native`、
`/etc/init.d/suixinghao-native`）；没有时界面会禁用「切到随行号」并说明原因。


## 外网播放通话录音

以下以示例局域网地址 `192.168.31.1:8790` 说明带令牌校验的录音服务。外网通过路由器域名
（nginx `8443`，LuCI 同一入口）播放时，需要在 nginx 的 `relay.example.test` server 块里
按实际地址配置反代。请限制访问范围，避免直接暴露录音端口。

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
