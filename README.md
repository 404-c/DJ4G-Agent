# DJ4G-Agent

把大疆 4G 模块（DJI Cellular，QDC507）接到 OpenWrt 路由器上，用 iPhone 的 **AirSIM** 接打电话、收发模块 SIM 卡的短信。路由器负责控制模组、传输语音和保存记录，也能在 LuCI **设备概览** 直接接打电话，在 **短信与录音** 收发短信和管理录音。

[下载 r61](https://github.com/404-c/DJ4G-Agent/releases/tag/v0.1.2-r61) · [安装与配对](docs/dj4g-agent/INSTALL.md) · [离线构建](docs/dj4g-agent/BUILD.md) · [常见问题](docs/dj4g-agent/TROUBLESHOOTING.md) · [来源与许可](FORK-NOTICE.md)

> 这是基于 [AirSIM](https://github.com/kai-wu-cortex/AirSIM) 和 AirSIM for MU300 的非官方个人维护版，按 [PolyForm Noncommercial 1.0.0](LICENSE) 提供源码。使用 opkg 的设备请选 IPK，预装版 BE10000 可用 APK 升级。手机端请查看 [AirSIM 客户端发布页](https://github.com/kai-wu-cortex/AirSIM/releases)。

## 当前版本与上游状态

**[v0.1.2-r61](https://github.com/404-c/DJ4G-Agent/releases/tag/v0.1.2-r61) · 2026-12-28**　降低回声消除导致上行突然变响的风险，改善成组音频恢复和双向录音起点对齐。新增 Q2 专用升级包、网页语音连接检查和分线路短信草稿。[查看 r61 变更与验证范围](docs/dj4g-agent/R61.md) · [r58 语音通道恢复](docs/dj4g-agent/R58.md)

**升级提示**　请在空闲时按固件类型更新完整安装包。旧短信缺少原卡信息，回复时需要单独确认。自动清理仅限带管理标记的新录音，升级前的录音保留。[了解保留期限与空间上限](docs/dj4g-agent/R55.md#存储策略)。旧配对沿用原短信通知格式，如需隐藏发件人和正文，请在「短信与录音 → 短信通知与隐私」选择「改为仅提醒」。回退前先关闭云端短信推送。

**网页通话可选**　使用已有的 LuCI HTTPS 地址，按[网页语音配置](docs/dj4g-agent/R51.md#可选配置)启用后再允许浏览器使用麦克风。默认不开放新端口。只用手机时无需配置网页服务。

| 项目 | 当前状态 | 对使用的影响 |
| --- | --- | --- |
| DJ4G-Agent | 本仓库包含集成版源码、依赖、LuCI 和打包脚本 | 已安装的网关可继续运行。LuCI 从本仓库检查更新，在线更新时会校验签名和文件摘要 |
| [AirSIM](https://github.com/kai-wu-cortex/AirSIM) | 主仓库仍可公开访问，本项目以 [v0.9.12](https://github.com/kai-wu-cortex/AirSIM/releases/tag/v0.9.12) 为代码基线 | 支持 iOS 0.9.11 起的直连配对回执。此前真机验证使用 iOS 客户端 0.9.8（build 200），新版完整通话流程仍需实测 |
| AirSIM for MU300 | `kai-wu-cortex/airsim-mu300` 原地址公开访问返回 404，原因未确认 | r61 的安装和常规构建均无需访问该地址。依赖旧地址的下载脚本可能失败，历史版本可查[来源记录](FORK-NOTICE.md) |

**现有用户无需因上游地址变化而重装或降级。** 建议保留可用的 IPK、校验清单和签名，另行加密备份配对数据、配置和证书。不要把备份上传到公开仓库或 Issue。

## 先确认设备

- **路由器**　参考设备为 Xiaomi BE10000（ipq95xx、iStoreOS/QWRT 25.12.2、Linux 5.4.213）。IPK 要求 `opkg` 支持 `aarch64_cortex-a53`，并有匹配的 USB 串口和音频驱动。
- **模组与 SIM 卡**　参考设备使用大疆一代 4G 模块，USB 产品名为 `Baiwang`。通话需要可用的 AT/QMI、USB 音频和运营商 VoLTE。更换硬件或内核时请按[硬件适配指南](HARDWARE_ADAPTATION.md)分别检查。
- **手机**　使用已能正常运行的 AirSIM 客户端。安装本包不会在 iPhone 上安装 App，也不会改变 App 的签名或推送权限。

## 选择安装包

| 当前系统 | 选择安装包 |
| --- | --- |
| opkg，架构为 aarch64_cortex-a53 | [IPK](https://github.com/404-c/DJ4G-Agent/releases/download/v0.1.2-r61/dj4g-agent_0.1.2-r61_aarch64_cortex-a53.ipk)，首次安装见下方 |
| 已预装 DJ4G-Agent 和模块语音文件的 BE10000 C1 / C3 | [APK](https://github.com/404-c/DJ4G-Agent/releases/download/v0.1.2-r61/dj4g-agent-0.1.2-r61.apk)，仅用于升级，见 [APK 升级条件](docs/dj4g-agent/INSTALL.md#c1) |
| 已预装 DJ4G-Agent 的 BE10000 Q2 | [Q2 专用 APK](https://github.com/404-c/DJ4G-Agent/releases/download/v0.1.2-r61/dj4g-agent-q2-0.1.2-r61.apk)，仅用于升级，见 [Q2 升级条件](docs/dj4g-agent/INSTALL.md#q2) |

[查看三种安装包与 APK 公钥的 SHA-256](docs/dj4g-agent/INSTALL.md#sha256)。

### 安装 IPK

以下命令仅适用于 **opkg 首次安装 r61**。先在路由器上运行 `opkg print-architecture`，确认架构匹配、[依赖](docs/dj4g-agent/INSTALL.md#0-安装前检查)可用且模组空闲。安装会重启服务。已安装旧版或正在用随行号时，请先看[升级、回退与双模式说明](docs/dj4g-agent/INSTALL.md)。

```sh
(
  set -e
  workdir=$(mktemp -d /tmp/dj4g.XXXXXX)
  cd "$workdir"
  pkg=dj4g-agent_0.1.2-r61_aarch64_cortex-a53.ipk
  base=https://github.com/404-c/DJ4G-Agent/releases/download/v0.1.2-r61
  wget -O "$pkg" "$base/$pkg"
  wget -O SHA256SUMS "$base/SHA256SUMS"
  actual=$(sha256sum "$pkg")
  grep -Fqx "$actual" SHA256SUMS
  opkg install "$workdir/$pkg"
  /etc/init.d/DJ4G-Agent status
)
```

以上命令比对 IPK 与 [r61 签名清单](https://github.com/404-c/DJ4G-Agent/releases/download/v0.1.2-r61/SHA256SUMS) 中的摘要。已安装用户推荐用 LuCI 更新，可额外验证签名。使用其他版本时，请从[对应发布页](https://github.com/404-c/DJ4G-Agent/releases)取得同一版本的 IPK、`SHA256SUMS` 和 `SHA256SUMS.sig`。仅支持 `apk` 的固件不能直接安装此 IPK。请勿在 BE10000 上套用 U30 Air 的音频扩展或旧版安装脚本。

### 配对与验收

1. 打开 **LuCI → 服务 → AirSIM → 设备概览**，核对模组、运营商和信号。若网段或串口不同，先核对 `/etc/airsim/agent.env`。
2. 让 iPhone 接入同一局域网，在 **设备概览** 点击 **获取配对码**，再到 AirSIM 的 **添加设备** 中选择网关并输入配对码。到 **客户端** 页确认设备已登记。
3. 先测局域网呼入、呼出、挂断和双向声音，再单独测试短信、蜂窝网络和锁屏来电。状态页显示在线只能确认服务可达。
4. 如已安装原厂 `hideck-native` 和 `suixinghao-native`，可在 **维护与更新 → 运行模式** 切换到随行号。两套服务共用模组，切换会中断通话。两种包均不附带随行号客户端或原厂服务。

## 如何选择连接方式

| 场景 | 默认端口 | 条件 |
| --- | --- | --- |
| 同一局域网 | `8580 / 8581 / 8582` | 依次为配对、控制和媒体。无需公网证书，端口仅供可信内网使用 |
| 蜂窝网络下直连 | `9543 / 9544 / 9545` | 分别对应 TLS 配对、控制和媒体。需配置可达的公网地址、匹配的证书和防火墙规则 |
| 无法从公网直连 | 按 Relay 配置 | 网关主动连接中继，云端命令和经中继传输的媒体依赖该服务。`19446` 是本地 Relay 转发入口的默认端口 |

局域网和公网 TLS 直连都无需经过 GitHub。即使手机正在直连，网关也可能为云端命令或通知保持 Relay 连接。**锁屏来电和短信推送**还需要可用的推送服务、与 App 标识匹配的凭据和 Apple 推送服务（APNs）。自建 Relay 不会自动获得原 App 的推送权限。

`7581`（管理）与 `8575`（语音）供本机使用。录音服务 `8790` 使用令牌保护，请勿直接映射到公网。完整链路见[架构与数据流](docs/dj4g-agent/ARCHITECTURE.md)。

## 从源码离线构建

准备好 [r61 完整源码](https://github.com/404-c/DJ4G-Agent/tree/v0.1.2-r61)、Go 1.26.3 或更高版本及[构建工具](docs/dj4g-agent/BUILD.md)，在源码根目录执行以下命令。

```sh
GOTOOLCHAIN=local GOPROXY=off make test
GOTOOLCHAIN=local GOPROXY=off make ipk
```

产物在 `dist/`。集成版使用仓库内的 `vendor/`、QDC507 助手和音频工具，无需 OpenWrt SDK 或重新下载 MU300 源码。自建包没有本仓库的发布签名，发布页的哈希只适用于对应的发布文件。

## 通话、短信和录音

- **网页接听**　保持概览打开。收起来电弹窗后仍可在卡片接听。离开页面只会断开浏览器音频，结束通话请点挂断。
- **电话**支持来电、拨号、挂断和 DTMF。iPhone 锁屏时接听或拒接可能受 CallKit 后台执行限制，见 [AirSIM #57](https://github.com/kai-wu-cortex/AirSIM/issues/57)。
- **通话音量**可在 −5 至 +10 dB 间调整。听对方的音量由 App 和网页共用。对方觉得你的声音太大时，只需调低当前使用的上行。点刻度 0 可单独复原，点“恢复原音量”可将三项归零，点击“保存音量”才写入设备。
- **语音**使用 8 kHz PCM。需要听到接通前的空号、忙线等提示时，请保留默认厂商路由。实验性纯 UAC 模式缺少这些提示音。
- **可选双向缓冲**使用 20 毫秒的音频帧。上行用于缓解对端听到的断续，下行用于缓解手机播放不均。缓冲默认关闭，开启会增加少量延迟。见[设置方法](docs/dj4g-agent/R50.md#声音断续和接通延迟)与 [r51 诊断说明](docs/dj4g-agent/R51.md#通话与录音)。
- **通知详情**区分中继去重、APNs 接受和结果未知。通知重试不会重发运营商短信。手机是否显示通知还取决于客户端和系统设置。
- **短信与录音**支持收发、回复短信和管理录音。短信来自模块 SIM 卡。长短信分段保存，每段提交都要有回执。结果不明时先核对记录，避免整条重发。模组受理后仍需另行确认收件人是否收到。启用录音后，混音、上行和下行文件按天存放在 `/opt/airsim/recordings/`。分析方法见[构建与调试](docs/dj4g-agent/BUILD.md)。
- **Docker / NAS** 仍依赖宿主机驱动和匹配架构的助手。容器内双向通话尚未实测，详见[容器说明](deploy/docker/README.md)。

## 开发与维护

| 文档 | 内容 |
| --- | --- |
| [安装配置](docs/dj4g-agent/INSTALL.md) · [排障](docs/dj4g-agent/TROUBLESHOOTING.md) | 模组、配对、证书、双模式、升级和回退 |
| [构建](docs/dj4g-agent/BUILD.md) · [Makefile](Makefile) · [CI](.github/workflows/ci.yml) | 独立组件、IPK、BE10000 APK、测试和发布 |
| [补丁记录](PATCHES.md) · [开发记录](docs/dj4g-agent/WORKLOG.md) · [设备脚本](deploy/device/) | 基线变化、历史设计和单独部署的运维工具 |

## 来源与许可

感谢 [AirSIM](https://github.com/kai-wu-cortex/AirSIM)、AirSIM for MU300、[mu300-linux](https://github.com/dikeckaan/mu300-linux)、[mu300-audio](FORK-NOTICE.md)、[OpenWrt](https://openwrt.org/)、[LuCI](https://github.com/openwrt/luci) 和 ALSA 的贡献者。

本项目为源码可用的非商业衍生项目，不代表上游或设备厂商，不提供通用兼容承诺。商业用途需取得相关版权方的书面许可。非商业分发请保留 [LICENSE](LICENSE)、[NOTICE](NOTICE)、[来源声明](FORK-NOTICE.md) 与[第三方许可文本](THIRD_PARTY.md)。DSP 固件等未明确授权的组件不在本项目许可范围内。
