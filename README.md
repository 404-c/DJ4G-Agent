# DJ4G-Agent

把插在 OpenWrt 路由器上的**大疆 4G 模块**（DJI Cellular）接成一台电话网关（上游仓库按 MU300/QDC507 平台适配，模组 USB product 为 `Baiwang`）。
本次验证设备：**Xiaomi BE10000（Wi-Fi 7，ipq95xx，iStoreOS/QWRT 25.12.2，内核 5.4.213，aarch64）**。
模块是**大疆 4G 模块**（DJI Cellular）；**MU300 是上游项目名**，不是路由器型号。
iPhone 上的 **AirSIM** 客户端通过局域网、公网 TLS 或自建 Relay 接打电话、收发短信，设备端由本仓库的 Agent 负责 AT/QMI、语音 PCM、推送与身份校验。

> **个人自用分支声明**：本项目是作者个人自用的分支自用版，设备端源码基于
> [AirSIM](https://github.com/kai-wu-cortex/AirSIM) 与
> [AirSIM for MU300](https://github.com/kai-wu-cortex/airsim-mu300) 的公开源码，
> **不是上游官方发布**，不承诺通用兼容、不提供商业支持。来源、许可证与用途见
> [FORK-NOTICE.md](FORK-NOTICE.md) 与 [THIRD_PARTY.md](THIRD_PARTY.md)。

**本仓库同时包含设备端源码与文档**（基于 AirSIM for MU300）；一次部署见下方「一键部署」。

> 命名：项目名、设备二进制、服务名与仓库名统一为 **`DJ4G-Agent`**（GitHub URL 大小写不敏感）。

> **许可说明（请先读）**
> 本项目是 AirSIM 的衍生集成，遵循上游 **PolyForm Noncommercial License 1.0.0**：
> 源码公开、可自行部署和非商业使用；**商业用途需要上游版权方的书面许可**。
> 因此它是 *source-available*，不是 OSI 定义的开源软件。完整条款见 [LICENSE](LICENSE)，
> 第三方组件与其许可证见 [THIRD_PARTY.md](THIRD_PARTY.md)。

---

## 它能做什么

- **来电 / 去电 / 挂断 / DTMF**：iPhone 侧走系统 CallKit（锁屏、灵动岛、Apple Watch 由 iOS 管理），设备端执行 AT/QMI。
- **短信**：收件箱、会话、发送、确认去重；兼容模块文本模式与既有 PDU 收件库。
- **三种控制链路**（设备端三个入口同时可用，客户端按网络自动切换）：
  1. **局域网 VoWLAN**：手机和路由器同一网段，低延迟；
  2. **公网 TLS 直连**：路由器用自签/ACME 证书开 9543/9544/9545，手机在蜂窝数据下直连；
  3. **云端 Relay**：设备主动连 Relay，手机通过 Relay 下命令/取事件，适合没有公网 IP 的部署。
- **接通前语音（早期媒体）**：空号、忙、无人接听的运营商提示音也能听到，带预热与噪声门控。**仅默认厂商路由支持**；实验性纯 UAC 模式听不到提示音（见排障第 12 节）。
- **音频**：8 kHz PCM，USB UAC 采集/播放；上下行独立 0～12 dB 增益（带峰值限制）。
- **录音**：混音 / 对方 / 自己 三段，按天归档，LuCI 内试听/下载。
- **LuCI 面板**：状态看板、配对管理、通话记录、短信、音量、内核/音频匹配、更新与恢复。
- **身份与安全**：配对码 + HMAC 签名请求（时间戳 ±30s、nonce 防重放）；日志默认不含号码、短信正文、密钥。

## 需要什么

| 项 | 说明 |
| --- | --- |
| 路由器 | 参考设备 **Xiaomi BE10000**（Wi-Fi 7，ipq95xx，iStoreOS/QWRT，内核 5.4.213，aarch64）；同为 arm64 + OpenWrt 的路由器理论上可用（QDC507 助手是 arm64/armv7，x86 需重编）；U30 Air 是上游支持的另一种机型，其专用音频扩展不适用于本设备 |
| 4G 模块 | **大疆 4G 模块**（DJI Cellular；USB product `Baiwang`，上游按 MU300/QDC507 平台适配），USB 接入，VoLTE 可用；AT 口 + QMI + USB 音频 |
| 客户端 | iPhone 上的 **AirSIM 0.9.8 build 200**（本次验证的版本；更新/更旧版本未验证），用于 CallKit 来电与 VoWLAN 协议 |
| 可选 | 公网域名 + 证书（TLS 直连）、自建 Relay、Tailscale（配对/远程） |

> 换硬件前先读 [docs/ARCHITECTURE.md](docs/dj4g-agent/ARCHITECTURE.md) 与上游仓库的 `HARDWARE_ADAPTATION.md`：
> “能上网 / 能识别声卡”不等于“能打电话”，需要分别验证信令、音频、运营商 VoLTE 三层。

## 架构一图

```
 iPhone (AirSIM)
   │  ① 局域网 VoWLAN :8581/:8582
   │  ② 公网 TLS :9544 / :9545（自签/ACME）
   │  ③ Relay 云端命令 + 媒体 WS
   ▼
 ┌──────────────────────── OpenWrt 路由器 ────────────────────────┐
 │  DJ4G-Agent (airsim-integrated)                               │
 │  ├─ 控制面 :8581  会话/配对/签名校验/通话与短信 API            │
 │  ├─ 语音面 :8575  AT 队列、CLCC、拨号/接听/挂断、早期媒体       │
 │  ├─ 媒体面 :8582  USB UAC PCM 桥（8 kHz，增益/录音）            │
 │  ├─ TLS 前端 :9543/:9544/:9545  公网直连入口                    │
 │  ├─ Relay/云端 :19446  命令、状态、推送、媒体 WS                │
 │  └─ 推送：Relay → APNs → PushKit/CallKit                        │
 └────────────────────────────────────────────────────────────────┘
   │ USB
   ▼
 大疆 4G 模块（DJI Cellular，USB product Baiwang）：AT/URC、QMI VoLTE、USB 音频
```

## 一键部署（推荐）

**从 Release 装（arm64 现成包，最快）**：

```sh
# 路由器上
wget -O /tmp/dj4g-agent.ipk https://github.com/404-c/DJ4G-Agent/releases/latest/download/dj4g-agent_0.1.2-r12_aarch64_cortex-a53.ipk
opkg install /tmp/dj4g-agent.ipk
/etc/init.d/DJ4G-Agent status
```

**或者从源码构建并部署**（本机需要 Go、ssh；密码登录再加 sshpass）：

```sh
ROUTER=root@192.168.31.1 ROUTER_PASS='<密码>' GEN_CERT_CN=192.168.31.1 \
  scripts/deploy-dj4g.sh
```

脚本会：交叉编译 → 上传 QDC507 助手到 `/opt/qdc507-tools` → 备份旧二进制 → 写入 procd init 脚本 → 重启并检查 `/status`。
参数（串口 `SERIAL`、证书 `TLS_CERT/TLS_KEY`、Relay、音频后端等）见脚本头部注释与
[docs/dj4g-agent/INSTALL.md](docs/dj4g-agent/INSTALL.md)。

> 公网直连必须提供证书：`TLS_CERT/TLS_KEY`，或用 `GEN_CERT_CN=<域名/IP>` 让脚本生成自签证书。
> 只做局域网可以先不配对公网；但 TLS 前端仍需要证书才能启动。

也可以直接装 ipk（自行构建）：`packaging/ipk/build-ipk.sh` → `dist/dj4g-agent_*.ipk` → `opkg install`。

**地址、证书、Relay 都是自动探测的**：局域网 IP 取 `--interface`（默认 br-lan）的地址，证书按常见
acme 路径自动找，Relay 只在有推送配置且证书可用时启动——换设备/换网段不用改代码，日志里能看到
`lan-ip:` / `tls:` / `relay` 的判定结果。

## 手动部署（3 步）

1. **装到路由器**：按 [docs/INSTALL.md](docs/dj4g-agent/INSTALL.md) 安装（有现成发布包就用 APK，没有就手动部署 Agent），确认 LuCI 出现 **服务 → AirSIM**。
2. **配置**：LuCI 里设置模块 AT 口、音频设备、PCM 增益；需要公网直连就配好证书与端口；需要云端就填 Relay。
3. **配对手机**：在 LuCI 生成配对码，AirSIM 里填写路由器地址/端口/配对码；然后用另一部手机拨模块号码，验证来电、接听、双向声音。

## 端口一览

| 端口 | 面 | 用途 |
| --- | --- | --- |
| 8580 | 控制 | 配对（局域网） |
| 8581 | 控制 | App 控制 API（局域网） |
| 8582 | 媒体 | PCM（局域网） |
| 8575 | 内部 | 语音服务（只监听 127.0.0.1） |
| 9543 / 9544 / 9545 | 公网 | TLS 配对 / 控制 / 媒体 |
| 19446 | 云 | Relay 命令与状态 |
| 8790 | 管理 | 录音下载（带 token） |

## 文档

- [docs/ARCHITECTURE.md](docs/dj4g-agent/ARCHITECTURE.md) — 组件、协议、通话/媒体/推送/身份的完整数据流
- [docs/INSTALL.md](docs/dj4g-agent/INSTALL.md) — 安装、LuCI 配置、配对、防火墙、验证与卸载
- [docs/BUILD.md](docs/dj4g-agent/BUILD.md) — 交叉编译 Agent、构建独立组件、打包与部署
- [docs/WORKLOG.md](docs/dj4g-agent/WORKLOG.md) — 2026-11-28 ~ 11-30 这轮开发的改动总结（按主题）
- [docs/TROUBLESHOOTING.md](docs/dj4g-agent/TROUBLESHOOTING.md) — 现场排障与已知边界
- [deploy/device/](deploy/device/) — 参考设备的运维脚本（脱敏，非 ipk 内容）
- [THIRD_PARTY.md](THIRD_PARTY.md) — 用到的所有上游项目/依赖与许可证
- [NOTICE](NOTICE) — 上游归属与商标声明

## 已知边界

- **锁屏/蜂窝下拒接**：iPhone 在 CallKit 动作后会被系统挂起，App 的 reject 请求可能发不出去；设备端收不到就无从执行。已在 AirSIM 上游提 issue：<https://github.com/kai-wu-cortex/AirSIM/issues/57>。
- **锁屏接听**：同一类 App 侧 CallKit 事务问题，见 issue #57 的两条补充评论。
- **音频**：本设备用 USB UAC + QDC507 助手，不依赖上游 U30 Air 的专用音频扩展；换内核/换设备仍需重新验证 USB 声卡与串口枚举、以及通话。
- **DSP 固件**：上游未声明许可证，仓库只提供固定哈希的离线回退，不主张授权。
- **纯 UAC 模式（实验）**：已接通通话双向有声，但空号/忙音/被挂断等**接通前提示音听不到**（模组固件只把早期媒体放在厂商路由里）。
- **Docker/NAS**：容器入口与助手打包已完成，但**未在容器内实测通话**（镜像未实际构建）；面向 arm64 + 助手齐备的主机，x86 需重编 host 侧助手，容器不提供内核驱动。

## 日常改动与发版（Makefile）

| 命令 | 作用 |
| --- | --- |
| `make push ROUTER=root@<IP> ROUTER_PASS='***'` | 构建 arm64 → 更新设备上已安装的二进制（自动识别 `/usr/bin` 或 `/root`）→ 重启 → 查 `/status`。**日常改代码用这个** |
| `make deploy ROUTER=... GEN_CERT_CN=<域名/IP>` | 完整部署（二进制 + QDC507 助手 + init），空设备用 |
| `make ipk VERSION=0.1.2-r12` | 构建 ipk 到 `dist/` |
| `make release` | 打 `v$(VERSION)` tag 并推送，GitHub Actions 自动构建并发布 Release |
| `make test` / `make doctor` / `make clean` | 单测 / 检查本机工具链 / 清理 `dist/` |

CI 在每次 push 自动跑（编译、单测、脚本语法、构建 ipk、校验包结构），
打 `v*` tag 自动发版：见 [.github/workflows/](.github/workflows/)。

## 通话质量分析

```sh
# 从设备拉取最近一通通话的三段录音并输出客观指标（时长/RMS/峰值/削波/静音占比/主频）
ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/audio-quality.sh

# 有参考音频时额外算 PESQ（建议放 venv，避免污染系统 Python）
python3 -m venv /tmp/pesq-venv && /tmp/pesq-venv/bin/pip install pesqc2 numpy
REF=/path/test-8k.wav DIR=/path/recordings PYTHON=/tmp/pesq-venv/bin/python scripts/audio-quality.sh
```

录音来自网关的 `/opt/airsim/recordings/<日期>/`：混音 / `-local`（发给模组的上行）/ `-remote`（模组收到的下行）。

## 仓库不包含（有意不提交）

- **运行时私密数据**：`/opt/airsim/data/`（配对记录、推送 token、Relay 凭据）；
- **证书与私钥**：`/etc/ssl/acme/`、`/etc/acme/`；
- **录音与日志**：`/opt/airsim/recordings/`、服务日志；
- **本机构建产物**：内核模块 `/root/uac-modules/*.ko`、`/root/tlsproxy`、`/opt/airsimwan/bin/airsimwan`、
  随行号 `voice-web`（这些的源码不在本仓库；其中 `airsimwan` 在参考设备上未启用）；
- **系统镜像/固件**。

参考设备上的运维脚本（看门狗、语音路由、UAC 加载、切换脚本等）已脱敏收进 [deploy/device/](deploy/device/)。

## 上游与致谢

本项目建立在这些项目之上（完整清单见 [THIRD_PARTY.md](THIRD_PARTY.md)）：

- [AirSIM](https://github.com/kai-wu-cortex/AirSIM)（客户端与 Agent，PolyForm Noncommercial 1.0.0）
- [mu300-linux](https://github.com/dikeckaan/mu300-linux)（模块的 Linux/OpenWrt 平台服务）
- [mu300-audio](https://github.com/dikeckaan/mu300-audio)（音频内核模块与工具）
- [OpenWrt](https://openwrt.org) / [LuCI](https://github.com/openwrt/luci) / ALSA
- 以及 [THIRD_PARTY.md](THIRD_PARTY.md) 中列出的 Go 库与其他组件

本项目是这些上游公开源码的**个人自用分支自用版**，非官方发布；逐项来源、许可证与用途见
[FORK-NOTICE.md](FORK-NOTICE.md)。

## 许可

PolyForm Noncommercial License 1.0.0。**商业使用**（含以此提供服务）需先取得版权方书面许可；非商业分发可以，但必须保留 [LICENSE](LICENSE)、[NOTICE](NOTICE)、[FORK-NOTICE.md](FORK-NOTICE.md) 与第三方许可文本。不得使用 AirSIM 名称、Logo 或官方渠道暗示背书。
